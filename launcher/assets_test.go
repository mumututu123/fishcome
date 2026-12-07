package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func newTestLauncherForAssets(t *testing.T, modelData []byte, extURL string) (*launcher, *httptest.Server, string) {
	t.Helper()
	root := t.TempDir()
	www := filepath.Join(root, "www")
	if err := os.MkdirAll(filepath.Join(www, "vendor", "wllama"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(www, "index.html"), []byte("<html></html>"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(www, "vendor", "wllama", "wllama.wasm"), []byte{0x00, 0x61, 0x73, 0x6d}, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(www, "vendor", "wllama", "index.mjs"), []byte("export const x = 1;"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(www, "rules.js"), []byte("export const RULES = Object.freeze({ proto: 1 });"), 0644); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	sum := sha256.Sum256(modelData)
	expectedHash := hex.EncodeToString(sum[:])

	app := &launcher{
		cfg:     config{loopback: true, port: 39241},
		baseDir: root,
		root:    root,
		www:     www,
		token:   "test-token",
		clients: make(map[string]*client),
		ctx:     ctx,
		exit:    cancel,
	}
	app.update = newUpdater(app)
	app.assets = newAssetManager(app, assetSpec{
		ID:          "test-rzb-0.6b",
		Kind:        "llm-gguf",
		Filename:    "test-rzb-0.6b.gguf",
		Bytes:       int64(len(modelData)),
		SHA256:      expectedHash,
		ExternalURL: extURL,
	})

	srv := httptest.NewServer(app)
	t.Cleanup(srv.Close)

	portStr := strings.Split(srv.Listener.Addr().String(), ":")[1]
	port, _ := strconv.Atoi(portStr)
	app.cfg.port = port
	app.urls = []string{"http://127.0.0.1:" + portStr}
	app.published = app.urls[0]

	return app, srv, expectedHash
}

func TestStaticMIMEAndIsolationHeaders(t *testing.T) {
	_, srv, _ := newTestLauncherForAssets(t, []byte("dummy"), "")

	for _, tc := range []struct {
		path string
		mime string
	}{
		{"/vendor/wllama/wllama.wasm", "application/wasm"},
		{"/vendor/wllama/index.mjs", "text/javascript; charset=utf-8"},
	} {
		resp, err := http.Get(srv.URL + tc.path)
		if err != nil {
			t.Fatalf("GET %s: %v", tc.path, err)
		}
		resp.Body.Close()
		if got := resp.Header.Get("Content-Type"); got != tc.mime {
			t.Fatalf("GET %s Content-Type = %q, want %q", tc.path, got, tc.mime)
		}
		if got := resp.Header.Get("Cross-Origin-Opener-Policy"); got != "same-origin" {
			t.Fatalf("COOP = %q, want same-origin", got)
		}
		if got := resp.Header.Get("Cross-Origin-Embedder-Policy"); got != "require-corp" {
			t.Fatalf("COEP = %q, want require-corp", got)
		}
	}
}

func TestAssetLANFirstRangeScanAndZipExclusion(t *testing.T) {
	payload := bytes.Repeat([]byte("GGUF-RZB-0.6B-DATA-"), 2048)

	githubHits := 0
	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		githubHits++
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload)
	}))
	t.Cleanup(ghSrv.Close)

	peerA, srvA, expectedHash := newTestLauncherForAssets(t, payload, ghSrv.URL+"/model.gguf")
	entryA, _ := peerA.assets.get("test-rzb-0.6b")
	if err := os.MkdirAll(peerA.assets.assetsDir(), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(peerA.assets.filePath(entryA), payload, 0644); err != nil {
		t.Fatal(err)
	}

	// HEAD + Range on /assets/{id}
	req, _ := http.NewRequest(http.MethodHead, srvA.URL+"/assets/test-rzb-0.6b", nil)
	headResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	headResp.Body.Close()
	if headResp.StatusCode != http.StatusOK || headResp.ContentLength != int64(len(payload)) {
		t.Fatalf("HEAD /assets/test-rzb-0.6b status=%d len=%d", headResp.StatusCode, headResp.ContentLength)
	}

	rangeReq, _ := http.NewRequest(http.MethodGet, srvA.URL+"/assets/test-rzb-0.6b", nil)
	rangeReq.Header.Set("Range", "bytes=0-15")
	rangeResp, err := http.DefaultClient.Do(rangeReq)
	if err != nil {
		t.Fatal(err)
	}
	rangeResp.Body.Close()
	if rangeResp.StatusCode != http.StatusPartialContent {
		t.Fatalf("Range status = %d, want 206", rangeResp.StatusCode)
	}

	// Peer B scans and pulls from Peer A over LAN
	peerB, srvB, _ := newTestLauncherForAssets(t, payload, ghSrv.URL+"/model.gguf")
	peerB.joinURL = srvA.URL
	entryB, _ := peerB.assets.get("test-rzb-0.6b")

	scanBody, _ := json.Marshal(map[string]any{"token": peerB.token, "assetId": "test-rzb-0.6b"})
	scanResp, err := http.Post(srvB.URL+"/local/assets/scan", "application/json", bytes.NewReader(scanBody))
	if err != nil {
		t.Fatal(err)
	}
	var scanData map[string]any
	_ = json.NewDecoder(scanResp.Body).Decode(&scanData)
	scanResp.Body.Close()
	peers, _ := scanData["peers"].([]any)
	if len(peers) != 1 {
		t.Fatalf("expected 1 scanned LAN peer, got %+v", scanData)
	}

	dlResp, err := http.Post(srvB.URL+"/local/assets/download", "application/json", bytes.NewReader(scanBody))
	if err != nil {
		t.Fatal(err)
	}
	dlResp.Body.Close()

	deadline := time.Now().Add(5 * time.Second)
	var snap assetRecord
	for time.Now().Before(deadline) {
		snap = peerB.assets.snapshot(entryB)
		if snap.Ready {
			break
		}
		if snap.Phase == "error" {
			t.Fatalf("unexpected download error: %s", snap.Error)
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !snap.Ready || snap.SourceKind != "lan" {
		t.Fatalf("expected ready from lan, got %+v", snap)
	}
	if githubHits != 0 {
		t.Fatalf("expected 0 external hits when LAN peer has asset, got %d", githubHits)
	}

	// Verify /assets/manifest on Peer B reports ready with matching sha256
	mResp, err := http.Get(srvB.URL + "/assets/manifest")
	if err != nil {
		t.Fatal(err)
	}
	var manifest map[string]any
	_ = json.NewDecoder(mResp.Body).Decode(&manifest)
	mResp.Body.Close()
	list, _ := manifest["assets"].([]any)
	first, _ := list[0].(map[string]any)
	if first["ready"] != true || first["sha256"] != expectedHash {
		t.Fatalf("unexpected manifest: %+v", manifest)
	}

	// Verify /download.zip excludes models/
	zipBytes, err := peerA.downloadPackage("YL1.test")
	if err != nil {
		t.Fatalf("downloadPackage: %v", err)
	}
	zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range zr.File {
		if strings.Contains(strings.ToLower(f.Name), ".gguf") || strings.HasPrefix(f.Name, "models/") {
			t.Fatalf("download.zip must never include asset files, found %q", f.Name)
		}
	}
}

func TestAssetExternalFallbackSHA256RejectAndPendingURL(t *testing.T) {
	payload := bytes.Repeat([]byte("VALID-ASSET-BYTES-"), 512)

	extSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload)
	}))
	t.Cleanup(extSrv.Close)

	app, srv, _ := newTestLauncherForAssets(t, payload, extSrv.URL+"/model.gguf")
	entry, _ := app.assets.get("test-rzb-0.6b")
	body, _ := json.Marshal(map[string]any{"token": app.token, "assetId": "test-rzb-0.6b"})

	resp, err := http.Post(srv.URL+"/local/assets/download", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if app.assets.snapshot(entry).Ready {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if snap := app.assets.snapshot(entry); !snap.Ready || snap.SourceKind != "external" {
		t.Fatalf("expected ready from external, got %+v", snap)
	}

	// Delete
	delResp, err := http.Post(srv.URL+"/local/assets/delete", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	delResp.Body.Close()
	if app.assets.snapshot(entry).Ready {
		t.Fatal("expected asset not ready after delete")
	}

	// Corrupted payload must fail SHA-256
	badPayload := append([]byte(nil), payload...)
	badPayload[0] ^= 0xff
	badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(badPayload)
	}))
	t.Cleanup(badSrv.Close)

	entry.spec.ExternalURL = badSrv.URL + "/bad.gguf"
	resp2, err := http.Post(srv.URL+"/local/assets/download", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()

	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if app.assets.snapshot(entry).Phase == "error" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if s := app.assets.snapshot(entry); s.Phase != "error" || s.Ready {
		t.Fatalf("expected SHA-256 rejection error, got %+v", s)
	}

	// Pending external URL (empty) returns clear message
	entry.spec.ExternalURL = ""
	resp3, err := http.Post(srv.URL+"/local/assets/download", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp3.Body.Close()

	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		s := app.assets.snapshot(entry)
		if s.Phase == "error" && strings.Contains(s.Error, "尚未配置外网下载地址") {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if s := app.assets.snapshot(entry); s.Phase != "error" || !strings.Contains(s.Error, "尚未配置外网下载地址") {
		t.Fatalf("expected pending external URL error, got %+v", s)
	}
}

func TestAssetSecurityValidationAndAuth(t *testing.T) {
	payload := []byte("ASSET-SEC-TEST")
	app, srv, _ := newTestLauncherForAssets(t, payload, "")

	// Unauthorized /local/assets/* must be 403
	badTokenBody, _ := json.Marshal(map[string]any{"token": "wrong"})
	resp, err := http.Post(srv.URL+"/local/assets/status", "application/json", bytes.NewReader(badTokenBody))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for bad token, got %d", resp.StatusCode)
	}

	// Non-loopback URL validation allows ModelScope, mirrors, and internal NAS http(s) direct links,
	// while rejecting non-http(s) schemes and embedded credentials.
	app.cfg.loopback = false
	for _, validURL := range []string{
		defaultAssetURL,
		model4BAssetURL,
		"http://10.0.0.5/models/fishcome-rzb-0.6b-q4_k_m.gguf",
		"https://mirror.example.com/fishcome-rzb-4b-q4_k_m.gguf",
	} {
		if _, err := app.assets.validatedExternalURL(validURL); err != nil {
			t.Fatalf("expected valid direct URL %q to pass, got %v", validURL, err)
		}
	}
	for _, badURL := range []string{
		"ftp://invalid.example.com/a.gguf",
		"file:///C:/models/a.gguf",
		"https://user:pass@modelscope.cn/a.gguf",
		"not-a-url",
	} {
		if _, err := app.assets.validatedExternalURL(badURL); err == nil {
			t.Fatalf("expected invalid URL %q to be rejected", badURL)
		}
	}

	// Explicit invalid sourceUrl returns 400 immediately
	app.cfg.loopback = true
	invalidSrcBody, _ := json.Marshal(map[string]any{"token": app.token, "sourceUrl": "ftp://invalid/file"})
	resp2, err := http.Post(srv.URL+"/local/assets/download", "application/json", bytes.NewReader(invalidSrcBody))
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid sourceUrl, got %d", resp2.StatusCode)
	}
}

