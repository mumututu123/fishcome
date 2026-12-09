package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	fishcrypto "fishcome/internal/crypto"
	"fishcome/internal/mesh"
	"fishcome/internal/profile"
	"fishcome/internal/sim"
)

type hint struct {
	ID  string `json:"id"`
	URL string `json:"url"`
}

const clientIdleTTL = time.Minute

type client struct {
	id, nick, actor string
	peers           int
	hints           []hint
	queue           chan []byte
	stream          chan struct{}
	disconnectedAt  time.Time
}

type clientStatus struct {
	ID    string `json:"id"`
	Nick  string `json:"nick"`
	Peers int    `json:"peers"`
	URL   string `json:"url"`
}

func respond(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func failure(w http.ResponseWriter, status int, message string) {
	respond(w, status, map[string]any{"ok": false, "error": message})
}

func stringField(body map[string]any, key string) string {
	result, _ := body[key].(string)
	return result
}

func parseBody(w http.ResponseWriter, r *http.Request) (map[string]any, error) {
	if len(r.TransferEncoding) != 0 {
		return nil, errors.New("不支持分块请求")
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 65536))
	if err != nil {
		return nil, errors.New("请求体积过大或读取失败")
	}
	var body map[string]any
	if json.Unmarshal(data, &body) != nil || body == nil {
		return nil, errors.New("请求内容无效")
	}
	return body, nil
}

func remoteIP(r *http.Request) net.IP {
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	return net.ParseIP(host)
}

func (app *launcher) local(r *http.Request) bool {
	port := strconv.Itoa(app.cfg.port)
	address := "127.0.0.1:" + port
	localhost := "localhost:" + port
	origin := r.Header.Get("Origin")
	return remoteIP(r).IsLoopback() &&
		(strings.EqualFold(r.Host, address) || strings.EqualFold(r.Host, localhost)) &&
		(origin == "" || origin == "http://"+address || origin == "http://"+localhost)
}

func (app *launcher) authorized(r *http.Request, token string) bool {
	return app.local(r) && subtle.ConstantTimeCompare([]byte(token), []byte(app.token)) == 1
}

func (app *launcher) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && r.URL.Path != "/ws" &&
		strings.Contains(strings.ToLower(strings.Join(r.Header.Values("Upgrade"), ",")), mesh.UpgradeProtocol) {
		if !localPeerIP(remoteIP(r)) {
			failure(w, http.StatusForbidden, "只支持内网或本机直连")
			return
		}
		targetProfile := r.URL.Query().Get("profile")
		targetActor := r.URL.Query().Get("actor")
		mesh.Transport{OnConnect: func(c *mesh.Conn) { app.acceptMeshFor(c, targetProfile, targetActor) }}.Handler(http.HandlerFunc(app.serveHTTPInner)).ServeHTTP(w, r)
		return
	}
	app.serveHTTPInner(w, r)
}

func (app *launcher) serveHTTPInner(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cross-Origin-Opener-Policy", "same-origin")
	w.Header().Set("Cross-Origin-Embedder-Policy", "require-corp")
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/ws":
		app.serveWS(w, r)
	case strings.HasPrefix(r.URL.Path, "/local/world/"):
		app.serveWorld(w, r)
	case strings.HasPrefix(r.URL.Path, "/local/migrate/"):
		app.serveMigrate(w, r)
	case r.Method == http.MethodGet || r.Method == http.MethodHead:
		app.get(w, r)
	case r.Method == http.MethodPost && (strings.HasPrefix(r.URL.Path, "/local/") || r.URL.Path == "/signal"):
		body, err := parseBody(w, r)
		if err != nil {
			failure(w, http.StatusBadRequest, err.Error())
			return
		}
		if r.URL.Path == "/signal" {
			app.signal(w, r, body)
			return
		}
		if !app.authorized(r, stringField(body, "token")) {
			failure(w, http.StatusForbidden, "本地通道未授权")
			return
		}
		if strings.HasPrefix(r.URL.Path, "/local/update/") {
			app.update.handle(w, r, body)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/local/assets/") {
			if app.assets == nil {
				failure(w, http.StatusServiceUnavailable, "资产服务未就绪")
				return
			}
			app.assets.handleLocal(w, r, body)
			return
		}
		app.localAction(w, r, body)
	default:
		failure(w, http.StatusBadRequest, "请求无效")
	}
}

