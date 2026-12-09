package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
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
	"testing"
	"time"
)

func TestPrepareSurvivesPageDisconnect(t *testing.T) {
	const target = "9.0.0"
	peer := &launcher{root: t.TempDir()}
	cmd := exec.Command(filepath.Join(runtime.GOROOT(), "bin", "go"), "build", "-ldflags",
		"-X main.version="+target+" -X main.releaseStamp=fishcome-release:"+target+":",
		"-o", filepath.Join(peer.root, executableName()), "../tests/fixtures/crash-launcher.go")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build update fixture: %v: %s", err, out)
	}
	if err := os.CopyFS(filepath.Join(peer.root, "www"), os.DirFS("../www")); err != nil {
		t.Fatal(err)
	}
	pkg, err := peer.downloadPackage("")
	if err != nil {
		t.Fatal(err)
	}
	started, resume := make(chan struct{}), make(chan struct{}, 1)
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(pkg[:1])
		w.(http.Flusher).Flush()
		close(started)
		select {
		case <-resume:
			w.Write(pkg[1:])
		case <-r.Context().Done():
		}
	}))
	defer source.Close()

	app := &launcher{root: t.TempDir(), token: "local-token", ctx: t.Context(), cfg: config{loopback: true}}
	app.update = newUpdater(app)
	disconnected := make(chan struct{})
	local := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/local/update/prepare" {
			context.AfterFunc(r.Context(), func() { close(disconnected) })
		}
		app.ServeHTTP(w, r)
	}))
	app.cfg.port = local.Listener.Addr().(*net.TCPAddr).Port
	local.Start()
	defer local.Close()
	defer close(resume)

	page, disconnect := context.WithCancel(t.Context())
	defer disconnect()
	body := `{"token":"local-token","kind":"github","input":"` + source.URL + `/owner/repo/releases/tag/v` + target + `"}`
	req, err := http.NewRequestWithContext(page, "POST", local.URL+"/local/update/prepare", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		if response, _ := local.Client().Do(req); response != nil {
			response.Body.Close()
		}
	}()
	wait := func(ch <-chan struct{}, event string) {
		t.Helper()
		select {
		case <-ch:
		case <-time.After(5 * time.Second):
			t.Fatal(event)
		}
	}
	wait(started, "download did not start")
	disconnect()
	wait(disconnected, "prepare request did not disconnect")
	resume <- struct{}{}

	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		response, err := local.Client().Post(local.URL+"/local/update/status", "application/json", strings.NewReader(`{"token":"local-token"}`))
		if err != nil {
			t.Fatal(err)
		}
		var body struct {
			OK     bool
			Update updateRecord
		}
		err = json.NewDecoder(response.Body).Decode(&body)
		response.Body.Close()
		if err != nil || !body.OK || body.Update.Phase == "failed" {
			t.Fatalf("status after disconnect: %+v, %v", body, err)
		}
		if body.Update.Phase == "ready" && body.Update.TargetVersion == target {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("a new page did not see the prepared update")
}

func writeRecoveryFixture(t *testing.T, phase string, stagePID int, stageExe bool) (root string, tx installTransaction, journal []byte) {
	t.Helper()
	root = t.TempDir()
	tx = installTransaction{RollbackDir: filepath.Join(root, ".rollback-"+strings.Repeat("1", 32)), StageDir: filepath.Join(root, ".stage-"+strings.Repeat("1", 32))}
	write := func(dir, name, contents string) {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		mode := os.FileMode(0644)
		if name == executableName() || name == legacyWindowsExecutable {
			mode = 0755
		}
		if err := os.WriteFile(path, []byte(contents), mode); err != nil {
			t.Fatal(err)
		}
	}
	if phase == "" && stageExe {
		// Pre-M0 Go never backed up the canonical executable: it was
		// replaced last, so an interrupted install still has the old one.
		write(root, executableName(), "old")
	} else {
		write(root, executableName(), "new")
		if phase != "" {
			write(tx.RollbackDir, executableName(), "old")
		}
	}
	write(root, "www/index.html", "new")
	write(root, "join.json", `{"url":"old","keep":true}`)
	write(tx.RollbackDir, "www/index.html", "old")
	if err := os.Mkdir(tx.StageDir, 0700); err != nil {
		t.Fatal(err)
	}
	if stageExe {
		write(tx.StageDir, executableName(), "new")
	}
	// Write the on-disk contract independently of the implementation's struct.
	record := map[string]any{"rollbackDir": tx.RollbackDir, "stageDir": tx.StageDir}
	if phase != "" {
		record["phase"], record["stagePID"] = phase, stagePID
	}
	journal, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	write(root, txFile, string(journal))
	return root, tx, journal
}

