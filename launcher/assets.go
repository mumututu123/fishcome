package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	defaultAssetID     = "fishcome-rzb-0.6b-q4_k_m"
	defaultAssetFile   = "fishcome-rzb-0.6b-q4_k_m.gguf"
	defaultAssetBytes  = int64(396704608)
	defaultAssetSHA256 = "db9acfd5d2f74f3b103e8a617ff9834b83fbea7e71f59936710d7c2453579fe1"
	defaultAssetURL    = "https://modelscope.cn/models/xfs1010/fishcome-rzb-gguf/resolve/master/fishcome-rzb-0.6b-q4_k_m.gguf"
	model4BAssetID     = "fishcome-rzb-4b-q4_k_m"
	model4BAssetFile   = "fishcome-rzb-4b-q4_k_m.gguf"
	model4BAssetBytes  = int64(2497280448)
	model4BAssetSHA256 = "478605c26a999b3b3cd00aa885e0ddcc953f9cc8f1e1c3c97b5560a0647ad200"
	model4BAssetURL    = "https://modelscope.cn/models/xfs1010/fishcome-rzb-gguf/resolve/master/fishcome-rzb-4b-q4_k_m.gguf"
	maxAssetBytes      = int64(4096 << 20)
)

// assetSpec describes an optional, on-demand large binary asset (LLM model, LoRA, corpus, etc.)
// stored outside www/ so hot updates and portable /download.zip never touch it.
type assetSpec struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"`
	Filename    string `json:"filename"`
	Bytes       int64  `json:"bytes"`
	SHA256      string `json:"sha256"`
	ExternalURL string `json:"-"`
}

type assetRecord struct {
	ID              string `json:"id"`
	Kind            string `json:"kind"`
	Filename        string `json:"filename"`
	Bytes           int64  `json:"bytes"`
	SHA256          string `json:"sha256"`
	LocalURL        string `json:"localUrl"`
	Phase           string `json:"phase"`
	Ready           bool   `json:"ready"`
	SourceKind      string `json:"sourceKind"`
	SourceLabel     string `json:"sourceLabel"`
	DownloadedBytes int64  `json:"downloadedBytes"`
	TotalBytes      int64  `json:"totalBytes"`
	Error           string `json:"error"`
	taskID          uint64
	cancel          context.CancelFunc
}

type assetPeerSource struct {
	URL   string `json:"url"`
	Host  string `json:"host"`
	Ready bool   `json:"ready"`
	Bytes int64  `json:"bytes"`
}

type assetEntry struct {
	spec           assetSpec
	mu             sync.Mutex
	verifyMu       sync.Mutex
	state          assetRecord
	nextTaskID     uint64
	done           chan struct{}
	verifiedSize   int64
	verifiedMod    time.Time
	verifiedDigest string
}

type assetManager struct {
	app       *launcher
	defaultID string
	mu        sync.RWMutex
	entries   map[string]*assetEntry
	order     []string
}

func envOrDefault(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func defaultAssetCatalog() []assetSpec {
	return []assetSpec{
		{
			ID:          defaultAssetID,
			Kind:        "llm-gguf",
			Filename:    defaultAssetFile,
			Bytes:       defaultAssetBytes,
			SHA256:      defaultAssetSHA256,
			ExternalURL: envOrDefault("FISHCOME_AI_MODEL_URL", defaultAssetURL),
		},
		{
			ID:          model4BAssetID,
			Kind:        "llm-gguf",
			Filename:    model4BAssetFile,
			Bytes:       model4BAssetBytes,
			SHA256:      model4BAssetSHA256,
			ExternalURL: envOrDefault("FISHCOME_AI_MODEL_4B_URL", model4BAssetURL),
		},
	}
}

func newAssetManager(app *launcher, specs ...assetSpec) *assetManager {
	if len(specs) == 0 {
		specs = defaultAssetCatalog()
	}
	m := &assetManager{
		app:     app,
		entries: make(map[string]*assetEntry, len(specs)),
	}
	for _, spec := range specs {
		m.register(spec)
	}
	return m
}

func (e *assetEntry) localURL() string {
	return "/local/assets/" + e.spec.ID + "/" + e.spec.Filename
}

func (m *assetManager) register(spec assetSpec) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.defaultID == "" {
		m.defaultID = spec.ID
	}
	if _, exists := m.entries[spec.ID]; !exists {
		m.order = append(m.order, spec.ID)
	}
	entry := &assetEntry{spec: spec}
	entry.state = assetRecord{
		ID:         spec.ID,
		Kind:       spec.Kind,
		Filename:   spec.Filename,
		Bytes:      spec.Bytes,
		SHA256:     spec.SHA256,
		LocalURL:   entry.localURL(),
		Phase:      "idle",
		TotalBytes: spec.Bytes,
	}
	m.entries[spec.ID] = entry
}