func (app *launcher) get(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/health":
		nonce, ready, failed := app.update.health()
		w.Header().Set("Cache-Control", "no-store")
		respond(w, http.StatusOK, map[string]any{
			"ok": true, "name": "tide", "version": version, "rulesVersion": app.rulesVersion,
			"rules": app.rules, "handoffNonce": nonce, "handoffReady": ready, "handoffFailed": failed,
		})
	case "/status":
		app.status(w)
	case "/local/meta":
		if !app.local(r) {
			failure(w, http.StatusForbidden, "本地通道未授权")
			return
		}
		addresses := app.currentURLs()
		urls := make([]string, 0, len(addresses))
		for _, address := range addresses {
			code, _ := encodeInvite(address, "")
			urls = append(urls, code)
		}
		w.Header().Set("Cache-Control", "no-store")
		respond(w, http.StatusOK, map[string]any{
			"token": app.token, "url": urls[0], "urls": urls, "joinUrl": app.joinURL,
			"version": version, "rulesVersion": app.rulesVersion, "rules": app.rules, "assetSuffix": assetSuffix(),
			"releaseRepo":     releaseRepo,
			"runningFromRoot": sameInstallPath(app.baseDir, app.root),
		})
	case "/local/profiles":
		app.serveProfiles(w, r)
	case "/local/events":
		app.events(w, r)
	case "/assets/manifest":
		if app.assets == nil {
			failure(w, http.StatusServiceUnavailable, "资产服务未就绪")
			return
		}
		app.assets.serveManifest(w, r)
	case "/invite", "/download.zip":
		if r.URL.Path == "/download.zip" && !app.update.available() {
			failure(w, http.StatusServiceUnavailable, "启动器正在更新交接中，请稍后再试")
			return
		}
		code, err := app.requestInvite(r.URL.Query().Get("invite"))
		if err != nil {
			failure(w, http.StatusBadRequest, err.Error())
			return
		}
		if r.URL.Path == "/invite" {
			respond(w, http.StatusOK, map[string]string{"invite": code, "assetSuffix": assetSuffix()})
			return
		}
		release, err := app.acquireDownloadSlot(r.Context())
		if err != nil {
			return
		}
		defer release()
		tmpl, err := app.getPackageTemplate(r.Context())
		if err != nil {
			if r.Context().Err() != nil {
				return
			}
			failure(w, http.StatusBadRequest, "暂时无法创建启动包")
			return
		}
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Disposition", "attachment; filename="+packageName(version))
		controller := http.NewResponseController(w)
		_ = controller.SetWriteDeadline(time.Now().Add(60 * time.Second))
		defer controller.SetWriteDeadline(time.Time{})
		_ = app.writeDownloadPackageWithTemplate(w, tmpl, code)
	default:
		if rest, ok := strings.CutPrefix(r.URL.Path, "/assets/"); ok && rest != "" {
			id := strings.SplitN(rest, "/", 2)[0]
			if id != "" && id != "manifest" {
				if app.assets == nil {
					failure(w, http.StatusServiceUnavailable, "资产服务未就绪")
					return
				}
				app.assets.serveAssetFile(w, r, id)
				return
			}
		}
		if rest, ok := strings.CutPrefix(r.URL.Path, "/local/assets/"); ok && rest != "" {
			if !app.local(r) {
				failure(w, http.StatusForbidden, "本地通道未授权")
				return
			}
			id := strings.SplitN(rest, "/", 2)[0]
			if id != "" {
				if app.assets == nil {
					failure(w, http.StatusServiceUnavailable, "资产服务未就绪")
					return
				}
				app.assets.serveAssetFile(w, r, id)
				return
			}
		}
		app.static(w, r)
	}
}