func TestInterruptedInstallRecovery(t *testing.T) {
	for _, tc := range []struct {
		name, phase, want                                        string
		stageExe, missingExe, missingWWW, corruptExe, corruptWWW bool
	}{
		{name: "installing", phase: "installing", want: "old", stageExe: true},
		{name: "installing-after-last-rename", phase: "installing", want: "old"},
		{name: "rolling-back", phase: "rolling_back", want: "old"},
		{name: "legacy-interrupted", want: "old", stageExe: true},
		{name: "legacy-complete", want: "new"},
		{name: "dead-handoff-complete-files", phase: "handoff", want: "old"},
		{name: "committed", phase: "committed", want: "new"},
		{name: "dead-handoff-missing-executable", phase: "handoff", want: "old", missingExe: true},
		{name: "dead-handoff-missing-www", phase: "handoff", want: "old", missingWWW: true},
		{name: "dead-handoff-corrupt-executable", phase: "handoff", want: "old", corruptExe: true},
		{name: "dead-handoff-corrupt-www", phase: "handoff", want: "old", corruptWWW: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, tx, _ := writeRecoveryFixture(t, tc.phase, 0, tc.stageExe)
			if tc.phase == "handoff" || tc.phase == "committed" {
				pending, err := readTransaction(root)
				if err != nil {
					t.Fatal(err)
				}
				digest, err := computeReleaseDigest(root)
				if err != nil {
					t.Fatal(err)
				}
				pending.Digest = hex.EncodeToString(digest[:])
				if err := persistTransaction(root, pending); err != nil {
					t.Fatal(err)
				}
			}
			if tc.missingExe {
				if err := os.Remove(filepath.Join(root, executableName())); err != nil {
					t.Fatal(err)
				}
			}
			if tc.missingWWW {
				if err := os.RemoveAll(filepath.Join(root, "www")); err != nil {
					t.Fatal(err)
				}
			}
			if tc.corruptExe {
				if err := os.WriteFile(filepath.Join(root, executableName()), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.corruptWWW {
				if err := os.Remove(filepath.Join(root, "www", "index.html")); err != nil {
					t.Fatal(err)
				}
			}
			for i := 0; i < 2; i++ {
				decision, err := recoverUpdateAtStartup(root, config{})
				if err != nil {
					t.Fatal(err)
				}
				wantDecision := startupContinue
				if i == 0 && tc.phase != "" && tc.want == "old" {
					wantDecision = startupRelaunch
				}
				if decision != wantDecision {
					t.Fatalf("recovery %d: decision = %v, want %v", i, decision, wantDecision)
				}
				for path, expected := range map[string]string{executableName(): tc.want, "www/index.html": tc.want, "join.json": `{"url":"old","keep":true}`} {
					actual, err := os.ReadFile(filepath.Join(root, path))
					if err != nil || string(actual) != expected {
						t.Fatalf("%s: %q, %v", path, actual, err)
					}
				}
			}
			for _, p := range []string{tx.StageDir, tx.RollbackDir, filepath.Join(root, txFile)} {
				if _, err := os.Stat(p); !os.IsNotExist(err) {
					t.Fatalf("temporary state left at %s", p)
				}
			}
		})
	}
}

func TestActiveHandoffRecoveryPreservesJournalAndBackup(t *testing.T) {
	root, tx, journal := writeRecoveryFixture(t, "handoff", os.Getpid(), false)
	if decision, err := recoverUpdateAtStartup(root, config{}); err != nil || decision != startupYieldToHandoff {
		t.Fatalf("active stage recovery must yield to handoff: decision=%v (%v)", decision, err)
	}
	for path, want := range map[string]string{
		filepath.Join(root, txFile):                     string(journal),
		filepath.Join(tx.RollbackDir, executableName()): "old",
		filepath.Join(tx.RollbackDir, "www/index.html"): "old",
		filepath.Join(root, executableName()):           "new",
		filepath.Join(root, "www/index.html"):           "new",
	} {
		got, err := os.ReadFile(path)
		if err != nil || string(got) != want {
			t.Errorf("active handoff altered %s: %q (%v)", path, got, err)
		}
	}
}

func TestDeadHandoffDetectsChangedInstalledContents(t *testing.T) {
	root := t.TempDir()
	stage := filepath.Join(root, ".update-"+strings.Repeat("a", 32))
	for dir, content := range map[string]string{root: "old", stage: "new"} {
		if err := os.MkdirAll(filepath.Join(dir, "www"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, executableName()), []byte(content), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "www", "index.html"), []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	tx, err := installUpdatePending(stage, root)
	if err != nil {
		t.Fatal(err)
	}
	if tx.Digest == "" {
		t.Fatal("missing installed-content digest")
	}
	tx.StagePID = 0 // the stage is no longer alive
	if err := persistTransaction(root, tx); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "www", "index.html"), []byte("neW"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := recoverUpdateAtStartup(root, config{}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{executableName(), "www/index.html"} {
		if raw, err := os.ReadFile(filepath.Join(root, name)); err != nil || string(raw) != "old" {
			t.Fatalf("%s: %q (%v)", name, raw, err)
		}
	}
	if pathExists(tx.RollbackDir) || pathExists(filepath.Join(root, txFile)) {
		t.Fatal("successful recovery left backup or journal")
	}
}

func TestInterruptedInstallKeepsUnchangedOldExecutable(t *testing.T) {
	root, _, _ := writeRecoveryFixture(t, "installing", 0, true)
	exe := filepath.Join(root, executableName())
	if err := os.WriteFile(exe, []byte("old"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(exe, 0755); err != nil {
		t.Fatal(err)
	}
	// An installation can fail precisely because the existing executable is
	// locked. Restoring its identical backup must not require replacing it.
	locked, err := os.Open(exe)
	if err != nil {
		t.Fatal(err)
	}
	defer locked.Close()
	before, err := locked.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if decision, err := recoverUpdateAtStartup(root, config{}); err != nil || decision != startupContinue {
		t.Fatalf("recovery rewrote unchanged old executable: decision=%v (%v)", decision, err)
	}
	after, err := os.Stat(exe)
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("unchanged old executable was replaced: %v", err)
	}
	if pathExists(filepath.Join(root, txFile)) {
		t.Fatal("recovery left a transaction")
	}
}

func TestRollbackHealthAfterRestart(t *testing.T) {
	app := &launcher{root: t.TempDir(), ctx: t.Context()}
	const reason = "更新安装失败，已恢复旧版本"
	if err := os.WriteFile(filepath.Join(app.root, ".update-error"), []byte(reason), 0600); err != nil {
		t.Fatal(err)
	}
	app.update = newUpdater(app)
	app.update.initialize()
	checkHealth := func(wantFailed bool) {
		t.Helper()
		w := httptest.NewRecorder()
		app.ServeHTTP(w, httptest.NewRequest("GET", "/health", nil))
		var h struct{ OK, HandoffReady, HandoffFailed bool }
		if err := json.Unmarshal(w.Body.Bytes(), &h); err != nil || !h.OK || !h.HandoffReady || h.HandoffFailed != wantFailed {
			t.Fatalf("rollback health: %s, %v", w.Body, err)
		}
	}
	checkHealth(true)
	if !app.update.available() || app.update.state.Phase != "failed" || app.update.state.Error != reason {
		t.Fatal("restored launcher did not expose the failed update")
	}
	_, _ = app.update.prepare("github", "invalid")
	checkHealth(false)
}

func TestInstalledExecutableForRecovery(t *testing.T) {
	root := t.TempDir()
	legacy := filepath.Join(root, legacyWindowsExecutable)
	if err := os.WriteFile(legacy, nil, 0755); err != nil {
		t.Fatal(err)
	}
	got, err := installedExecutable(root)
	if runtime.GOOS == "windows" {
		if err != nil || got != legacy {
			t.Fatalf("legacy install: %s, %v", got, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("non-Windows install selected %q, %v", got, err)
	}
	name := filepath.Join(root, executableName())
	if err := os.WriteFile(name, nil, 0755); err != nil {
		t.Fatal(err)
	}
	if got, err := installedExecutable(root); err != nil || got != name {
		t.Fatalf("standard install: %s, %v", got, err)
	}
}

func TestExitDuringHandoff(t *testing.T) {
	for _, tc := range []struct {
		phase                  string
		ready, failed, canExit bool
	}{
		{"ready", true, false, true},
		{"applying", true, false, false},
		{"idle", false, false, false},
		{"applying", false, true, false},
		{"failed", false, true, true},
		{"failed", true, true, true},
	} {
		u := &updater{state: updateRecord{Phase: tc.phase}, ready: tc.ready, failed: tc.failed}
		if u.canExit() != tc.canExit {
			t.Errorf("canExit for %+v", tc)
		}
	}
}

func TestCancelDownloadingUpdate(t *testing.T) {
	received := make(chan struct{})
	end := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000")
		w.Write([]byte("partial"))
		w.(http.Flusher).Flush()
		close(received)
		select {
		case <-r.Context().Done():
		case <-end:
		}
	}))
	defer server.Close()
	defer close(end)
	u := newUpdater(&launcher{cfg: config{loopback: true}, root: t.TempDir(), ctx: t.Context()})
	done := make(chan error, 1)
	go func() {
		_, err := u.prepare("github", server.URL+"/owner/repo/releases/tag/v9.0.0")
		done <- err
	}()
	select {
	case <-received:
	case <-time.After(3 * time.Second):
		t.Fatal("download did not start")
	}
	action := func(route, id string) updateRecord {
		t.Helper()
		res := httptest.NewRecorder()
		u.handle(res, httptest.NewRequest("POST", "/local/update/"+route, nil), map[string]any{"id": id})
		var body struct{ Update updateRecord }
		if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil || res.Code != 200 {
			t.Fatalf("%s: %s", route, res.Body)
		}
		return body.Update
	}
	deadline := time.Now().Add(3 * time.Second)
	state := action("status", "")
	for state.Downloaded == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
		state = action("status", "")
	}
	if state.Phase != "downloading" || state.Downloaded != 7 || state.Total != 1000 || state.ID == "" {
		t.Fatalf("download status %+v", state)
	}
	if stale := action("cancel", "expired"); stale.ID != state.ID {
		t.Fatal("stale cancel interrupted the active download")
	}
	if _, err := u.prepare("github", ""); err != errUpdateConflict {
		t.Fatalf("parallel prepare returned %v", err)
	}
	if after := action("cancel", state.ID); after.Phase != "idle" {
		t.Fatalf("cancel state %+v", after)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("cancelled download completed")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("download still running after cancel")
	}
	if after := action("status", ""); after.Phase != "idle" {
		t.Fatalf("cancelled response overwrote %+v", after)
	}
}

func TestUpdatePlatformSelection(t *testing.T) {
	other := "windows"
	if assetSuffix() == "windows" {
		other = "linux-amd64"
	}
	const target = "9.0.0"
	tag := "https://github.com/mumututu123/fishcome/releases/tag/v" + target
	src, err := githubSource(tag, false)
	if err != nil || filepath.Base(src.url.Path) != packageName(target) {
		t.Fatalf("release tag: %+v %v", src, err)
	}
	wrongLink := "https://github.com/mumututu123/fishcome/releases/download/v" + target + "/fishcome-" + target + "-" + other + ".zip"
	if _, err := githubSource(wrongLink, false); err == nil {
		t.Fatalf("accepted %s", wrongLink)
	}
	untrustedRepo := "https://github.com/evil/fishcome/releases/tag/v" + target
	if _, err := githubSource(untrustedRepo, false); err == nil {
		t.Fatalf("accepted untrusted repo %s", untrustedRepo)
	}
	localTag := "http://127.0.0.1:39999/acme/fishcome/releases/tag/v" + target
	if _, err := githubSource(localTag, true); err != nil {
		t.Fatalf("rejected loopback test repo %s: %v", localTag, err)
	}
	for _, tc := range []struct {
		suffix string
		accept bool
	}{
		{assetSuffix(), true}, {other, false}, {"", assetSuffix() == "windows"},
	} {
		t.Run("peer-"+tc.suffix, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				status := map[string]any{"ok": true, "version": target}
				if tc.suffix != "" {
					status["assetSuffix"] = tc.suffix
				}
				json.NewEncoder(w).Encode(status)
			}))
			defer server.Close()
			u := newUpdater(&launcher{})
			src, err := u.source(context.Background(), "peer", server.URL)
			if (err == nil) != tc.accept {
				t.Fatalf("platform %q: %v", tc.suffix, err)
			}
			if tc.accept && (src.version != target || src.url.Path != "/download.zip") {
				t.Fatalf("peer source %+v", src)
			}
		})
	}
}

