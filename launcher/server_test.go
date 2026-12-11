package main

import (
	"archive/zip"
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func setupDownloadTestLauncher(t *testing.T, exeSize int, wrap ...func(http.Handler) http.Handler) (*launcher, *httptest.Server) {
	t.Helper()
	root := t.TempDir()
	exeBytes := make([]byte, exeSize)
	if _, err := rand.Read(exeBytes); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, executableName()), exeBytes, 0755); err != nil {
		t.Fatal(err)
	}
	www := filepath.Join(root, "www")
	if err := os.CopyFS(www, os.DirFS("../www")); err != nil {
		t.Fatal(err)
	}
	const endpoint = "http://127.0.0.1:39241"
	app := &launcher{
		root:      root,
		baseDir:   filepath.Join(root, ".stage-test"), // forces installedExecutable(app.root)
		www:       www,
		published: endpoint,
		urls:      []string{endpoint},
		token:     "test-token",
		clients:   make(map[string]*client),
		ctx:       t.Context(),
	}
	app.update = newUpdater(app)
	var handler http.Handler = app
	for _, middleware := range wrap {
		handler = middleware(handler)
	}
	srv := httptest.NewUnstartedServer(handler)
	app.cfg.port = srv.Listener.Addr().(*net.TCPAddr).Port
	srv.Start()
	t.Cleanup(srv.Close)
	return app, srv
}

func TestDownloadConcurrency(t *testing.T) {
	// Use a 4 MiB realistic synthetic executable for fast repeatable concurrency checks.
	concurrency, exeSize := 50, 4*1024*1024
	if testing.Short() {
		concurrency, exeSize = 8, 256*1024
	}
	app, srv := setupDownloadTestLauncher(t, exeSize)

	invites := make([]string, concurrency)
	for i := 0; i < concurrency; i++ {
		actor := fmt.Sprintf("%064x", i+1)
		code, err := encodeInvite(app.published, actor)
		if err != nil {
			t.Fatal(err)
		}
		invites[i] = code
	}

	dir := t.TempDir()
	var before, after runtime.MemStats
	type peakHeap struct{ alloc, inuse uint64 }
	var stopSampling chan struct{}
	var peakResult chan peakHeap
	if !testing.Short() {
		runtime.GC()
		runtime.ReadMemStats(&before)
		stopSampling = make(chan struct{})
		peakResult = make(chan peakHeap, 1)
		go func() {
			ticker := time.NewTicker(5 * time.Millisecond)
			defer ticker.Stop()
			peak := peakHeap{before.HeapAlloc, before.HeapInuse}
			for {
				var stats runtime.MemStats
				runtime.ReadMemStats(&stats)
				peak.alloc = max(peak.alloc, stats.HeapAlloc)
				peak.inuse = max(peak.inuse, stats.HeapInuse)
				select {
				case <-stopSampling:
					peakResult <- peak
					return
				case <-ticker.C:
				}
			}
		}()
	}

	srv.Client().Timeout = 90 * time.Second
	errs := concurrentDownloads(srv.Client(), srv.URL, dir, invites, exeSize)
	var peak peakHeap
	if !testing.Short() {
		close(stopSampling)
		peak = <-peakResult
	}
	for _, err := range errs {
		t.Error(err)
	}

	if !testing.Short() {
		runtime.ReadMemStats(&after)
		const mib = 1024 * 1024
		t.Logf("%d concurrent /download.zip: TotalAlloc=%.1f MiB, peak HeapAlloc=%.1f MiB, peak HeapInuse=%.1f MiB", concurrency, float64(after.TotalAlloc-before.TotalAlloc)/mib, float64(peak.alloc)/mib, float64(peak.inuse)/mib)
		if peak.alloc >= 100*mib || peak.inuse >= 100*mib {
			t.Fatalf("peak heap exceeded 100 MiB: alloc=%d inuse=%d", peak.alloc, peak.inuse)
		}
	}
	// Verify template reuse directly; clients stream archives to disk, rather than retaining full copies in memory.
	app.pkgMu.Lock()
	defer app.pkgMu.Unlock()
	if app.pkgTemplate == nil {
		t.Fatal("expected pre-cached package template to be populated and reused")
	}
	if app.pkgBuilds != 1 {
		t.Fatalf("expected package template to be built exactly once across %d requests, got %d", concurrency, app.pkgBuilds)
	}
}

func concurrentDownloads(httpClient *http.Client, base, dir string, invites []string, exeSize int) []error {
	var wg sync.WaitGroup
	start := make(chan struct{})
	errs := make(chan error, len(invites))
	for idx, invite := range invites {
		wg.Go(func() {
			<-start
			if err := validateDownload(httpClient, base, filepath.Join(dir, strconv.Itoa(idx)+".zip"), invite, exeSize); err != nil {
				errs <- fmt.Errorf("download %d: %w", idx, err)
			}
		})
	}
	close(start)
	wg.Wait()
	close(errs)
	var result []error
	for err := range errs {
		result = append(result, err)
	}
	return result
}