func (app *launcher) static(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/")
	if r.URL.Path == "/" {
		name = "welcome.html"
		if remoteIP(r).IsLoopback() {
			name = "index.html"
		}
	}
	if !filepath.IsLocal(name) || strings.ContainsAny(name, "\\:\x00") {
		failure(w, http.StatusBadRequest, "路径无效")
		return
	}
	file, err := os.OpenInRoot(app.www, filepath.FromSlash(name))
	if err != nil {
		failure(w, http.StatusNotFound, "找不到网页资源")
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		failure(w, http.StatusNotFound, "找不到网页资源")
		return
	}
	contentType := map[string]string{
		".html": "text/html; charset=utf-8", ".js": "text/javascript; charset=utf-8",
		".mjs": "text/javascript; charset=utf-8", ".wasm": "application/wasm",
		".css": "text/css; charset=utf-8", ".svg": "image/svg+xml", ".json": "application/json; charset=utf-8",
	}[strings.ToLower(filepath.Ext(name))]
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-cache")
	http.ServeContent(w, r, name, info.ModTime(), file)
}

func (app *launcher) publishedInvite() string {
	actor := app.activeNativeActor()
	if actor == "" {
		app.clientsMu.Lock()
		var selected *client
		for _, candidate := range app.clients {
			if candidate.stream != nil && candidate.actor != "" && (selected == nil || candidate.id < selected.id) {
				selected = candidate
			}
		}
		if selected != nil {
			actor = selected.actor
		}
		app.clientsMu.Unlock()
	}
	code, _ := encodeInvite(app.currentURLs()[0], actor)
	return code
}

func (app *launcher) activeNativeActor() string {
	app.nativeMu.Lock()
	profiles := make([]*nativeProfile, 0, len(app.nativeProfiles))
	for _, p := range app.nativeProfiles {
		profiles = append(profiles, p)
	}
	app.nativeMu.Unlock()
	bestNode, bestActor := "", ""
	for _, p := range profiles {
		p.mu.Lock()
		online := !p.closed && p.lease != nil && p.lease.Active() && p.runtime != nil
		rt := p.runtime
		p.mu.Unlock()
		if !online {
			continue
		}
		hello := rt.Hello()
		nodeID, _ := hello["nodeId"].(string)
		actor, _ := hello["actor"].(string)
		if actor != "" && (bestActor == "" || nodeID < bestNode) {
			bestNode, bestActor = nodeID, actor
		}
	}
	return bestActor
}

func (app *launcher) requestInvite(raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return app.publishedInvite(), nil
	}
	code, err := normalizeInvite(raw)
	if err != nil {
		return "", err
	}
	endpoint, err := decodeInvite(code)
	if err != nil {
		return "", err
	}
	if !slices.Contains(app.currentURLs(), endpoint) {
		return "", errors.New("邀请码不属于此入口")
	}
	return code, nil
}

func (app *launcher) collectStatus() ([]clientStatus, []hint) {
	app.clientsMu.Lock()
	defer app.clientsMu.Unlock()
	return app.collectStatusLocked()
}

func (app *launcher) acquireDownloadSlot(ctx context.Context) (func(), error) {
	app.downloadSemOnce.Do(func() {
		if app.downloadSem == nil {
			app.downloadSem = make(chan struct{}, 4)
		}
	})
	sem := app.downloadSem
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case sem <- struct{}{}:
		return func() { <-sem }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (app *launcher) pruneClients(interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-app.ctx.Done():
			return
		case <-ticker.C:
			app.clientsMu.Lock()
			app.pruneStaleClientsLocked(time.Now(), clientIdleTTL)
			app.clientsMu.Unlock()
		}
	}
}

func (app *launcher) pruneStaleClientsLocked(now time.Time, maxAge time.Duration) {
	for id, candidate := range app.clients {
		if candidate.stream != nil {
			continue
		}
		if !candidate.disconnectedAt.IsZero() && now.Sub(candidate.disconnectedAt) >= maxAge {
			delete(app.clients, id)
		}
	}
}

func (app *launcher) collectStatusLocked() ([]clientStatus, []hint) {
	app.pruneStaleClientsLocked(time.Now(), clientIdleTTL)
	code, _ := encodeInvite(app.currentURLs()[0], "")
	clients := make([]clientStatus, 0, len(app.clients))
	hints := make([]hint, 0)
	for _, client := range app.clients {
		if client.stream == nil {
			continue
		}
		clients = append(clients, clientStatus{ID: client.id, Nick: client.nick, Peers: client.peers, URL: code})
		count := min(20-len(hints), len(client.hints))
		hints = append(hints, client.hints[:count]...)
	}
	return clients, hints
}