func (m *assetManager) get(id string) (*assetEntry, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if strings.TrimSpace(id) == "" {
		id = m.defaultID
	}
	e, ok := m.entries[id]
	return e, ok
}

func (m *assetManager) assetsDir() string {
	return filepath.Join(m.app.root, "models")
}

func (m *assetManager) filePath(e *assetEntry) string {
	return filepath.Join(m.assetsDir(), e.spec.Filename)
}

func (m *assetManager) partPath(e *assetEntry, taskID uint64) string {
	return filepath.Join(m.assetsDir(), fmt.Sprintf("%s.%d.part", e.spec.Filename, taskID))
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (m *assetManager) isReadyOnDisk(e *assetEntry) (bool, int64, string) {
	path := m.filePath(e)
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxAssetBytes {
		return false, 0, ""
	}
	if e.spec.Bytes > 0 && info.Size() != e.spec.Bytes {
		return false, info.Size(), ""
	}

	e.mu.Lock()
	cached := e.verifiedDigest != "" && e.verifiedSize == info.Size() && e.verifiedMod.Equal(info.ModTime())
	digest := e.verifiedDigest
	e.mu.Unlock()

	if !cached {
		e.verifyMu.Lock()
		e.mu.Lock()
		cached = e.verifiedDigest != "" && e.verifiedSize == info.Size() && e.verifiedMod.Equal(info.ModTime())
		digest = e.verifiedDigest
		e.mu.Unlock()
		if !cached {
			sum, err := fileSHA256(path)
			if err != nil {
				e.verifyMu.Unlock()
				return false, info.Size(), ""
			}
			digest = sum
			e.mu.Lock()
			e.verifiedSize = info.Size()
			e.verifiedMod = info.ModTime()
			e.verifiedDigest = digest
			e.mu.Unlock()
		}
		e.verifyMu.Unlock()
	}

	if e.spec.SHA256 != "" && !strings.EqualFold(digest, e.spec.SHA256) {
		return false, info.Size(), digest
	}
	return true, info.Size(), digest
}

func (m *assetManager) snapshot(e *assetEntry) assetRecord {
	ready, size, _ := m.isReadyOnDisk(e)
	e.mu.Lock()
	defer e.mu.Unlock()
	rec := e.state
	rec.Ready = ready
	rec.ID = e.spec.ID
	rec.Kind = e.spec.Kind
	rec.Filename = e.spec.Filename
	rec.Bytes = e.spec.Bytes
	rec.SHA256 = e.spec.SHA256
	rec.LocalURL = e.localURL()
	if ready && rec.Phase != "probing" && rec.Phase != "downloading" && rec.Phase != "verifying" {
		rec.Phase = "ready"
		rec.DownloadedBytes = size
		rec.TotalBytes = size
		if rec.SourceKind == "" {
			rec.SourceKind = "local"
			rec.SourceLabel = "本地已缓存"
		}
		rec.Error = ""
	} else if !ready && rec.Phase == "ready" {
		rec.Phase = "idle"
		rec.DownloadedBytes = 0
		rec.TotalBytes = e.spec.Bytes
		rec.SourceKind = ""
		rec.SourceLabel = ""
	}
	return rec
}

func (m *assetManager) serveManifest(w http.ResponseWriter, r *http.Request) {
	m.mu.RLock()
	ids := slices.Clone(m.order)
	m.mu.RUnlock()

	assets := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		e, ok := m.get(id)
		if !ok {
			continue
		}
		ready, size, digest := m.isReadyOnDisk(e)
		if !ready {
			size = e.spec.Bytes
			digest = e.spec.SHA256
		}
		assets = append(assets, map[string]any{
			"id":       e.spec.ID,
			"kind":     e.spec.Kind,
			"filename": e.spec.Filename,
			"bytes":    size,
			"sha256":   digest,
			"ready":    ready,
		})
	}
	w.Header().Set("Cache-Control", "no-store")
	respond(w, http.StatusOK, map[string]any{"ok": true, "assets": assets})
}