func validateDownload(httpClient *http.Client, base, filePath, invite string, exeSize int) error {
	resp, err := httpClient.Get(base + "/download.zip?invite=" + invite)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	f, err := os.Create(filePath)
	if err != nil {
		return err
	}
	defer os.Remove(filePath)
	_, err = io.Copy(f, resp.Body)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	zr, err := zip.OpenReader(filePath)
	if err != nil {
		return err
	}
	defer zr.Close()
	var foundJoin, foundExe, foundReadme, foundRules bool
	for _, entry := range zr.File {
		rc, err := entry.Open()
		if err != nil {
			return err
		}
		if entry.Name == "join.json" {
			var join struct{ Invite string }
			err = json.NewDecoder(rc).Decode(&join)
			foundJoin = join.Invite == invite
		}
		// Read every entry to EOF, including the executable and resources, so CRC errors are checked.
		if err == nil {
			_, err = io.Copy(io.Discard, rc)
		}
		rc.Close()
		if err != nil {
			return fmt.Errorf("%s: %w", entry.Name, err)
		}
		switch entry.Name {
		case executableName():
			foundExe = entry.Mode().Perm()&0111 != 0 && entry.UncompressedSize64 == uint64(exeSize)
		case "使用说明.txt":
			foundReadme = true
		case "www/rules.js":
			foundRules = true
		}
	}
	if !foundJoin || !foundExe || !foundReadme || !foundRules {
		return fmt.Errorf("missing or invalid entries: join=%v exe=%v readme=%v rules=%v", foundJoin, foundExe, foundReadme, foundRules)
	}
	return nil
}

func TestDownloadConcurrencySubprocessPeakMemory(t *testing.T) {
	root := t.TempDir()
	exe := filepath.Join(root, executableName())
	build := exec.Command(filepath.Join(runtime.GOROOT(), "bin", "go"), "build", "-o", exe, ".")
	if raw, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build launcher: %v\n%s", err, raw)
	}
	if err := os.CopyFS(filepath.Join(root, "www"), os.DirFS("../www")); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(exe)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)
	listener.Close()
	proc := exec.Command(exe, "--headless", "--loopback", "--no-open", "--port", port)
	proc.Dir = root
	if err := proc.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = proc.Process.Kill(); _ = proc.Wait() })
	base := "http://127.0.0.1:" + port
	healthClient := &http.Client{Timeout: 300 * time.Millisecond}
	defer healthClient.CloseIdleConnections()
	deadline := time.Now().Add(10 * time.Second)
	for {
		resp, err := healthClient.Get(base + "/health")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("launcher failed to listen")
		}
		time.Sleep(50 * time.Millisecond)
	}
	concurrency := 50
	if testing.Short() {
		concurrency = 4
	}
	invites := make([]string, concurrency)
	for i := range invites {
		invites[i], err = encodeInvite(base, fmt.Sprintf("%064x", i+1))
		if err != nil {
			t.Fatal(err)
		}
	}
	httpClient := &http.Client{Timeout: 90 * time.Second}
	defer httpClient.CloseIdleConnections()
	errs := concurrentDownloads(httpClient, base, t.TempDir(), invites, int(info.Size()))
	for _, err := range errs {
		t.Error(err)
	}
	if testing.Short() {
		t.Logf("launcher subprocess PID %d, executable %d bytes, %d CRC-validated archives", proc.Process.Pid, info.Size(), len(invites)-len(errs))
		return
	}
	// The OS high-water mark covers the entire child lifetime (including peaks between polling intervals).
	peak, err := peakWorkingSet(proc.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("launcher subprocess PID %d, executable %d bytes, %d CRC-validated archives, peak RSS %.2f MiB (%d bytes)", proc.Process.Pid, info.Size(), len(invites)-len(errs), float64(peak)/(1024*1024), peak)
	if peak >= 100_000_000 {
		t.Fatalf("launcher peak working set %d bytes >= 100 MB", peak)
	}
}

func peakWorkingSet(pid int) (uint64, error) {
	if runtime.GOOS == "windows" {
		// Powershell 5.1 and pwsh both expose the kernel PeakWorkingSet64 counter.
		raw, err := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", "(Get-Process -Id "+strconv.Itoa(pid)+").PeakWorkingSet64").CombinedOutput()
		if err != nil {
			return 0, fmt.Errorf("read process memory: %w (%s)", err, raw)
		}
		return strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 64)
	}
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return 0, err
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "VmHWM:") {
			kb, err := strconv.ParseUint(strings.Fields(line)[1], 10, 64)
			return kb * 1024, err
		}
	}
	return 0, fmt.Errorf("no VmHWM found for PID %d", pid)
}