func (app *launcher) status(w http.ResponseWriter) {
	clients, hints := app.collectStatus()
	respond(w, http.StatusOK, map[string]any{
		"ok": true, "version": version, "rulesVersion": app.rulesVersion, "rules": app.rules,
		"clients": clients, "hints": hints, "assetSuffix": assetSuffix(),
	})
}

func (client *client) closeStream() {
	if client.stream != nil {
		close(client.stream)
		client.stream = nil
	}
}

func (app *launcher) events(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	if !app.authorized(r, query.Get("token")) {
		failure(w, http.StatusForbidden, "本地通道未授权")
		return
	}
	app.clientsMu.Lock()
	client := app.clients[query.Get("node")]
	if client == nil {
		app.clientsMu.Unlock()
		failure(w, http.StatusForbidden, "本地通道未授权")
		return
	}
	client.closeStream()
	stream := make(chan struct{})
	client.stream = stream
	client.disconnectedAt = time.Time{}
	app.clientsMu.Unlock()
	defer func() {
		app.clientsMu.Lock()
		defer app.clientsMu.Unlock()
		if client.stream == stream {
			client.closeStream()
			client.disconnectedAt = time.Now()
		}
	}()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	controller := http.NewResponseController(w)
	send := func(message string) error {
		_ = controller.SetWriteDeadline(time.Now().Add(10 * time.Second))
		defer controller.SetWriteDeadline(time.Time{})
		if _, err := io.WriteString(w, message); err != nil {
			return err
		}
		return controller.Flush()
	}
	if send(": ready\n\n") != nil {
		return
	}
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-stream:
			return
		case data := <-client.queue:
			if send("data: "+string(data)+"\n\n") != nil {
				return
			}
		case <-heartbeat.C:
			if send(": heartbeat\n\n") != nil {
				return
			}
		}
	}
}

func nicknameLength(nick string) int {
	return len(utf16.Encode([]rune(nick)))
}

func normalizeHints(values any) []hint {
	entries, _ := values.([]any)
	result := make([]hint, 0)
	for _, item := range entries[:min(12, len(entries))] {
		raw, _ := item.(map[string]any)
		code, err := normalizeInvite(stringField(raw, "url"))
		if err == nil && code != "" {
			result = append(result, hint{ID: stringField(raw, "id"), URL: code})
		}
	}
	return result
}

func (app *launcher) localAction(w http.ResponseWriter, r *http.Request, body map[string]any) {
	id := stringField(body, "node")
	switch r.URL.Path {
	case "/local/register":
		actor, nick := stringField(body, "actor"), stringField(body, "nick")
		if len(id) != 36 || nicknameLength(nick) > 30 ||
			(actor != "" && (!actorID.MatchString(actor) || !strings.HasPrefix(id, actor[:16]+"-"))) {
			failure(w, http.StatusBadRequest, "标识无效")
			return
		}
		app.clientsMu.Lock()
		now := time.Now()
		app.pruneStaleClientsLocked(now, clientIdleTTL)
		if old := app.clients[id]; old != nil {
			old.closeStream()
		}
		app.clients[id] = &client{id: id, actor: actor, nick: nick, queue: make(chan []byte, 32), disconnectedAt: now}
		app.clientsMu.Unlock()
	case "/local/presence":
		peers, _ := body["peers"].(float64)
		app.clientsMu.Lock()
		app.pruneStaleClientsLocked(time.Now(), clientIdleTTL)
		if client := app.clients[id]; client != nil {
			client.peers = int(max(0, min(16, peers)))
			if hints, ok := body["hints"]; ok {
				client.hints = normalizeHints(hints)
			}
		}
		app.clientsMu.Unlock()
	case "/local/unregister":
		app.clientsMu.Lock()
		if client := app.clients[id]; client != nil {
			client.closeStream()
			delete(app.clients, id)
		}
		app.clientsMu.Unlock()
	case "/local/probe", "/local/relay":
		app.contactPeer(w, r, body, id)
		return
	default:
		failure(w, http.StatusNotFound, "找不到本地接口")
		return
	}
	respond(w, http.StatusOK, map[string]bool{"ok": true})
}