func makeMinimalUpdateZip(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestExtractUpdateRelaxedWhitelist(t *testing.T) {
	// Does NOT include www/network.js or www/storage.js — must succeed for M2/M3 thin-frontend packages.
	pkg := makeMinimalUpdateZip(t, map[string][]byte{
		executableName(): []byte("exe-bytes"),
		"www/index.html": []byte("<!doctype html>"),
		"www/app.js":     []byte("export {};"),
		"www/rules.js":   []byte(`export const WORLD_RULES = Object.freeze({"genesis":1});`),
		"www/update.js":  []byte("export {};"),
		"www/style.css":  []byte("body{}"),
	})
	dir := t.TempDir()
	if err := extractUpdate(t.Context(), pkg, dir); err != nil {
		t.Fatalf("relaxed whitelist rejected thin-frontend package: %v", err)
	}
}

func TestVerifyReleaseSignatureAndPeerRedistribution(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)

	stage := t.TempDir()
	if err := os.MkdirAll(filepath.Join(stage, "www"), 0755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		executableName(): "binary-v2",
		"www/index.html": "<!doctype html>",
		"www/app.js":     "console.log('v2');",
		"www/rules.js":   `export const WORLD_RULES = Object.freeze({"genesis":1});`,
		"www/update.js":  "export {};",
		"www/style.css":  "body{}",
	}
	for rel, content := range files {
		if err := os.WriteFile(filepath.Join(stage, filepath.FromSlash(rel)), []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}

	// Missing www/release.sig must fail when pubKey is configured.
	if err := verifyReleaseSignature(stage, pubHex); err == nil {
		t.Fatal("expected missing www/release.sig to fail verification")
	}

	// Sign stage directory and write www/release.sig.
	digest, err := computeReleaseDigest(stage)
	if err != nil {
		t.Fatal(err)
	}
	sigHex := hex.EncodeToString(ed25519.Sign(priv, digest[:])) + "\n"
	if err := os.WriteFile(filepath.Join(stage, "www", "release.sig"), []byte(sigHex), 0644); err != nil {
		t.Fatal(err)
	}
	if err := verifyReleaseSignature(stage, pubHex); err != nil {
		t.Fatalf("valid www/release.sig failed verification: %v", err)
	}

	// Peer redistribution via downloadPackage must preserve www/release.sig so a third peer verifies cleanly.
	peer := &launcher{
		root:    stage,
		baseDir: filepath.Join(stage, ".stage-peer"),
		www:     filepath.Join(stage, "www"),
	}
	pkg, err := peer.downloadPackage("YL1.test")
	if err != nil {
		t.Fatal(err)
	}
	thirdPeerDir := t.TempDir()
	if err := extractUpdate(t.Context(), pkg, thirdPeerDir); err != nil {
		t.Fatalf("third peer extractUpdate failed: %v", err)
	}
	if err := verifyReleaseSignature(thirdPeerDir, pubHex); err != nil {
		t.Fatalf("peer-redistributed www/release.sig failed verification: %v", err)
	}

	// Tampering 1 byte in www/app.js must fail verification.
	if err := os.WriteFile(filepath.Join(thirdPeerDir, "www", "app.js"), []byte("console.log('vX');"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := verifyReleaseSignature(thirdPeerDir, pubHex); err == nil {
		t.Fatal("tampered package passed signature verification")
	}

	// Empty pubKey (dev build) skips verification.
	if err := verifyReleaseSignature(thirdPeerDir, ""); err != nil {
		t.Fatalf("empty pubKey should skip verification: %v", err)
	}
}

func TestInstallPendingAndRollbackCommitted(t *testing.T) {
	root := t.TempDir()
	stage := filepath.Join(root, ".update-"+strings.Repeat("a", 32))
	for rel, content := range map[string]string{
		executableName(): "old-exe",
		"www/index.html": "old-html",
		"join.json":      `{"url":"http://127.0.0.1:39241","keep":1}`,
	} {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	for rel, content := range map[string]string{
		executableName(): "new-exe",
		"www/index.html": "new-html",
	} {
		p := filepath.Join(stage, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}

	tx, err := installUpdatePending(stage, root)
	if err != nil {
		t.Fatalf("installUpdatePending failed: %v", err)
	}
	if !pathExists(filepath.Join(root, txFile)) {
		t.Fatal("expected tx journal to remain until canonical process confirms ready")
	}
	var pending struct {
		Phase    string
		StagePID int
	}
	journal, err := os.ReadFile(filepath.Join(root, txFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(journal, &pending); err != nil || pending.Phase != "handoff" || pending.StagePID != os.Getpid() {
		t.Fatalf("persisted handoff state = %+v (%v)", pending, err)
	}
	if got, _ := os.ReadFile(filepath.Join(root, executableName())); string(got) != "new-exe" {
		t.Fatalf("installed exe = %q, want new-exe", got)
	}
	if got, _ := os.ReadFile(filepath.Join(tx.RollbackDir, executableName())); string(got) != "old-exe" {
		t.Fatalf("rollback exe = %q, want old-exe", got)
	}

	// Simulate canonical process boot failure -> rollback must restore old-exe and old-html, leaving join.json intact.
	if _, err := rollbackCommittedInstall(root, tx); err != nil {
		t.Fatalf("rollbackCommittedInstall failed: %v", err)
	}
	for rel, want := range map[string]string{
		executableName(): "old-exe",
		"www/index.html": "old-html",
		"join.json":      `{"url":"http://127.0.0.1:39241","keep":1}`,
	} {
		if got, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel))); err != nil || string(got) != want {
			t.Fatalf("%s after rollback = %q (%v), want %q", rel, got, err, want)
		}
	}
	if pathExists(filepath.Join(root, txFile)) || pathExists(tx.RollbackDir) || pathExists(tx.StageDir) {
		t.Fatal("rollback left temporary transaction artifacts behind")
	}
}

func TestRollbackExecutableReplacesUnlockedDestinationDirectly(t *testing.T) {
	root, tx, _ := writeRecoveryFixture(t, "rolling_back", 0, false)
	dst := filepath.Join(root, executableName())
	restore := filepath.Join(tx.StageDir, "restore-"+executableName())
	abandoned := filepath.Join(tx.StageDir, "abandoned-"+executableName())
	var attemptedDirect bool
	replaced, err := rollbackCommittedInstallWithRename(root, tx, func(from, to string) error {
		if to == abandoned {
			t.Error("unlocked executable must not be moved to an abandoned path")
		}
		if from == restore && to == dst {
			attemptedDirect = pathExists(dst) && !pathExists(abandoned)
		}
		return renameWithRetry(from, to)
	})
	if err != nil || !replaced || !attemptedDirect {
		t.Fatalf("direct executable rollback: replaced=%v, direct=%v, error=%v", replaced, attemptedDirect, err)
	}
	if got, err := os.ReadFile(dst); err != nil || string(got) != "old" {
		t.Fatalf("restored executable: %q (%v)", got, err)
	}
}

func TestRollbackExecutablePreservesDestinationWhenAtomicReplaceFails(t *testing.T) {
	for _, name := range []string{executableName(), legacyWindowsExecutable} {
		t.Run(name, func(t *testing.T) {
			if name == legacyWindowsExecutable && runtime.GOOS != "windows" {
				t.Skip("legacy Windows launcher")
			}
			root, tx, journal := writeRecoveryFixture(t, "rolling_back", 0, false)
			if name == legacyWindowsExecutable {
				for dir, contents := range map[string]string{root: "new", tx.RollbackDir: "old"} {
					if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0755); err != nil {
						t.Fatal(err)
					}
				}
			}
			dst := filepath.Join(root, name)
			restore := filepath.Join(tx.StageDir, "restore-"+name)
			before, err := os.Stat(dst)
			if err != nil {
				t.Fatal(err)
			}
			locked := errors.New("simulated atomic replacement denied")
			attempted := false
			_, err = rollbackCommittedInstallWithRename(root, tx, func(from, to string) error {
				if from == dst || strings.HasPrefix(filepath.Base(to), "abandoned-") {
					t.Errorf("rollback attempted to move executable away: %s -> %s", from, to)
				}
				if from == restore && to == dst {
					attempted = true
					if !pathExists(dst) {
						t.Error("destination disappeared before replacement")
					}
					return locked
				}
				return renameWithRetry(from, to)
			})
			if !attempted || !errors.Is(err, locked) {
				t.Errorf("replacement failure not preserved: attempted=%v, error=%v", attempted, err)
			}
			after, statErr := os.Stat(dst)
			if statErr != nil || !os.SameFile(before, after) {
				t.Errorf("destination file identity changed: %v", statErr)
			}
			if got, err := os.ReadFile(dst); err != nil || string(got) != "new" {
				t.Errorf("destination contents changed: %q (%v)", got, err)
			}
			if got, err := os.ReadFile(filepath.Join(tx.RollbackDir, name)); err != nil || string(got) != "old" {
				t.Errorf("rollback backup changed: %q (%v)", got, err)
			}
			if got, err := os.ReadFile(filepath.Join(root, txFile)); err != nil || !bytes.Equal(got, journal) {
				t.Errorf("rollback journal changed: %q (%v)", got, err)
			}
			entries, err := os.ReadDir(tx.StageDir)
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range entries {
				if strings.HasPrefix(entry.Name(), "abandoned-") {
					t.Errorf("rollback created %s", entry.Name())
				}
			}
		})
	}
}

func TestRollbackLegacyOnlyKeepsCanonicalExecutable(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("legacy Windows launcher")
	}
	root, tx, _ := writeRecoveryFixture(t, "rolling_back", 0, false)
	if err := os.Rename(filepath.Join(tx.RollbackDir, executableName()), filepath.Join(tx.RollbackDir, legacyWindowsExecutable)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, legacyWindowsExecutable), []byte("new"), 0755); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(root, executableName())
	tx, err := readTransaction(root)
	if err != nil {
		t.Fatal(err)
	}
	replaced, err := rollbackCommittedInstallWithRename(root, tx, func(from, to string) error {
		if from == dst {
			t.Errorf("canonical executable moved away: %s -> %s", from, to)
		}
		return renameWithRetry(from, to)
	})
	if err != nil || !replaced {
		t.Fatalf("legacy rollback: replaced=%v, error=%v", replaced, err)
	}
	for _, name := range []string{executableName(), legacyWindowsExecutable} {
		if got, err := os.ReadFile(filepath.Join(root, name)); err != nil || string(got) != "old" {
			t.Errorf("restored %s: %q (%v)", name, got, err)
		}
	}
}

func TestFinalHandoffCleansStageAndJournal(t *testing.T) {
	root := t.TempDir()
	stage := filepath.Join(root, ".update-"+strings.Repeat("b", 32))
	if err := os.MkdirAll(stage, 0700); err != nil {
		t.Fatal(err)
	}
	// Use a dead PID (999999) so finalizeHandoff cleans stage immediately.
	if err := os.WriteFile(filepath.Join(stage, ".owner"), []byte("999999"), 0600); err != nil {
		t.Fatal(err)
	}
	tx := installTransaction{
		RollbackDir: filepath.Join(root, ".rollback-"+strings.Repeat("c", 32)),
		StageDir:    filepath.Join(root, ".stage-"+strings.Repeat("c", 32)),
	}
	_ = os.MkdirAll(tx.RollbackDir, 0700)
	_ = os.MkdirAll(tx.StageDir, 0700)
	raw, _ := json.Marshal(map[string]any{"rollbackDir": tx.RollbackDir, "stageDir": tx.StageDir, "phase": "handoff", "stagePID": 999999})
	if err := writeFileSync(filepath.Join(root, txFile), raw, 0600); err != nil {
		t.Fatal(err)
	}
	app := &launcher{
		root:    root,
		baseDir: root,
		ctx:     t.Context(),
		cfg:     config{handoffFinal: true, handoffStagePID: 999999, handoffNonce: "final-nonce"},
	}
	app.update = newUpdater(app)
	if app.update.available() {
		t.Fatal("canonical launcher must not confirm takeover before persisting committed")
	}
	app.update.finalizeHandoff()
	if !app.update.available() {
		t.Fatal("canonical launcher did not become ready after commit")
	}
	for _, p := range []string{filepath.Join(root, txFile), tx.RollbackDir, tx.StageDir, stage} {
		if pathExists(p) {
			t.Fatalf("expected %s to be cleaned after final handoff", p)
		}
	}
}

func TestFinalHandoffPreservesUnrelatedTransaction(t *testing.T) {
	root, tx, journal := writeRecoveryFixture(t, "handoff", os.Getpid(), false)
	assertFinalHandoffFails(t, root, config{handoffFinal: true, handoffStagePID: 0, handoffNonce: "unrelated"})
	got, err := os.ReadFile(filepath.Join(root, txFile))
	if err != nil || !bytes.Equal(got, journal) || !pathExists(tx.RollbackDir) {
		t.Fatalf("unrelated final handoff destroyed transaction: journal=%s, error=%v", got, err)
	}
}

func TestFinalHandoffPreservesBackupWhenCommitCannotPersist(t *testing.T) {
	root, tx, journal := writeRecoveryFixture(t, "handoff", 0, false)
	// A directory at the temporary journal path prevents the durable commit.
	if err := os.Mkdir(filepath.Join(tx.StageDir, "journal"), 0700); err != nil {
		t.Fatal(err)
	}
	assertFinalHandoffFails(t, root, config{handoffFinal: true})
	got, err := os.ReadFile(filepath.Join(root, txFile))
	if err != nil || !bytes.Equal(got, journal) || !pathExists(tx.RollbackDir) {
		t.Fatalf("failed commit discarded recovery state: journal=%s, error=%v", got, err)
	}
}

func assertFinalHandoffFails(t *testing.T, root string, cfg config) {
	t.Helper()
	ctx, exit := context.WithCancel(t.Context())
	defer exit()
	cfg.loopback = true
	app := &launcher{root: root, baseDir: root, ctx: ctx, exit: exit, cfg: cfg}
	app.update = newUpdater(app)
	if err := app.listen(0); err != nil {
		t.Fatal(err)
	}
	defer app.closeListener()
	app.update.finalizeHandoff()
	if !app.update.failed || app.update.state.Phase != "failed" || app.update.state.Error == "" {
		t.Errorf("failed commit did not report failure: failed=%v, state=%+v", app.update.failed, app.update.state)
	}
	if app.server != nil {
		t.Error("failed commit left the listener open")
	}
	if app.ctx.Err() == nil {
		t.Error("failed commit did not exit")
	}
	if nonce, ready, failed := app.update.health(); nonce != "" || ready || !failed {
		t.Error("failed commit must report failure without confirming takeover")
	}
}

func TestRealProcessInterruptedHandoffRecovery(t *testing.T) {
	root, source := t.TempDir(), t.TempDir()
	processes := trackLauncherProcesses(t, root, source)
	exe := buildTrackedLauncher(t, root, "0.1.1", "normal")
	stageExe := buildTrackedLauncher(t, source, "0.2.0", "normal")
	oldRules := []byte("export const RULES = Object.freeze({\"world\":1});")
	for dir, rules := range map[string][]byte{root: oldRules, source: []byte("export const RULES = Object.freeze({\"world\":2});")} {
		if err := os.Mkdir(filepath.Join(dir, "www"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "www", "rules.js"), rules, 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "www", "index.html"), rules, 0644); err != nil {
			t.Fatal(err)
		}
	}
	oldDigest, err := computeReleaseDigest(root)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := installUpdatePending(source, root)
	if err != nil {
		t.Fatal(err)
	}
	// Record a real process that has already exited, just like an interrupted
	// stage whose canonical child never confirmed takeover.
	stage := exec.Command(stageExe, "--print-version")
	if out, err := stage.CombinedOutput(); err != nil {
		t.Fatalf("stage fixture: %v (%s)", err, out)
	}
	tx.StagePID = stage.Process.Pid
	if updateProcessAlive(tx.StagePID) {
		t.Fatal("stage fixture must have exited before startup recovery")
	}
	if err := persistTransaction(root, tx); err != nil {
		t.Fatal(err)
	}
	if !installedFilesIntact(root, tx) {
		t.Fatal("fixture must have complete new files before recovery")
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
	ln.Close()
	cmd := exec.Command(exe, "--headless", "--loopback", "--no-open", "--port", port)
	cmd.Dir = root
	done := processes.start(t, cmd)
	base := "http://127.0.0.1:" + port
	deadline := time.Now().Add(15 * time.Second)
	for {
		health, err := readFixtureHealth(base)
		if err == nil && health.OK {
			if health.Version != "0.1.1" {
				t.Fatalf("recovery served version %s instead of 0.1.1", health.Version)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("restored launcher did not become healthy: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	select {
	case <-done:
		if !cmd.ProcessState.Success() {
			t.Fatalf("recovering launcher did not exit cleanly: %v", cmd.ProcessState)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("recovering launcher did not exit after relaunch")
	}
	if digest, err := computeReleaseDigest(root); err != nil || digest != oldDigest {
		t.Fatalf("recovered disk differs from old release: %x (%v)", digest, err)
	}
	res, err := http.Get(base + "/rules.js")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	rules, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != http.StatusOK || !bytes.Equal(rules, oldRules) {
		t.Fatalf("served rules: %q (%v)", rules, err)
	}
	if pathExists(filepath.Join(root, txFile)) || pathExists(tx.RollbackDir) {
		t.Fatal("recovery left a pending journal or rollback backup")
	}
	if runtime.GOOS == "windows" {
		entries, err := os.ReadDir(processes.dir)
		if err != nil {
			t.Fatal(err)
		}
		var helperPID int
		for _, entry := range entries {
			path, err := os.ReadFile(filepath.Join(processes.dir, entry.Name()))
			if err == nil && sameInstallPath(filepath.Dir(string(path)), tx.StageDir) {
				helperPID, _ = strconv.Atoi(entry.Name())
				break
			}
		}
		if helperPID <= 0 {
			t.Fatal("Windows self-recovery did not delegate to a stage helper")
		}
		deadline := time.Now().Add(3 * time.Second)
		for updateProcessAlive(helperPID) && time.Now().Before(deadline) {
			time.Sleep(25 * time.Millisecond)
		}
		if updateProcessAlive(helperPID) {
			t.Fatal("recovery helper did not exit after relaunch")
		}
	}
}

func TestRealProcessCanonicalHandoff(t *testing.T) {
	rootA := t.TempDir()
	rootB := t.TempDir()
	processes := trackLauncherProcesses(t, rootA, rootB)
	exeA := buildTrackedLauncher(t, rootA, "0.1.1", "normal")
	_ = buildTrackedLauncher(t, rootB, "0.2.0", "normal")
	for _, r := range []string{rootA, rootB} {
		if err := os.CopyFS(filepath.Join(r, "www"), os.DirFS("../www")); err != nil {
			t.Fatal(err)
		}
	}
	joinPath := filepath.Join(rootA, "join.json")
	origJoin := []byte(`{"url":"http://127.0.0.1:39999","keep":"exact"}`)
	if err := os.WriteFile(joinPath, origJoin, 0600); err != nil {
		t.Fatal(err)
	}

	// Build v0.2.0 update zip from rootB.
	peerB := &launcher{root: rootB, baseDir: filepath.Join(rootB, ".stage"), www: filepath.Join(rootB, "www")}
	pkgV2, err := peerB.downloadPackage("")
	if err != nil {
		t.Fatal(err)
	}
	mockRepo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write(pkgV2)
	}))
	defer mockRepo.Close()

	// Grab a free loopback port.
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()

	cmd := exec.Command(exeA, "--headless", "--loopback", "--no-open", "--port", strconv.Itoa(port))
	cmd.Dir = rootA
	processes.start(t, cmd)

	base := "http://127.0.0.1:" + strconv.Itoa(port)
	waitReady := func(wantVer string) {
		t.Helper()
		deadline := time.Now().Add(20 * time.Second)
		for time.Now().Before(deadline) {
			resp, err := http.Get(base + "/health")
			if err == nil {
				var h struct {
					OK           bool   `json:"ok"`
					Version      string `json:"version"`
					HandoffReady bool   `json:"handoffReady"`
				}
				_ = json.NewDecoder(resp.Body).Decode(&h)
				resp.Body.Close()
				if h.OK && h.Version == wantVer && h.HandoffReady {
					return
				}
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatalf("launcher on %s did not become ready at version %s", base, wantVer)
	}

	waitReady("0.1.1")
	resp, err := http.Get(base + "/local/meta")
	if err != nil {
		t.Fatal(err)
	}
	var meta1 struct {
		Token           string `json:"token"`
		RunningFromRoot bool   `json:"runningFromRoot"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&meta1)
	resp.Body.Close()
	if !meta1.RunningFromRoot {
		t.Fatal("initial launcher should report runningFromRoot=true")
	}

	// Restore exact original join.json bytes after initial boot, just like hot-update-launcher.cjs.
	if err := os.WriteFile(joinPath, origJoin, 0600); err != nil {
		t.Fatal(err)
	}

	// Prepare and apply update to 0.2.0.
	prepBody := `{"token":"` + meta1.Token + `","kind":"github","input":"` + mockRepo.URL + `/acme/fishcome/releases/tag/v0.2.0"}`
	resp, err = http.Post(base+"/local/update/prepare", "application/json", strings.NewReader(prepBody))
	if err != nil {
		t.Fatal(err)
	}
	var prep struct {
		OK     bool         `json:"ok"`
		Update updateRecord `json:"update"`
		Error  string       `json:"error"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&prep)
	resp.Body.Close()
	if !prep.OK || prep.Update.Phase != "ready" {
		t.Fatalf("prepare failed: %+v", prep)
	}

	applyBody := `{"token":"` + meta1.Token + `","id":"` + prep.Update.ID + `"}`
	resp, err = http.Post(base+"/local/update/apply", "application/json", strings.NewReader(applyBody))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	// Wait for canonical 0.2.0 process to be ready.
	waitReady("0.2.0")

	// Verify /local/meta reports runningFromRoot=true!
	resp, err = http.Get(base + "/local/meta")
	if err != nil {
		t.Fatal(err)
	}
	var meta2 struct {
		Token           string `json:"token"`
		RunningFromRoot bool   `json:"runningFromRoot"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&meta2)
	resp.Body.Close()
	if !meta2.RunningFromRoot {
		t.Fatal("after hot update, active launcher must run from canonical root path, not temp stage dir")
	}

	// Shut down canonical 0.2.0 process via a clean local unregister or test cleanup after checks.
	if gotJoin, err := os.ReadFile(joinPath); err != nil || !bytes.Equal(gotJoin, origJoin) {
		t.Fatalf("join.json modified during canonical handoff: got %q (%v)", gotJoin, err)
	}

	// Verify all temporary .update- / .rollback- / .stage- directories are cleaned up.
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		entries, _ := os.ReadDir(rootA)
		left := false
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".update-") || strings.HasPrefix(e.Name(), ".rollback-") || strings.HasPrefix(e.Name(), ".stage-") || e.Name() == txFile {
				left = true
				break
			}
		}
		if !left {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("temporary update directories remained after canonical handoff")
}

// Each fixture records its exact executable path and PID before entering main.
// Child launchers inherit the recording directory through exec.Command.
// Register cleanup before starting any launcher, including canonical children.
type launcherProcesses struct {
	dir      string
	children []*exec.Cmd
	done     []<-chan struct{}
}

func trackLauncherProcesses(t *testing.T, roots ...string) *launcherProcesses {
	t.Helper()
	p := &launcherProcesses{dir: t.TempDir()}
	t.Cleanup(func() {
		for i, cmd := range p.children {
			_ = cmd.Process.Kill()
			<-p.done[i]
		}
		// The exact fixture paths also catch a child that has been spawned
		// but has not reached main to record its PID. Never kill by prefix or name.
		deadline := time.Now().Add(10 * time.Second)
		for {
			paths := make(map[string]bool)
			for _, root := range roots {
				paths[filepath.Join(root, executableName())] = true
				entries, _ := os.ReadDir(root)
				for _, entry := range entries {
					if entry.IsDir() && stageID.MatchString(strings.TrimPrefix(entry.Name(), ".update-")) && strings.HasPrefix(entry.Name(), ".update-") {
						paths[filepath.Join(root, entry.Name(), executableName())] = true
					}
					if entry.IsDir() && transactionDir(root, filepath.Join(root, entry.Name()), ".stage-") {
						paths[filepath.Join(root, entry.Name(), recoveryHelperName())] = true
					}
				}
			}
			entries, _ := os.ReadDir(p.dir)
			for _, entry := range entries {
				if pid, err := strconv.Atoi(entry.Name()); err == nil && pid > 0 {
					if path, err := os.ReadFile(filepath.Join(p.dir, entry.Name())); err == nil {
						paths[string(path)] = true
					}
				}
			}
			active := false
			if runtime.GOOS == "windows" {
				script := `
$paths = ConvertFrom-Json -InputObject $env:FISHCOME_TEST_PROCESS_PATHS
foreach ($proc in Get-Process -ErrorAction Stop) {
  if ($proc.Path -and $paths -contains $proc.Path) {
    $proc.Id
    try { $proc.Kill(); $proc.WaitForExit(3000) | Out-Null }
    catch { if (-not $proc.HasExited) { throw } }
  }
}`
				pathList := make([]string, 0, len(paths))
				for path := range paths {
					pathList = append(pathList, path)
				}
				raw, err := json.Marshal(pathList)
				if err != nil {
					t.Error(err)
					return
				}
				cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script)
				cmd.Env = append(os.Environ(), "FISHCOME_TEST_PROCESS_PATHS="+string(raw))
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Errorf("cleanup fixture launcher PIDs: %v: %s", err, out)
					return
				}
				active = strings.TrimSpace(string(out)) != ""
			} else {
				entries, err := os.ReadDir("/proc")
				if err != nil {
					t.Error(err)
					return
				}
				for _, entry := range entries {
					pid, err := strconv.Atoi(entry.Name())
					if err != nil || pid <= 0 {
						continue
					}
					actual, err := os.Readlink(filepath.Join("/proc", entry.Name(), "exe"))
					if err == nil && paths[strings.TrimSuffix(actual, " (deleted)")] {
						active = true
						proc, err := os.FindProcess(pid)
						if err == nil {
							_ = proc.Kill()
							_ = proc.Release()
						}
					}
				}
			}
			if !active {
				return
			}
			if time.Now().After(deadline) {
				t.Error("fixture launchers remained after process cleanup deadline")
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
	})
	return p
}

func (p *launcherProcesses) start(t *testing.T, cmd *exec.Cmd) <-chan struct{} {
	t.Helper()
	cmd.Env = append(os.Environ(), "FISHCOME_TEST_PROCESS_DIR="+p.dir)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	p.children, p.done = append(p.children, cmd), append(p.done, done)
	go func() { _ = cmd.Wait(); close(done) }()
	return done
}

func buildTrackedLauncher(t *testing.T, dir, ver, mode string) string {
	t.Helper()
	// A Go overlay keeps test-only fixture behavior out of production sources.
	mainPath, err := filepath.Abs("main.go")
	if err != nil {
		t.Fatal(err)
	}
	src, err := os.ReadFile(mainPath)
	if err != nil {
		t.Fatal(err)
	}
	injection := `
	if dir := os.Getenv("FISHCOME_TEST_PROCESS_DIR"); dir != "" {
		exe, err := os.Executable()
		if err != nil { panic(err) }
		if err := os.WriteFile(filepath.Join(dir, strconv.Itoa(os.Getpid())), []byte(exe), 0600); err != nil { panic(err) }
	}
`
	if mode == "delayed" {
		injection += `
	if !cfg.printVersion { time.Sleep(1500 * time.Millisecond) }
`
	}
	if mode == "fail-old" {
		injection += `
	if !cfg.printVersion { os.Exit(1) }
`
	}
	if mode == "fail-canonical" {
		injection += `
	if cfg.handoffFinal {
		dir := os.Getenv("FISHCOME_TEST_PROCESS_DIR")
		if err := os.WriteFile(filepath.Join(dir, "final-entered"), []byte("ready"), 0600); err != nil { panic(err) }
		for end := time.Now().Add(10*time.Second); time.Now().Before(end); { if _, err := os.Stat(filepath.Join(dir, "final-exit")); err == nil { break }; time.Sleep(20*time.Millisecond) }
		os.Exit(1)
	}
`
	}
	needle := "\tcode, err := run(cfg)"
	if !strings.Contains(string(src), needle) {
		t.Fatal("fixture could not locate launcher entry point")
	}
	overlayDir := t.TempDir()
	mainOverlay := filepath.Join(overlayDir, "main.go")
	if err := os.WriteFile(mainOverlay, []byte(strings.Replace(string(src), needle, injection+needle, 1)), 0600); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]any{"Replace": map[string]string{mainPath: mainOverlay}})
	if err != nil {
		t.Fatal(err)
	}
	overlay := filepath.Join(overlayDir, "overlay.json")
	if err := os.WriteFile(overlay, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, executableName())
	ldflags := "-X main.version=" + ver + " -X main.releaseStamp=fishcome-release:" + ver + ":"
	cmd := exec.Command(filepath.Join(runtime.GOROOT(), "bin", "go"), "build", "-overlay", overlay, "-ldflags", ldflags, "-o", out, ".")
	if raw, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build %s: %v\n%s", ver, err, raw)
	}
	return out
}

func startFailedCanonicalFixture(t *testing.T, oldMode string) (root, base string, processes *launcherProcesses, stageDone <-chan struct{}) {
	t.Helper()
	root = t.TempDir()
	stage := filepath.Join(root, ".update-"+strings.Repeat("a", 32))
	processes = trackLauncherProcesses(t, root)
	oldExe := buildTrackedLauncher(t, root, "0.1.1", oldMode)
	newExe := buildTrackedLauncher(t, stage, "0.2.0", "fail-canonical")
	for _, r := range []string{root, stage} {
		if err := os.CopyFS(filepath.Join(r, "www"), os.DirFS("../www")); err != nil {
			t.Fatal(err)
		}
	}
	// Supply an actual exited parent PID rather than borrowing a possibly live PID.
	parent := exec.Command(oldExe, "--print-version")
	parent.Dir = root
	<-processes.start(t, parent)
	if !parent.ProcessState.Success() {
		t.Fatal("old launcher --print-version failed")
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
	ln.Close()
	stageCmd := exec.Command(newExe, "--headless", "--loopback", "--no-open", "--port", port,
		"--handoff-target", root, "--handoff-parent", strconv.Itoa(parent.Process.Pid), "--handoff-nonce", "test-stage-nonce")
	stageCmd.Dir = stage
	stageDone = processes.start(t, stageCmd)
	base = "http://127.0.0.1:" + port
	deadline := time.Now().Add(10 * time.Second)
	for !pathExists(filepath.Join(processes.dir, "final-entered")) && time.Now().Before(deadline) {
		select {
		case <-stageDone:
			t.Fatal("stage exited before attempting canonical handoff")
		case <-time.After(20 * time.Millisecond):
		}
	}
	if !pathExists(filepath.Join(processes.dir, "final-entered")) {
		t.Fatal("canonical fixture did not start")
	}
	return root, base, processes, stageDone
}

func releaseFailedCanonicalFixture(t *testing.T, processes *launcherProcesses) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(processes.dir, "final-exit"), nil, 0600); err != nil {
		t.Fatal(err)
	}
}

type launcherHealth struct {
	OK, HandoffReady, HandoffFailed bool
	Version                         string
}

func readFixtureHealth(base string) (launcherHealth, error) {
	var health launcherHealth
	resp, err := (&http.Client{Timeout: time.Second}).Get(base + "/health")
	if err != nil {
		return health, err
	}
	defer resp.Body.Close()
	err = json.NewDecoder(resp.Body).Decode(&health)
	return health, err
}

func assertStageFallbackReady(t *testing.T, base string, health launcherHealth) {
	t.Helper()
	if !health.HandoffReady {
		t.Errorf("stage listener is healthy but the browser cannot finish the failed-update recovery: %+v", health)
	}
	resp, err := (&http.Client{Timeout: time.Second}).Get(base + "/download.zip")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("stage served a potentially mixed installed package: download status %d, want 503", resp.StatusCode)
	}
	resp, err = (&http.Client{Timeout: time.Second}).Get(base + "/local/meta")
	if err != nil {
		t.Fatal(err)
	}
	var meta struct{ Token string }
	err = json.NewDecoder(resp.Body).Decode(&meta)
	resp.Body.Close()
	if err != nil || meta.Token == "" {
		t.Fatalf("stage meta: %+v (%v)", meta, err)
	}
	resp, err = (&http.Client{Timeout: time.Second}).Post(base+"/local/update/prepare", "application/json", strings.NewReader(`{"token":"`+meta.Token+`","kind":"github","input":"invalid"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Errorf("stage accepted another update during recovery: prepare status %d, want 409", resp.StatusCode)
	}
}

func TestCanonicalBootFailureRestoresHealthyOldLauncher(t *testing.T) {
	root, base, processes, stageDone := startFailedCanonicalFixture(t, "delayed")
	releaseFailedCanonicalFixture(t, processes)
	select {
	case <-stageDone:
	case <-time.After(20 * time.Second):
		t.Fatal("stage never finished rollback")
	}
	// The real restored old process deliberately takes 1.5s to boot. A stage
	// process that exits upon cmd.Start instead of waiting for health loses service.
	health, err := readFixtureHealth(base)
	if err != nil || !health.OK || health.Version != "0.1.1" || !health.HandoffReady {
		t.Fatalf("stage exited before the restored old launcher was healthy: %+v (%v)", health, err)
	}
	resp, err := http.Get(base + "/local/meta")
	if err != nil {
		t.Fatal(err)
	}
	var meta struct{ RunningFromRoot bool }
	_ = json.NewDecoder(resp.Body).Decode(&meta)
	resp.Body.Close()
	if !meta.RunningFromRoot {
		t.Fatal("rollback did not relaunch the real old launcher from root")
	}
	if pathExists(filepath.Join(root, txFile)) {
		t.Fatal("successful rollback did not clean journal")
	}
}

func TestCanonicalBootFailurePreservesFailedRollback(t *testing.T) {
	root, base, processes, stageDone := startFailedCanonicalFixture(t, "delayed")
	journalPath := filepath.Join(root, txFile)
	raw, err := os.ReadFile(journalPath)
	if err != nil {
		t.Fatal(err)
	}
	var tx installTransaction
	if err := json.Unmarshal(raw, &tx); err != nil {
		t.Fatal(err)
	}
	// Force a real file operation error during rollback. On Windows an open
	// executable handle denies deletion; on Linux directory permissions deny
	// unlinking the new web assets. The canonical process exits before rollback.
	if runtime.GOOS == "windows" {
		locked, err := os.Open(filepath.Join(root, executableName()))
		if err != nil {
			t.Fatal(err)
		}
		defer locked.Close()
	} else {
		www := filepath.Join(root, "www")
		if err := os.Chmod(www, 0500); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(www, 0700)
	}
	releaseFailedCanonicalFixture(t, processes)
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-stageDone:
			t.Fatal("stage exited despite failed rollback")
		default:
		}
		health, err := readFixtureHealth(base)
		if err == nil && health.OK && health.HandoffFailed {
			assertStageFallbackReady(t, base, health)
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if time.Now().After(deadline) {
		t.Fatal("rollback failure did not restore stage listener")
	}
	resp, err := http.Get(base + "/local/meta")
	if err != nil {
		t.Fatal(err)
	}
	var meta struct {
		Token           string
		RunningFromRoot bool
	}
	_ = json.NewDecoder(resp.Body).Decode(&meta)
	resp.Body.Close()
	if meta.RunningFromRoot || meta.Token == "" {
		t.Fatal("failed rollback should retain the live stage rather than launch the broken root")
	}
	resp, err = http.Post(base+"/local/update/status", "application/json", strings.NewReader(`{"token":"`+meta.Token+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	var status struct{ Update updateRecord }
	_ = json.NewDecoder(resp.Body).Decode(&status)
	resp.Body.Close()
	if status.Update.Phase != "failed" || (!strings.Contains(status.Update.Error, "回滚") && !strings.Contains(status.Update.Error, "恢复旧版本失败")) || strings.Contains(status.Update.Error, "已恢复旧版本") {
		t.Fatalf("rollback failure not honestly surfaced: %+v", status.Update)
	}
	raw, err = os.ReadFile(journalPath)
	var journal struct{ Phase string }
	if err != nil {
		t.Fatalf("failed rollback removed journal: %v", err)
	}
	if err := json.Unmarshal(raw, &journal); err != nil || journal.Phase != "rolling_back" {
		t.Fatalf("failed rollback journal = %+v (%v)", journal, err)
	}
	for _, path := range []string{tx.RollbackDir, filepath.Join(tx.RollbackDir, executableName()), filepath.Join(tx.RollbackDir, "www", "index.html")} {
		if !pathExists(path) {
			t.Fatalf("failed rollback discarded backup: %s", path)
		}
	}
}

func TestCanonicalAndOldBootFailureRetainsStageListener(t *testing.T) {
	root, base, processes, stageDone := startFailedCanonicalFixture(t, "fail-old")
	releaseFailedCanonicalFixture(t, processes)
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-stageDone:
			t.Fatal("stage exited even though restored old launcher did not start")
		default:
		}
		health, err := readFixtureHealth(base)
		if err == nil && health.OK && health.Version == "0.2.0" && health.HandoffFailed {
			assertStageFallbackReady(t, base, health)
			if pathExists(filepath.Join(root, txFile)) {
				t.Fatal("successful rollback left transaction journal")
			}
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("stage did not restore service when the old launcher also failed to boot")
}