func (m *assetManager) serveAssetFile(w http.ResponseWriter, r *http.Request, id string) {
	e, ok := m.get(id)
	if !ok {
		failure(w, http.StatusNotFound, "找不到指定的资源")
		return
	}
	ready, _, _ := m.isReadyOnDisk(e)
	if !ready {
		failure(w, http.StatusNotFound, "本机尚未缓存该资源")
		return
	}
	f, err := os.Open(m.filePath(e))
	if err != nil {
		failure(w, http.StatusNotFound, "本机尚未缓存该资源")
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		failure(w, http.StatusNotFound, "本机尚未缓存该资源")
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	http.ServeContent(w, r, e.spec.Filename, info.ModTime(), f)
}

func (m *assetManager) handleLocal(w http.ResponseWriter, r *http.Request, body map[string]any) {
	e, ok := m.get(stringField(body, "assetId"))
	if !ok {
		failure(w, http.StatusNotFound, "找不到指定的资源")
		return
	}
	switch r.URL.Path {
	case "/local/assets/status":
		respond(w, http.StatusOK, map[string]any{"ok": true, "asset": m.snapshot(e)})
	case "/local/assets/scan":
		peers := m.scanPeers(r.Context(), e, extractPeerList(body))
		respond(w, http.StatusOK, map[string]any{
			"ok":            true,
			"asset":         m.snapshot(e),
			"peers":         peers,
			"hasDefaultExt": strings.TrimSpace(e.spec.ExternalURL) != "",
		})
	case "/local/assets/download":
		state, err := m.startDownload(e, extractPeerList(body), strings.TrimSpace(stringField(body, "sourceUrl")))
		if err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, errAssetDownloadConflict) {
				status = http.StatusConflict
			}
			failure(w, status, err.Error())
			return
		}
		respond(w, http.StatusOK, map[string]any{"ok": true, "asset": state})
	case "/local/assets/cancel":
		m.cancelDownload(e)
		respond(w, http.StatusOK, map[string]any{"ok": true, "asset": m.snapshot(e)})
	case "/local/assets/delete":
		if err := m.deleteAsset(e); err != nil {
			failure(w, http.StatusInternalServerError, err.Error())
			return
		}
		respond(w, http.StatusOK, map[string]any{"ok": true, "asset": m.snapshot(e)})
	default:
		failure(w, http.StatusNotFound, "找不到本地资源接口")
	}
}

func extractPeerList(body map[string]any) []string {
	var extraPeers []string
	if rawPeers, ok := body["peers"].([]any); ok {
		for _, item := range rawPeers[:min(16, len(rawPeers))] {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				extraPeers = append(extraPeers, strings.TrimSpace(s))
			}
		}
	}
	return extraPeers
}

func (m *assetManager) scanPeers(ctx context.Context, e *assetEntry, extraPeers []string) []assetPeerSource {
	candidates := m.collectPeerCandidates(extraPeers)
	if len(candidates) == 0 {
		return nil
	}
	scanCtx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()

	results := make([]assetPeerSource, len(candidates))
	valid := make([]bool, len(candidates))
	var wg sync.WaitGroup
	for i, rawPeer := range candidates {
		wg.Add(1)
		go func(idx int, raw string) {
			defer wg.Done()
			peer, err := resolvePeer(scanCtx, raw)
			if err != nil {
				return
			}
			ready := m.probePeerAsset(scanCtx, peer, e)
			results[idx] = assetPeerSource{
				URL:   raw,
				Host:  peer.URL.Host,
				Ready: ready,
				Bytes: e.spec.Bytes,
			}
			valid[idx] = true
		}(i, rawPeer)
	}
	wg.Wait()

	out := make([]assetPeerSource, 0, len(candidates))
	for i, ok := range valid {
		if ok {
			out = append(out, results[i])
		}
	}
	return out
}

var errAssetDownloadConflict = errors.New("资源正在下载中")