func (app *launcher) contactPeer(w http.ResponseWriter, r *http.Request, body map[string]any, id string) {
	peer, err := resolvePeer(r.Context(), stringField(body, "url"))
	if err != nil {
		failure(w, http.StatusBadRequest, err.Error())
		return
	}
	route := "/status"
	var data any
	if r.URL.Path == "/local/relay" {
		signal, _ := body["signal"].(map[string]any)
		if signal == nil || stringField(signal, "from") != id {
			failure(w, http.StatusBadRequest, "信令无效")
			return
		}
		signal["fromUrl"], _ = encodeInvite(app.routeURL(peer), "")
		route, data = "/signal", signal
	}
	result, err := peer.fetch(r.Context(), route, data)
	if err != nil {
		if r.URL.Path == "/local/probe" && body["quiet"] == true {
			respond(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		failure(w, http.StatusBadRequest, err.Error())
		return
	}
	respond(w, http.StatusOK, result)
}

func (app *launcher) signal(w http.ResponseWriter, r *http.Request, body map[string]any) {
	sender, err := resolvePeer(r.Context(), stringField(body, "fromUrl"))
	if err != nil {
		failure(w, http.StatusBadRequest, err.Error())
		return
	}
	remote := remoteIP(r)
	if !sender.IP.Equal(remote) && !(sender.IP.IsLoopback() && remote.IsLoopback()) {
		failure(w, http.StatusForbidden, "信令地址不匹配")
		return
	}
	to, kind := stringField(body, "to"), stringField(body, "type")
	app.clientsMu.Lock()
	app.pruneStaleClientsLocked(time.Now(), clientIdleTTL)
	client := app.clients[to]
	if to == "" {
		for _, candidate := range app.clients {
			if candidate.stream != nil && candidate.peers < 8 &&
				(client == nil || candidate.peers < client.peers || (candidate.peers == client.peers && candidate.id < client.id)) {
				client = candidate
			}
		}
	}
	if client == nil || client.stream == nil || (kind == "offer" && client.peers >= 8) || len(client.queue) == cap(client.queue) {
		_, hints := app.collectStatusLocked()
		app.clientsMu.Unlock()
		respond(w, http.StatusConflict, map[string]any{"ok": false, "error": "此入口暂时没有配对空位", "hints": hints})
		return
	}
	if (kind != "offer" && kind != "answer" && kind != "reject") ||
		len(stringField(body, "connection")) != 36 || len(stringField(body, "from")) != 36 {
		app.clientsMu.Unlock()
		failure(w, http.StatusBadRequest, "信令格式无效")
		return
	}
	body["fromUrl"], _ = encodeInvite(sender.URL.String(), "")
	data, _ := json.Marshal(body)
	client.queue <- data
	app.clientsMu.Unlock()
	respond(w, http.StatusOK, map[string]any{"ok": true, "to": client.id})
}

func (app *launcher) acceptMesh(c *mesh.Conn) {
	app.acceptMeshFor(c, "", "")
}

func (app *launcher) pickMeshProfileID(requestedProfile, requestedActor string) string {
	app.nativeMu.Lock()
	mgr := app.nativeManager
	if mgr == nil {
		if root, err := profile.ResolveDataRoot(app.cfg.dataDir, app.cfg.port); err == nil {
			mgr = profile.NewManager(root)
			app.nativeManager = mgr
			if app.nativeProfiles == nil {
				app.nativeProfiles = make(map[string]*nativeProfile)
			}
		}
	}
	ids := make([]string, 0, len(app.nativeProfiles))
	snapshots := make(map[string]*nativeProfile, len(app.nativeProfiles))
	for id, p := range app.nativeProfiles {
		ids = append(ids, id)
		snapshots[id] = p
	}
	app.nativeMu.Unlock()
	if requestedProfile != "" && nativeProfileID.MatchString(requestedProfile) {
		if requestedProfile == "default" || snapshots[requestedProfile] != nil {
			return requestedProfile
		}
		if mgr != nil {
			if diskProfiles, err := mgr.ListLocalProfiles(); err == nil {
				for _, summary := range diskProfiles {
					if summary.ProfileID == requestedProfile {
						return requestedProfile
					}
				}
			}
		}
	}
	slices.Sort(ids)
	wantActor := ""
	if actorID.MatchString(requestedActor) {
		wantActor = requestedActor
	}
	chosenOnline, defaultOnline, actorMatch := "", false, ""
	for _, id := range ids {
		p := snapshots[id]
		p.mu.Lock()
		closed := p.closed
		online := !p.closed && p.lease != nil && p.lease.Active()
		rt := p.runtime
		p.mu.Unlock()
		if closed {
			continue
		}
		if wantActor != "" && rt != nil {
			if actor, _ := rt.Hello()["actor"].(string); actor == wantActor {
				if online {
					return id
				}
				if actorMatch == "" {
					actorMatch = id
				}
			}
		}
		if !online {
			continue
		}
		if id == "default" {
			defaultOnline = true
		} else if chosenOnline == "" {
			chosenOnline = id
		}
	}
	if actorMatch != "" {
		return actorMatch
	}
	if wantActor != "" && mgr != nil {
		if diskProfiles, err := mgr.ListLocalProfiles(); err == nil {
			for _, summary := range diskProfiles {
				if summary.Actor == wantActor {
					return summary.ProfileID
				}
			}
		}
	}
	if defaultOnline {
		return "default"
	}
	if chosenOnline != "" {
		return chosenOnline
	}
	return "default"
}

func (app *launcher) acceptMeshFor(c *mesh.Conn, requestedProfile, requestedActor string) {
	if app.onMeshConnect != nil {
		app.onMeshConnect(c)
		return
	}
	p, err := app.openNativeProfile(app.pickMeshProfileID(requestedProfile, requestedActor))
	if err != nil {
		c.Close()
		return
	}
	p.mu.Lock()
	err = p.ensureRuntime()
	runtime := p.runtime
	p.mu.Unlock()
	if err != nil {
		c.Close()
		return
	}
	if err = runtime.AttachPeer(p.ctx, c); err != nil {
		c.Close()
	}
}

func (app *launcher) serveProfiles(w http.ResponseWriter, r *http.Request) {
	if !app.authorized(r, r.Header.Get("X-Fishcome-Token")) {
		failure(w, 403, "local profile authorization required")
		return
	}
	app.nativeMu.Lock()
	if app.nativeManager == nil {
		root, err := profile.ResolveDataRoot(app.cfg.dataDir, app.cfg.port)
		if err != nil {
			app.nativeMu.Unlock()
			failure(w, 500, "cannot resolve profile root")
			return
		}
		app.nativeManager = profile.NewManager(root)
		app.nativeProfiles = make(map[string]*nativeProfile)
	}
	mgr := app.nativeManager
	opened := make(map[string]*nativeProfile, len(app.nativeProfiles))
	for id, p := range app.nativeProfiles {
		opened[id] = p
	}
	app.nativeMu.Unlock()
	list, err := mgr.ListLocalProfiles()
	if err != nil {
		failure(w, 500, "cannot list local profiles")
		return
	}
	type profileEntry struct {
		profile.ProfileSummary
		ActiveConnections int `json:"activeConnections"`
	}
	entries := make([]profileEntry, 0, len(list))
	for _, item := range list {
		active := 0
		if p := opened[item.ProfileID]; p != nil {
			p.mu.Lock()
			if !p.closed && p.lease != nil {
				active = p.lease.ActiveConnections
			}
			p.mu.Unlock()
		}
		entries = append(entries, profileEntry{ProfileSummary: item, ActiveConnections: active})
	}
	w.Header().Set("Cache-Control", "no-store")
	respond(w, 200, map[string]any{"ok": true, "profiles": entries})
}

func (app *launcher) serveWorld(w http.ResponseWriter, r *http.Request) {
	if !app.authorized(r, r.Header.Get("X-Fishcome-Token")) {
		failure(w, 403, "local world authorization required")
		return
	}
	id := profileIDOrDefault(r.URL.Query().Get("profile"))
	if !nativeProfileID.MatchString(id) {
		failure(w, 400, "invalid profile ID")
		return
	}
	p, err := app.openNativeProfile(id)
	if err != nil {
		failure(w, 500, "cannot open profile")
		return
	}
	p.mu.Lock()
	err = p.ensureRuntime()
	runtime := p.runtime
	p.mu.Unlock()
	if err != nil {
		failure(w, 500, err.Error())
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	action := strings.TrimPrefix(r.URL.Path, "/local/world/")
	if r.Method == http.MethodGet {
		var value any
		switch action {
		case "state":
			value = runtime.ViewState()
		case "fish":
			value = runtime.FishDetail(r.URL.Query().Get("id"))
			if value == nil {
				failure(w, 404, "fish not found")
				return
			}
		case "pedigree":
			value = runtime.Pedigree(r.URL.Query().Get("id"))
		case "snapshot":
			value = runtime.WorldJSON()
		case "diagnostics":
			value = runtime.DiagnosticsScan()
		case "peers":
			value = runtime.PeersStatus()
		case "archive":
			id := r.URL.Query().Get("id")
			if !fishcrypto.ValidArchiveID(id) {
				failure(w, 400, "invalid archive ID")
				return
			}
			var encoded string
			encoded, err = runtime.GetArchiveEncoded(id)
			if errors.Is(err, os.ErrNotExist) {
				failure(w, 404, "archive not found")
				return
			}
			value = map[string]any{"ok": true, "id": id, "encoded": encoded}
		case "backup":
			var raw []byte
			raw, err = runtime.ExportBackup()
			if err == nil {
				w.Header().Set("Content-Type", "application/json")
				w.Write(raw)
				return
			}
		default:
			failure(w, 404, "unknown world query")
			return
		}
		if err != nil {
			failure(w, 500, err.Error())
			return
		}
		respond(w, 200, value)
		return
	}
	if r.Method != http.MethodPost {
		failure(w, 405, "method not allowed")
		return
	}
	var limit int64 = 512 * 1024
	if action == "backup/import" {
		limit = 64 << 20
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		failure(w, 413, "world request too large")
		return
	}
	result, err := worldCommand(runtime, action, raw)
	if err != nil {
		failure(w, 400, err.Error())
		return
	}
	respond(w, 200, map[string]any{"ok": true, "result": result})
}

func worldCommand(runtime *profile.Runtime, action string, raw []byte) (any, error) {
	switch action {
	case "op":
		var op sim.Operation
		if err := json.Unmarshal(raw, &op); err != nil {
			return nil, err
		}
		if err := runtime.SubmitOp(&op); err != nil {
			return nil, err
		}
		return op, nil
	case "chat":
		var msg struct{ Text, Nick string }
		if err := json.Unmarshal(raw, &msg); err != nil {
			return nil, err
		}
		return nil, runtime.SubmitChat(msg.Text, msg.Nick)
	case "preview":
		var msg struct {
			Kind, SceneID string
			X, Y          int
			Cells         []sim.DrawingCell
			Factor        float64
		}
		if err := json.Unmarshal(raw, &msg); err != nil {
			return nil, err
		}
		result := runtime.PlacementCheck(msg.Kind, msg.X, msg.Y, msg.Cells, msg.SceneID, msg.Factor)
		return map[string]any{"valid": result == "", "error": result}, nil
	case "connect":
		var msg struct{ Invite string }
		if err := json.Unmarshal(raw, &msg); err != nil {
			return nil, err
		}
		return nil, runtime.ConnectPeer(msg.Invite)
	case "nick":
		var msg struct{ Nick string }
		if err := json.Unmarshal(raw, &msg); err != nil {
			return nil, err
		}
		return nil, runtime.SetNick(msg.Nick)
	case "diagnostics/repair":
		return runtime.DiagnosticsRepair()
	case "backup/import":
		return nil, runtime.ImportBackup(raw)
	default:
		return nil, errors.New("unknown world command")
	}
}