func TestKeepAliveEnabledForNormalRoutes(t *testing.T) {
	_, srv := setupDownloadTestLauncher(t, 1024)
	resp, err := srv.Client().Get(srv.URL + "/status")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got := resp.Header.Get("Connection"); got == "close" {
		t.Fatalf("expected HTTP Keep-Alive on /status, got Connection: %q", got)
	}
}

func TestPruneDisconnectedClients(t *testing.T) {
	app := &launcher{
		clients: make(map[string]*client),
		ctx:     t.Context(),
	}
	now := time.Now()
	app.clients["stale-id"] = &client{
		id:             "stale-id",
		queue:          make(chan []byte, 32),
		disconnectedAt: now.Add(-2 * time.Minute),
	}
	app.clients["recent-id"] = &client{
		id:             "recent-id",
		queue:          make(chan []byte, 32),
		disconnectedAt: now.Add(-10 * time.Second),
	}
	app.clients["live-id"] = &client{
		id:     "live-id",
		queue:  make(chan []byte, 32),
		stream: make(chan struct{}),
	}
	app.clientsMu.Lock()
	app.pruneStaleClientsLocked(now, time.Minute)
	app.clientsMu.Unlock()

	if _, exists := app.clients["stale-id"]; exists {
		t.Fatal("stale disconnected client was not pruned")
	}
	if _, exists := app.clients["recent-id"]; !exists {
		t.Fatal("recently disconnected client was pruned too early")
	}
	if _, exists := app.clients["live-id"]; !exists {
		t.Fatal("live connected client was wrongly pruned")
	}
}

func TestIdleBackgroundPruningStopsWithLauncher(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	app := &launcher{
		ctx: ctx,
		clients: map[string]*client{
			"stale":  {disconnectedAt: time.Now().Add(-2 * clientIdleTTL)},
			"recent": {disconnectedAt: time.Now()},
			"live":   {stream: make(chan struct{})},
		},
	}
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		app.pruneClients(10 * time.Millisecond)
	}()
	deadline := time.Now().Add(time.Second)
	for {
		app.clientsMu.Lock()
		_, stale := app.clients["stale"]
		_, recent := app.clients["recent"]
		_, live := app.clients["live"]
		app.clientsMu.Unlock()
		if !recent || !live {
			t.Fatal("background cleanup removed connected or recently disconnected client")
		}
		if !stale {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("idle timer never removed stale client without an HTTP request")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("pruning goroutine did not stop with launcher context")
	}
}