func (m *assetManager) startDownload(e *assetEntry, extraPeers []string, sourceURL string) (assetRecord, error) {
	if ready, _, _ := m.isReadyOnDisk(e); ready {
		return m.snapshot(e), nil
	}

	// Upfront validation of explicit sourceURL so invalid input fails fast with 400.
	var explicitExternal *url.URL
	var candidates []string
	sourceURL = strings.TrimSpace(sourceURL)
	if sourceURL != "" {
		if strings.HasPrefix(strings.ToUpper(sourceURL), "YL1.") {
			if _, err := decodeInvite(sourceURL); err != nil {
				return assetRecord{}, err
			}
			candidates = m.collectPeerCandidates(append([]string{sourceURL}, extraPeers...))
		} else if isDirectDownloadURL(sourceURL) {
			u, err := m.validatedExternalURL(sourceURL)
			if err != nil {
				return assetRecord{}, err
			}
			explicitExternal = u
		} else if _, err := canonicalEndpoint(sourceURL); err == nil {
			candidates = m.collectPeerCandidates(append([]string{sourceURL}, extraPeers...))
		} else {
			return assetRecord{}, errors.New("同步地址格式无效，请输入同事邀请码、局域网地址或 http(s):// 下载直链")
		}
	} else {
		candidates = m.collectPeerCandidates(extraPeers)
	}

	e.mu.Lock()
	if e.state.Phase == "probing" || e.state.Phase == "downloading" || e.state.Phase == "verifying" {
		e.mu.Unlock()
		return assetRecord{}, errAssetDownloadConflict
	}
	e.nextTaskID++
	taskID := e.nextTaskID
	ctx, cancel := context.WithCancel(m.app.ctx)
	done := make(chan struct{})
	e.done = done
	e.state = assetRecord{
		ID:              e.spec.ID,
		Kind:            e.spec.Kind,
		Filename:        e.spec.Filename,
		Bytes:           e.spec.Bytes,
		SHA256:          e.spec.SHA256,
		LocalURL:        e.localURL(),
		Phase:           "probing",
		SourceLabel:     "正在探测局域网同事资源…",
		DownloadedBytes: 0,
		TotalBytes:      e.spec.Bytes,
		taskID:          taskID,
		cancel:          cancel,
	}
	snap := e.state
	e.mu.Unlock()

	go m.runDownload(ctx, cancel, done, e, taskID, candidates, explicitExternal)
	return snap, nil
}

func isDirectDownloadURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return false
	}
	if u.Scheme == "https" {
		return true
	}
	// Bare http://host:port (no file path) is treated as a LAN launcher peer; http://.../path is a direct file URL.
	return u.Scheme == "http" && u.Path != "" && u.Path != "/"
}

func (m *assetManager) cancelDownload(e *assetEntry) chan struct{} {
	e.mu.Lock()
	cancel := e.state.cancel
	oldTask := e.state.taskID
	done := e.done
	e.state.cancel = nil
	e.nextTaskID++
	if e.state.Phase == "probing" || e.state.Phase == "downloading" || e.state.Phase == "verifying" {
		e.state.Phase = "idle"
		e.state.SourceKind = ""
		e.state.SourceLabel = ""
		e.state.DownloadedBytes = 0
		e.state.TotalBytes = e.spec.Bytes
		e.state.Error = ""
		e.state.taskID = 0
	}
	e.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if oldTask > 0 {
		_ = os.Remove(m.partPath(e, oldTask))
	}
	return done
}

func (m *assetManager) deleteAsset(e *assetEntry) error {
	if done := m.cancelDownload(e); done != nil {
		<-done
	}
	err := os.Remove(m.filePath(e))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	e.mu.Lock()
	e.verifiedSize = 0
	e.verifiedMod = time.Time{}
	e.verifiedDigest = ""
	e.state = assetRecord{
		ID:         e.spec.ID,
		Kind:       e.spec.Kind,
		Filename:   e.spec.Filename,
		Bytes:      e.spec.Bytes,
		SHA256:     e.spec.SHA256,
		LocalURL:   e.localURL(),
		Phase:      "idle",
		TotalBytes: e.spec.Bytes,
	}
	e.mu.Unlock()
	return nil
}

func (m *assetManager) collectPeerCandidates(extraPeers []string) []string {
	seen := make(map[string]bool)
	selfURLs := make(map[string]bool)
	for _, u := range m.app.urls {
		selfURLs[strings.ToLower(strings.TrimSpace(u))] = true
	}
	var out []string
	add := func(raw string) {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return
		}
		endpoint := raw
		if strings.HasPrefix(strings.ToUpper(raw), "YL1.") {
			decoded, err := decodeInvite(raw)
			if err != nil {
				return
			}
			endpoint = decoded
		}
		canon, err := canonicalEndpoint(endpoint)
		if err != nil {
			return
		}
		key := strings.ToLower(canon.String())
		if selfURLs[key] || seen[key] {
			return
		}
		seen[key] = true
		out = append(out, canon.String())
	}
	for _, p := range extraPeers {
		add(p)
	}
	if m.app.joinURL != "" {
		add(m.app.joinURL)
	}
	_, hints := m.app.collectStatus()
	for _, h := range hints {
		add(h.URL)
	}
	return out
}