func TestDefaultAssetCatalogDualModelsAndLimit(t *testing.T) {
	if maxAssetBytes < int64(4096<<20) {
		t.Fatalf("maxAssetBytes = %d, want >= 4 GiB (%d)", maxAssetBytes, int64(4096<<20))
	}

	// Default ModelScope URLs when env vars are unset
	t.Setenv("FISHCOME_AI_MODEL_URL", "")
	t.Setenv("FISHCOME_AI_MODEL_4B_URL", "")
	defaults := defaultAssetCatalog()
	if len(defaults) != 2 {
		t.Fatalf("defaultAssetCatalog len = %d, want 2", len(defaults))
	}
	if defaults[0].ExternalURL != defaultAssetURL || defaults[1].ExternalURL != model4BAssetURL {
		t.Fatalf("unexpected default ModelScope URLs: %+v", defaults)
	}

	// Environment variable overrides take precedence
	t.Setenv("FISHCOME_AI_MODEL_URL", "https://mirror.example.com/0.6b.gguf")
	t.Setenv("FISHCOME_AI_MODEL_4B_URL", "http://10.0.0.8/models/4b.gguf")

	catalog := defaultAssetCatalog()
	byID := make(map[string]assetSpec, len(catalog))
	for _, spec := range catalog {
		byID[spec.ID] = spec
	}

	small, ok := byID["fishcome-rzb-0.6b-q4_k_m"]
	if !ok {
		t.Fatalf("missing 0.6B spec in catalog: %+v", catalog)
	}
	if small.Kind != "llm-gguf" ||
		small.Filename != "fishcome-rzb-0.6b-q4_k_m.gguf" ||
		small.Bytes != int64(396704608) ||
		small.SHA256 != "db9acfd5d2f74f3b103e8a617ff9834b83fbea7e71f59936710d7c2453579fe1" ||
		small.ExternalURL != "https://mirror.example.com/0.6b.gguf" {
		t.Fatalf("unexpected 0.6B spec: %+v", small)
	}

	large, ok := byID["fishcome-rzb-4b-q4_k_m"]
	if !ok {
		t.Fatalf("missing 4B spec in catalog: %+v", catalog)
	}
	if large.Kind != "llm-gguf" ||
		large.Filename != "fishcome-rzb-4b-q4_k_m.gguf" ||
		large.Bytes != int64(2497280448) ||
		large.SHA256 != "478605c26a999b3b3cd00aa885e0ddcc953f9cc8f1e1c3c97b5560a0647ad200" ||
		large.ExternalURL != "http://10.0.0.8/models/4b.gguf" {
		t.Fatalf("unexpected 4B spec: %+v", large)
	}
}