func TestDownloadTemplateInvalidationAndErrors(t *testing.T) {
	app, _ := setupDownloadTestLauncher(t, 4096)

	tmpl1, err := app.getPackageTemplate(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if app.pkgBuilds != 1 {
		t.Fatalf("expected 1 build, got %d", app.pkgBuilds)
	}

	// Modify www/release.sig (or add a file) -> template must rebuild cleanly.
	sigPath := filepath.Join(app.root, "www", "release.sig")
	if err := os.WriteFile(sigPath, []byte("abcd1234\n"), 0644); err != nil {
		t.Fatal(err)
	}
	tmpl2, err := app.getPackageTemplate(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if tmpl2 == tmpl1 || app.pkgBuilds != 2 {
		t.Fatalf("expected template rebuild after www change, builds=%d", app.pkgBuilds)
	}

	// Missing exe must fail without caching error or destroying subsequent valid builds.
	exePath := filepath.Join(app.root, executableName())
	savedExe, err := os.ReadFile(exePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(exePath); err != nil {
		t.Fatal(err)
	}
	if _, err := app.getPackageTemplate(t.Context()); err == nil {
		t.Fatal("expected error when executable is missing")
	}
	if err := os.WriteFile(exePath, savedExe, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := app.getPackageTemplate(t.Context()); err != nil {
		t.Fatalf("expected recovery after restoring executable, got: %v", err)
	}
}

func TestDownloadSlotRespectsContextCancel(t *testing.T) {
	app := &launcher{downloadSem: make(chan struct{}, 1)}
	release, err := app.acquireDownloadSlot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if _, err := app.acquireDownloadSlot(ctx); err == nil {
		t.Fatal("expected canceled context to fail acquiring saturated download slot")
	}
}

func TestCanceledDownloadRouteDoesNotWaitForTemplateBuild(t *testing.T) {
	app, _ := setupDownloadTestLauncher(t, 1024)
	started, release := make(chan struct{}), make(chan struct{})
	app.pkgBuildHook = func() {
		close(started)
		<-release
	}
	first := httptest.NewRecorder()
	firstDone := make(chan struct{})
	go func() {
		defer close(firstDone)
		app.ServeHTTP(first, httptest.NewRequest("GET", "/download.zip", nil))
	}()
	defer func() {
		close(release)
		<-firstDone
		if first.Code != http.StatusOK || app.pkgBuilds != 1 {
			t.Errorf("first download status=%d builds=%d", first.Code, app.pkgBuilds)
		}
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("template build did not start")
	}
	if cap(app.downloadSem) != 4 {
		t.Fatalf("expected production semaphore capacity 4, got %d", cap(app.downloadSem))
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		app.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/download.zip", nil).WithContext(ctx))
	}()
	select {
	case <-finished:
		if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
			t.Fatal("second request returned before its context timed out")
		}
	case <-time.After(200 * time.Millisecond):
		t.Fatal("canceled download route blocked behind package template lock")
	}
	select {
	case <-firstDone:
		t.Fatal("first build finished before being released")
	default:
	}
}

type blockedDownloadWriter struct {
	http.ResponseWriter
	started  chan struct{}
	release  chan struct{}
	once     sync.Once
	deadline time.Time
}

func (w *blockedDownloadWriter) Write(data []byte) (int, error) {
	w.once.Do(func() { close(w.started); <-w.release })
	return w.ResponseWriter.Write(data)
}

func (w *blockedDownloadWriter) SetWriteDeadline(deadline time.Time) error {
	w.deadline = deadline
	return http.NewResponseController(w.ResponseWriter).SetWriteDeadline(deadline)
}

func TestEventsStayOpenDuringSlowDownload(t *testing.T) {
	blocked := &blockedDownloadWriter{started: make(chan struct{}), release: make(chan struct{})}
	app, srv := setupDownloadTestLauncher(t, 4*1024*1024, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/download.zip" {
				blocked.ResponseWriter = w
				w = blocked
			}
			next.ServeHTTP(w, r)
		})
	})
	// This test times event delivery while the response writer is blocked.
	// Build the real ZIP template before starting the streaming deadline.
	if _, err := app.getPackageTemplate(t.Context()); err != nil {
		t.Fatal(err)
	}
	const id = "01234567-89ab-cdef-0123-456789abcdef"
	registered, err := srv.Client().Post(srv.URL+"/local/register", "application/json", strings.NewReader(`{"token":"test-token","node":"`+id+`","nick":"test"}`))
	if err != nil {
		t.Fatal(err)
	}
	registered.Body.Close()
	if registered.StatusCode != http.StatusOK {
		t.Fatalf("register: %d", registered.StatusCode)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	eventsReq, err := http.NewRequestWithContext(ctx, "GET", srv.URL+"/local/events?token=test-token&node="+id, nil)
	if err != nil {
		t.Fatal(err)
	}
	events, err := srv.Client().Do(eventsReq)
	if err != nil {
		t.Fatal(err)
	}
	defer events.Body.Close()
	if events.StatusCode != http.StatusOK {
		t.Fatalf("events: %d", events.StatusCode)
	}
	stream := bufio.NewReader(events.Body)
	if ready, err := stream.ReadString('\n'); err != nil || ready != ": ready\n" {
		t.Fatalf("ready: %q (%v)", ready, err)
	}
	if _, err := stream.ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	downloadReq, err := http.NewRequestWithContext(ctx, "GET", srv.URL+"/download.zip", nil)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		resp, err := srv.Client().Do(downloadReq)
		if err == nil {
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				err = fmt.Errorf("download status %d", resp.StatusCode)
			} else {
				_, err = io.Copy(io.Discard, resp.Body)
			}
		}
		done <- err
	}()
	defer func() {
		close(blocked.release)
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	select {
	case <-blocked.started:
	case <-ctx.Done():
		t.Fatal("download did not begin streaming")
	}
	if duration := time.Until(blocked.deadline); duration < 50*time.Second || duration > 60*time.Second {
		t.Fatalf("download route write deadline outside expected range: %v", duration)
	}
	app.clientsMu.Lock()
	app.clients[id].queue <- []byte(`{"type":"test-event"}`)
	app.clientsMu.Unlock()
	line, err := stream.ReadString('\n')
	if err != nil || line != "data: {\"type\":\"test-event\"}\n" {
		t.Fatalf("event stream stopped during download: %q (%v)", line, err)
	}
}

func TestMetaExposesConfiguredReleaseRepo(t *testing.T) {
	previous := releaseRepo
	releaseRepo = "another-owner/custom-release"
	t.Cleanup(func() { releaseRepo = previous })
	_, srv := setupDownloadTestLauncher(t, 1024)
	resp, err := srv.Client().Get(srv.URL + "/local/meta")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var meta struct {
		ReleaseRepo string `json:"releaseRepo"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&meta); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || meta.ReleaseRepo != releaseRepo {
		t.Fatalf("/local/meta releaseRepo = %q (status %d), want %q", meta.ReleaseRepo, resp.StatusCode, releaseRepo)
	}
}