func (m *assetManager) updateState(e *assetEntry, taskID uint64, fn func(*assetRecord)) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.state.taskID != taskID {
		return false
	}
	fn(&e.state)
	return true
}

func (m *assetManager) runDownload(ctx context.Context, cancel context.CancelFunc, done chan struct{}, e *assetEntry, taskID uint64, candidates []string, explicitExternal *url.URL) {
	defer close(done)
	defer cancel()

	// 1. LAN-first unless the user explicitly specified an external URL
	if explicitExternal == nil {
		for _, rawPeer := range candidates {
			if ctx.Err() != nil {
				return
			}
			peer, err := resolvePeer(ctx, rawPeer)
			if err != nil {
				continue
			}
			if !m.probePeerAsset(ctx, peer, e) {
				continue
			}
			label := fmt.Sprintf("局域网同事（%s）", peer.URL.Host)
			if !m.updateState(e, taskID, func(s *assetRecord) {
				s.Phase = "downloading"
				s.SourceKind = "lan"
				s.SourceLabel = label
				s.DownloadedBytes = 0
				s.TotalBytes = e.spec.Bytes
				s.Error = ""
			}) {
				return
			}
			dlURL := &url.URL{
				Scheme: "http",
				Host:   net.JoinHostPort(peer.IP.String(), peer.URL.Port()),
				Path:   "/assets/" + e.spec.ID,
			}
			if err := m.streamAndVerify(ctx, e, taskID, dlURL, true); err == nil {
				m.finishReady(e, taskID, "lan", label)
				return
			}
			if ctx.Err() != nil {
				return
			}
		}
	}

	// 2. Fallback to external URL (explicit or configured; empty means not published yet)
	if ctx.Err() != nil {
		return
	}
	extURL := explicitExternal
	if extURL == nil {
		rawExt := strings.TrimSpace(e.spec.ExternalURL)
		if rawExt == "" {
			m.finishError(e, taskID, "局域网暂未检测到可用模型，且尚未配置外网下载地址；请先选择有模型的同事地址或填入外网链接")
			return
		}
		var err error
		extURL, err = m.validatedExternalURL(rawExt)
		if err != nil {
			m.finishError(e, taskID, err.Error())
			return
		}
	}
	if !m.updateState(e, taskID, func(s *assetRecord) {
		s.Phase = "downloading"
		s.SourceKind = "external"
		s.SourceLabel = "外网下载源"
		s.DownloadedBytes = 0
		s.TotalBytes = e.spec.Bytes
		s.Error = ""
	}) {
		return
	}
	if err := m.streamAndVerify(ctx, e, taskID, extURL, false); err != nil {
		if ctx.Err() != nil {
			return
		}
		m.finishError(e, taskID, err.Error())
		return
	}
	m.finishReady(e, taskID, "external", "外网下载源")
}

func (m *assetManager) probePeerAsset(ctx context.Context, peer peerEndpoint, e *assetEntry) bool {
	probeCtx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()
	res, err := peer.fetch(probeCtx, "/assets/manifest", nil)
	if err != nil || res["ok"] != true {
		return false
	}
	items, _ := res["assets"].([]any)
	for _, raw := range items {
		item, _ := raw.(map[string]any)
		if item == nil || stringField(item, "id") != e.spec.ID || item["ready"] != true {
			continue
		}
		if e.spec.SHA256 != "" && !strings.EqualFold(stringField(item, "sha256"), e.spec.SHA256) {
			return false
		}
		return true
	}
	return false
}

func (m *assetManager) validatedExternalURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.User != nil {
		return nil, errors.New("资源下载地址格式无效")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, errors.New("仅支持 http:// 或 https:// 下载直链")
	}
	return u, nil
}