func TestDualAssetsIndependentManifestScanDownloadDelete(t *testing.T) {
	payloadSmall := bytes.Repeat([]byte("SMALL-0.6B-"), 256)
	payloadLarge := bytes.Repeat([]byte("LARGE-4B-DATA-"), 384)
	sumSmall := sha256.Sum256(payloadSmall)
	sumLarge := sha256.Sum256(payloadLarge)
	specSmall := assetSpec{
		ID:       "test-rzb-0.6b",
		Kind:     "llm-gguf",
		Filename: "test-rzb-0.6b.gguf",
		Bytes:    int64(len(payloadSmall)),
		SHA256:   hex.EncodeToString(sumSmall[:]),
	}
	specLarge := assetSpec{
		ID:       "test-rzb-4b",
		Kind:     "llm-gguf",
		Filename: "test-rzb-4b.gguf",
		Bytes:    int64(len(payloadLarge)),
		SHA256:   hex.EncodeToString(sumLarge[:]),
	}

	peerA, srvA, _ := newTestLauncherForAssets(t, payloadSmall, "")
	peerA.assets = newAssetManager(peerA, specSmall, specLarge)
	entryALarge, _ := peerA.assets.get("test-rzb-4b")
	if err := os.MkdirAll(peerA.assets.assetsDir(), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(peerA.assets.filePath(entryALarge), payloadLarge, 0644); err != nil {
		t.Fatal(err)
	}

	// Manifest reports both assets with independent ready states
	mResp, err := http.Get(srvA.URL + "/assets/manifest")
	if err != nil {
		t.Fatal(err)
	}
	var manifest map[string]any
	_ = json.NewDecoder(mResp.Body).Decode(&manifest)
	mResp.Body.Close()
	items, _ := manifest["assets"].([]any)
	if len(items) != 2 {
		t.Fatalf("manifest assets len = %d, want 2", len(items))
	}
	readyByID := map[string]bool{}
	for _, raw := range items {
		item, _ := raw.(map[string]any)
		readyByID[stringField(item, "id")] = item["ready"] == true
	}
	if readyByID["test-rzb-0.6b"] || !readyByID["test-rzb-4b"] {
		t.Fatalf("unexpected manifest ready states: %+v", readyByID)
	}

	// Peer B scans and downloads only 4B from Peer A
	peerB, srvB, _ := newTestLauncherForAssets(t, payloadSmall, "")
	peerB.assets = newAssetManager(peerB, specSmall, specLarge)
	peerB.joinURL = srvA.URL

	scanSmallBody, _ := json.Marshal(map[string]any{"token": peerB.token, "assetId": "test-rzb-0.6b"})
	respScanSmall, err := http.Post(srvB.URL+"/local/assets/scan", "application/json", bytes.NewReader(scanSmallBody))
	if err != nil {
		t.Fatal(err)
	}
	var scanSmallData map[string]any
	_ = json.NewDecoder(respScanSmall.Body).Decode(&scanSmallData)
	respScanSmall.Body.Close()
	peersSmall, _ := scanSmallData["peers"].([]any)
	if len(peersSmall) != 1 || peersSmall[0].(map[string]any)["ready"] == true {
		t.Fatalf("expected peerA not ready for 0.6b, got %+v", scanSmallData)
	}

	scanLargeBody, _ := json.Marshal(map[string]any{"token": peerB.token, "assetId": "test-rzb-4b"})
	dlResp, err := http.Post(srvB.URL+"/local/assets/download", "application/json", bytes.NewReader(scanLargeBody))
	if err != nil {
		t.Fatal(err)
	}
	dlResp.Body.Close()

	entryBLarge, _ := peerB.assets.get("test-rzb-4b")
	entryBSmall, _ := peerB.assets.get("test-rzb-0.6b")
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if peerB.assets.snapshot(entryBLarge).Ready {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !peerB.assets.snapshot(entryBLarge).Ready {
		t.Fatalf("expected 4B ready after LAN download, got %+v", peerB.assets.snapshot(entryBLarge))
	}
	if peerB.assets.snapshot(entryBSmall).Ready {
		t.Fatal("expected 0.6B to remain not ready")
	}

	// Delete 4B leaves 0.6B untouched
	delResp, err := http.Post(srvB.URL+"/local/assets/delete", "application/json", bytes.NewReader(scanLargeBody))
	if err != nil {
		t.Fatal(err)
	}
	delResp.Body.Close()
	if peerB.assets.snapshot(entryBLarge).Ready {
		t.Fatal("expected 4B not ready after delete")
	}
}