func (m *assetManager) streamAndVerify(ctx context.Context, e *assetEntry, taskID uint64, target *url.URL, isLAN bool) error {
	if err := os.MkdirAll(m.assetsDir(), 0755); err != nil {
		return fmt.Errorf("无法创建资源目录：%w", err)
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	defer tr.CloseIdleConnections()
	if isLAN {
		tr.Proxy = nil
	}
	httpClient := &http.Client{
		Transport: tr,
		Timeout:   20 * time.Minute,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			switch {
			case isLAN:
				return http.ErrUseLastResponse
			case len(via) > 5:
				return errors.New("资源下载重定向次数过多")
			case (req.URL.Scheme == "http" || req.URL.Scheme == "https") && req.URL.Host != "" && req.URL.User == nil:
				return nil
			default:
				return errors.New("资源下载重定向地址无效")
			}
		},
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "fishcome-launcher/"+version)

	resp, err := httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("资源下载连接失败：%w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("资源下载失败（HTTP %d）", resp.StatusCode)
	}
	if resp.ContentLength > maxAssetBytes {
		return errors.New("资源文件体积超过上限")
	}

	total := resp.ContentLength
	if total <= 0 {
		total = e.spec.Bytes
	}
	m.updateState(e, taskID, func(s *assetRecord) {
		s.TotalBytes = total
		s.DownloadedBytes = 0
	})

	part := m.partPath(e, taskID)
	_ = os.Remove(part)
	out, err := os.OpenFile(part, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		return fmt.Errorf("无法写入资源文件：%w", err)
	}
	cleanup := func() {
		_ = out.Close()
		_ = os.Remove(part)
	}

	hasher := sha256.New()
	buf := make([]byte, 128<<10)
	var written int64
	lastTick := time.Now()
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			written += int64(n)
			if written > maxAssetBytes {
				cleanup()
				return errors.New("资源文件体积超过上限")
			}
			if _, werr := out.Write(buf[:n]); werr != nil {
				cleanup()
				return fmt.Errorf("写入资源文件失败：%w", werr)
			}
			_, _ = hasher.Write(buf[:n])
			if time.Since(lastTick) >= 120*time.Millisecond {
				wCopy := written
				m.updateState(e, taskID, func(s *assetRecord) {
					s.DownloadedBytes = wCopy
				})
				lastTick = time.Now()
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			cleanup()
			return fmt.Errorf("资源下载中断：%w", readErr)
		}
	}

	if err := out.Close(); err != nil {
		_ = os.Remove(part)
		return err
	}

	m.updateState(e, taskID, func(s *assetRecord) {
		s.Phase = "verifying"
		s.DownloadedBytes = written
		if s.TotalBytes <= 0 {
			s.TotalBytes = written
		}
	})

	if e.spec.Bytes > 0 && written != e.spec.Bytes {
		_ = os.Remove(part)
		return fmt.Errorf("资源文件大小不匹配（期望 %d 字节，实际 %d 字节）", e.spec.Bytes, written)
	}
	digest := hex.EncodeToString(hasher.Sum(nil))
	if e.spec.SHA256 != "" && !strings.EqualFold(digest, e.spec.SHA256) {
		_ = os.Remove(part)
		return errors.New("资源文件 SHA-256 校验失败，已自动清理")
	}

	// Guard against cancel/delete arriving during verification before renaming into place.
	if ctx.Err() != nil || !m.updateState(e, taskID, func(*assetRecord) {}) {
		_ = os.Remove(part)
		return context.Canceled
	}
	finalPath := m.filePath(e)
	_ = os.Remove(finalPath)
	if err := os.Rename(part, finalPath); err != nil {
		_ = os.Remove(part)
		return fmt.Errorf("保存资源文件失败：%w", err)
	}

	if info, err := os.Stat(finalPath); err == nil {
		e.mu.Lock()
		e.verifiedSize = info.Size()
		e.verifiedMod = info.ModTime()
		e.verifiedDigest = digest
		e.mu.Unlock()
	}
	return nil
}

func (m *assetManager) finishReady(e *assetEntry, taskID uint64, kind, label string) {
	_, size, _ := m.isReadyOnDisk(e)
	m.updateState(e, taskID, func(s *assetRecord) {
		s.Phase = "ready"
		s.Ready = true
		s.SourceKind = kind
		s.SourceLabel = label
		s.DownloadedBytes = size
		s.TotalBytes = size
		s.Error = ""
		s.cancel = nil
	})
}

func (m *assetManager) finishError(e *assetEntry, taskID uint64, msg string) {
	m.updateState(e, taskID, func(s *assetRecord) {
		if s.Phase == "idle" {
			return
		}
		s.Phase = "error"
		s.Ready = false
		s.Error = msg
		s.cancel = nil
	})
}
