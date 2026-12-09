package main

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"fishcome/internal/profile"
	"fishcome/internal/sim"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"fishcome/internal/crypto"
)

func migrateRequest(t *testing.T, app *launcher, method, path string, body any, token string) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(method, "http://localhost:39241/local/migrate/"+path, bytes.NewReader(raw))
	r.RemoteAddr = "127.0.0.1:1234"
	r.Header.Set("X-Fishcome-Token", token)
	w := httptest.NewRecorder()
	app.ServeHTTP(w, r)
	return w
}

func TestMigrateRecoversCommitWithoutMarker(t *testing.T) {
	cfg := config{port: 39241, dataDir: t.TempDir()}
	app := &launcher{cfg: cfg, token: "secret", ctx: t.Context()}
	defer app.Close()
	pub, secret, _, err := crypto.GenerateKeyJWK()
	if err != nil {
		t.Fatal(err)
	}
	actor, _ := crypto.ActorID(pub)
	body := map[string]any{"migrationId": "recover-me", "saveGeneration": 7,
		"identity":   map[string]any{"actor": actor, "pub": pub, "secret": secret},
		"checkpoint": map[string]any{"world": map[string]any{"fishes": map[string]any{"fish": map[string]any{"name": "fish"}}}}}
	request := func(app *launcher, method, path string) migrationResponse {
		t.Helper()
		w := migrateRequest(t, app, method, path, body, "secret")
		var res migrationResponse
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &res) != nil {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		return res
	}
	first := request(app, "POST", "commit")
	if first.CommitSeq != 1 || first.AlreadyMigrated {
		t.Fatalf("first: %+v", first)
	}
	dir := filepath.Join(cfg.dataDir, "profiles", "default")
	// Losing only the optional marker simulates a process dying immediately
	// after the durable compaction, before publishing migration.json.
	if err := os.Remove(filepath.Join(dir, "migration.json")); err != nil {
		t.Fatal(err)
	}
	files := func() map[string][]byte {
		t.Helper()
		out := make(map[string][]byte)
		for _, pattern := range []string{"snapshot*.bin", "wal-*.log"} {
			paths, err := filepath.Glob(filepath.Join(dir, pattern))
			if err != nil {
				t.Fatal(err)
			}
			for _, path := range paths {
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				out[filepath.Base(path)] = raw
			}
		}
		return out
	}
	before := files()
	check := func(app *launcher) {
		t.Helper()
		status := request(app, "GET", "status")
		if !status.Migrated || status.migrationMarker != first.migrationMarker {
			t.Errorf("status: %+v", status)
		}
		retry := request(app, "POST", "commit")
		if !retry.AlreadyMigrated || retry.migrationMarker != first.migrationMarker {
			t.Errorf("retry: %+v", retry)
		}
		if !reflect.DeepEqual(before, files()) {
			t.Error("WAL or snapshot changed on retry")
		}
	}
	check(app)
	if err := app.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "migration.json")); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	app2 := &launcher{cfg: cfg, token: "secret", ctx: t.Context()}
	defer app2.Close()
	check(app2)
}

func TestMigrateRecoversDurableAppendBeforeCompaction(t *testing.T) {
	cfg := config{port: 39241, dataDir: t.TempDir()}
	app := &launcher{cfg: cfg, token: "secret", ctx: t.Context()}
	defer app.Close()
	p, err := app.openNativeProfile("default")
	if err != nil {
		t.Fatal(err)
	}
	// Force only the snapshot publication to fail, after the WAL has been synced.
	blocker := filepath.Join(p.profile.Dir, "snapshot.bin.tmp")
	if err := os.Mkdir(blocker, 0700); err != nil {
		t.Fatal(err)
	}
	pub, secret, _, err := crypto.GenerateKeyJWK()
	if err != nil {
		t.Fatal(err)
	}
	actor, _ := crypto.ActorID(pub)
	body := map[string]any{"migrationId": "wal-recovery", "saveGeneration": 7,
		"identity":   map[string]any{"actor": actor, "pub": pub, "secret": secret},
		"checkpoint": map[string]any{"world": map[string]any{}}}
	if w := migrateRequest(t, app, "POST", "commit", body, "secret"); w.Code != 500 {
		t.Fatalf("expected failed compaction: %d %s", w.Code, w.Body)
	}
	if err := app.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	app2 := &launcher{cfg: cfg, token: "secret", ctx: t.Context()}
	defer app2.Close()
	w := migrateRequest(t, app2, "POST", "commit", body, "secret")
	var result migrationResponse
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || !result.AlreadyMigrated || result.CommitSeq != 1 {
		t.Fatalf("recovery: %d %s", w.Code, w.Body)
	}
	snapshot, err := os.ReadFile(filepath.Join(p.profile.Dir, "snapshot.bin"))
	if err != nil {
		t.Fatal(err)
	}
	w = migrateRequest(t, app2, "POST", "commit", body, "secret")
	var retry migrationResponse
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &retry) != nil || !retry.AlreadyMigrated || retry.migrationMarker != result.migrationMarker {
		t.Fatalf("retry: %d %s", w.Code, w.Body)
	}
	after, err := os.ReadFile(filepath.Join(p.profile.Dir, "snapshot.bin"))
	if err != nil || !bytes.Equal(snapshot, after) {
		t.Fatalf("snapshot changed: %v", err)
	}
}

func TestMigrateVerifiesOperationProofAndChatSources(t *testing.T) {
	for _, mode := range []string{"valid", "unsigned-rejected", "genesis-allowed", "proof-signature", "proof-body", "operation-body", "chat-source", "chat", "top-level-valid", "top-level-tampered"} {
		t.Run(mode, func(t *testing.T) {
			app := &launcher{cfg: config{port: 39241, dataDir: t.TempDir()}, token: "secret", ctx: t.Context()}
			defer app.Close()
			pub, secret, priv, err := crypto.GenerateKeyJWK()
			if err != nil {
				t.Fatal(err)
			}
			actor, _ := crypto.ActorID(pub)
			signed := func(kind, id string, body map[string]any) map[string]any {
				t.Helper()
				env := map[string]any{"kind": kind, "id": id, "actor": actor, "from": actor[:16] + "-node", "key": pub, "body": body}
				raw, err := json.Marshal(env)
				if err != nil {
					t.Fatal(err)
				}
				sig, err := crypto.SignRaw(priv, raw)
				if err != nil {
					t.Fatal(err)
				}
				env["signature"] = base64.StdEncoding.EncodeToString(sig)
				return env
			}
			opID := "00000000-0000-4000-8000-000000000001"
			chatID := "00000000-0000-4000-8000-000000000002"
			sourceID := "00000000-0000-4000-8000-000000000003"
			root := "00000000-0000-4000-8000-000000000004"
			body := map[string]any{"id": opID, "kind": "fish", "actor": actor, "cost": 2, "t": 1234, "nick": "Fish", "roots": []string{root}}
			proof := signed("op", "00000000-0000-4000-8000-000000000005", body)
			op := make(map[string]any)
			for k, v := range body {
				op[k] = v
			}
			op["proof"] = proof
			chat := signed("chat", chatID, map[string]any{"text": "Hello", "nick": "Fish", "t": 1234, "roots": []string{root}})
			source := signed("chat", sourceID, map[string]any{"text": "Old hello", "nick": "Fish", "t": 1234, "roots": []string{root}})
			switch mode {
			case "unsigned-rejected":
				delete(op, "proof")
			case "genesis-allowed":
				delete(op, "proof")
				op["genesis"] = root
				op["actor"] = "ocean:" + root + ":0"
			case "proof-signature":
				proof["signature"] = "invalid"
			case "proof-body":
				body["cost"] = 999
			case "operation-body":
				op["cost"] = 999
			case "chat-source":
				source["body"].(map[string]any)["text"] = "tampered"
			case "chat":
				chat["body"].(map[string]any)["text"] = "tampered"
			case "top-level-valid", "top-level-tampered":
				op = signed("fish", opID, body)
				if mode == "top-level-tampered" {
					op["body"].(map[string]any)["cost"] = 999
				}
			}
			req := map[string]any{"migrationId": "proof-test", "identity": map[string]any{"actor": actor, "pub": pub, "secret": secret},
				"checkpoint": map[string]any{"world": map[string]any{"ops": map[string]any{opID: op}, "chats": map[string]any{chatID: chat}, "chatSources": map[string]any{sourceID: source}}}}
			w := migrateRequest(t, app, "POST", "commit", req, "secret")
			want := 400
			if mode == "valid" || mode == "top-level-valid" || mode == "genesis-allowed" {
				want = 200
			}
			if w.Code != want {
				t.Fatalf("got %d, want %d: %s", w.Code, want, w.Body)
			}
		})
	}
}

func TestMigrateStatusAndAuth(t *testing.T) {
	app := &launcher{cfg: config{port: 39241, dataDir: t.TempDir()}, token: "secret", ctx: t.Context()}
	defer app.Close()
	if w := migrateRequest(t, app, http.MethodGet, "status", nil, "bad"); w.Code != 403 {
		t.Fatalf("unauthorized: %d", w.Code)
	}
	w := migrateRequest(t, app, http.MethodGet, "status", nil, "secret")
	var data map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &data)
	if w.Code != 200 || data["migrated"] != false || data["profileId"] != "default" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestMigrateRejectInvalidChunk(t *testing.T) {
	app := &launcher{cfg: config{port: 39241, dataDir: t.TempDir()}, token: "secret", ctx: t.Context()}
	defer app.Close()
	w := migrateRequest(t, app, http.MethodPost, "chunk", map[string]any{"id": "invalid", "rawSize": 2, "encoded": "aGVsbG8="}, "secret")
	if w.Code != 400 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestMigrateCommitValidatesAndIsIdempotent(t *testing.T) {
	app := &launcher{cfg: config{port: 39241, dataDir: t.TempDir()}, token: "secret", ctx: t.Context()}
	defer app.Close()
	pub, secret, _, err := crypto.GenerateKeyJWK()
	if err != nil {
		t.Fatal(err)
	}
	actor, _ := crypto.ActorID(pub)
	raw := []byte("archive contents")
	var zipped bytes.Buffer
	z := gzip.NewWriter(&zipped)
	z.Write(raw)
	z.Close()
	id := crypto.ArchiveHash(raw)
	chunk := map[string]any{"id": id, "rawSize": len(raw), "encoded": base64.StdEncoding.EncodeToString(zipped.Bytes())}
	manifest := map[string]any{"chunks": map[string]any{id: map[string]any{"id": id, "rawSize": len(raw)}}}
	body := map[string]any{"migrationId": "migration-1", "saveGeneration": 7, "identity": map[string]any{"actor": actor, "pub": pub, "secret": secret}, "histories": map[string]any{"card": map[string]any{"archives": manifest}}, "known": []string{"invite"}, "checkpoint": map[string]any{"world": map[string]any{"fishes": map[string]any{"fish": map[string]any{"name": "fish"}}, "archives": manifest}}, "legacyBranches": []any{map[string]any{"id": "old", "at": 1, "bundle": map[string]any{"checkpoint": map[string]any{"world": map[string]any{"archives": manifest}}}}}}
	commit := func() *httptest.ResponseRecorder {
		return migrateRequest(t, app, http.MethodPost, "commit", body, "secret")
	}
	if w := commit(); w.Code != 400 {
		t.Fatalf("missing archive: %d %s", w.Code, w.Body)
	}
	if w := migrateRequest(t, app, http.MethodPost, "chunk", chunk, "secret"); w.Code != 200 {
		t.Fatalf("chunk: %d %s", w.Code, w.Body)
	}
	if w := commit(); w.Code != 200 {
		t.Fatalf("commit: %d %s", w.Code, w.Body)
	}
	dir := filepath.Join(app.cfg.dataDir, "profiles", "default")
	marker, err := os.ReadFile(filepath.Join(dir, "migration.json"))
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := os.ReadFile(filepath.Join(dir, "snapshot.bin"))
	if err != nil {
		t.Fatal(err)
	}
	body["migrationId"] = "migration-2"
	body["checkpoint"] = nil
	w := commit()
	var result map[string]any
	json.Unmarshal(w.Body.Bytes(), &result)
	if w.Code != 200 || result["alreadyMigrated"] != true {
		t.Fatalf("retry: %d %s", w.Code, w.Body)
	}
	for path, want := range map[string][]byte{"migration.json": marker, "snapshot.bin": snapshot, filepath.Join("archives", id+".gz"): zipped.Bytes()} {
		got, err := os.ReadFile(filepath.Join(dir, path))
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("%s changed: %v", path, err)
		}
	}
}

func TestMigrateTokenAndBodyLimit(t *testing.T) {
	app := &launcher{cfg: config{port: 39241, dataDir: t.TempDir()}, token: "secret", ctx: t.Context()}
	defer app.Close()
	r := httptest.NewRequest("GET", "http://localhost:39241/local/migrate/status?token=secret&profile=other", nil)
	r.RemoteAddr = "127.0.0.1:1234"
	w := httptest.NewRecorder()
	app.ServeHTTP(w, r)
	var status migrationResponse
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &status) != nil || status.ProfileID != "other" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	w = migrateRequest(t, app, "POST", "chunk", map[string]any{"token": "secret", "encoded": "aGVsbG8="}, "")
	if w.Code != 400 {
		t.Fatalf("body token not accepted: %d %s", w.Code, w.Body)
	}
	w = migrateRequest(t, app, "POST", "chunk", map[string]any{"encoded": string(bytes.Repeat([]byte("x"), 4<<20))}, "secret")
	if w.Code != 413 {
		t.Fatalf("body limit: %d %s", w.Code, w.Body)
	}
}

func TestMigrateSerializesLiveCommandsAcrossCommit(t *testing.T) {
	cfg := config{port: 39241, dataDir: t.TempDir()}
	app := &launcher{cfg: cfg, token: "secret", ctx: t.Context(), urls: []string{"http://127.0.0.1:39241"}}
	crashed := false
	defer func() {
		if !crashed {
			app.Close()
		}
	}()
	p, err := app.openNativeProfile("live")
	if err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	err = p.ensureRuntime()
	p.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	// Use a complete new browser-format checkpoint from a separate profile.
	m := profile.NewManager(t.TempDir())
	source, err := m.OpenProfile("source")
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	now := time.Now()
	rt, err := profile.NewRuntime(source, now)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	if err = rt.SubmitChat("migrated", "tester"); err != nil {
		t.Fatal(err)
	}
	backup, err := rt.ExportBackup()
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]json.RawMessage
	if err = json.Unmarshal(backup, &body); err != nil {
		t.Fatal(err)
	}
	body["migrationId"] = json.RawMessage(`"live-migration"`)
	body["profileId"] = json.RawMessage(`"live"`)
	body["saveGeneration"] = json.RawMessage("1")
	// Failure after durable migration append must not permit any stale
	// command to write across the replacement boundary.
	blocker := filepath.Join(p.profile.Dir, "snapshot.bin.tmp")
	if err = os.Mkdir(blocker, 0700); err != nil {
		t.Fatal(err)
	}
	oldActor := p.runtime.Hello()["actor"].(string)
	x := 0
	for p.runtime.PlacementCheck("food", x, 0, nil, "", 0) != "" {
		x++
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	started := make(chan error, 1)
	go func() {
		defer close(done)
		started <- p.runtime.SubmitOp(&sim.Operation{Kind: "food", X: x, Y: 0, Ch: "a", Color: "#ffffff", Cost: 1})
		for {
			select {
			case <-stop:
				return
			default:
				_ = p.runtime.SubmitOp(&sim.Operation{Kind: "food", X: x, Y: 0, Ch: "a", Color: "#ffffff", Cost: 1})
			}
		}
	}()
	if err = <-started; err != nil {
		close(stop)
		<-done
		t.Fatal(err)
	}
	w := migrateRequest(t, app, "POST", "commit", body, "secret")
	close(stop)
	<-done
	if w.Code != 500 {
		t.Fatalf("expected blocked compaction: %d %s", w.Code, w.Body)
	}
	if err = p.runtime.SubmitOp(&sim.Operation{Kind: "food", X: 20, Y: 0, Ch: "a", Color: "#ffffff", Cost: 1}); err == nil {
		t.Fatal("old runtime still writes after committed migration")
	}
	if err = os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	// Retry finishes the existing migration and reloads the live runtime.
	if w = migrateRequest(t, app, "POST", "commit", body, "secret"); w.Code != 200 {
		t.Fatalf("migration retry: %d %s", w.Code, w.Body)
	}
	if got := p.runtime.Hello()["actor"]; got != rt.Identity.Actor {
		t.Fatalf("runtime retained old identity: %v", got)
	}
	if err = p.runtime.SubmitChat("post migration", "tester"); err != nil {
		t.Fatal(err)
	}
	// Stop the daemon's lease worker and mesh without checkpointing the
	// runtime, so recovery must actually replay the durable WAL.
	p.cancel()
	<-p.done
	if p.runtime.Node != nil {
		p.runtime.Node.Close()
	}
	if err = p.profile.Close(); err != nil {
		t.Fatal(err)
	}
	crashed = true
	app2 := &launcher{cfg: cfg, token: "secret", ctx: t.Context(), urls: []string{"http://127.0.0.1:39241"}}
	defer app2.Close()
	reopened, err := app2.openNativeProfile("live")
	if err != nil {
		t.Fatal(err)
	}
	reopened.mu.Lock()
	err = reopened.ensureRuntime()
	reopened.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if reopened.runtime.Hello()["actor"] != rt.Identity.Actor {
		t.Fatal("recovered wrong actor")
	}
	raw := reopened.runtime.WorldJSON()
	if !bytes.Contains(raw, []byte("post migration")) || bytes.Contains(raw, []byte(oldActor)) {
		t.Fatal("recovery mixed old and new worlds")
	}
}

func TestMigrateRetryCompletesReloadAfterReloadWriteFailure(t *testing.T) {
	cfg := config{port: 39241, dataDir: t.TempDir()}
	app := &launcher{cfg: cfg, token: "secret", ctx: t.Context(), urls: []string{"http://127.0.0.1:39241"}}
	defer app.Close()
	p, err := app.openNativeProfile("reload-retry")
	if err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	err = p.ensureRuntime()
	p.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	src := profile.NewManager(t.TempDir())
	sp, err := src.OpenProfile("source")
	if err != nil {
		t.Fatal(err)
	}
	defer sp.Close()
	rt, err := profile.NewRuntime(sp, time.UnixMilli(1796000000000))
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	if err = rt.SubmitChat("migrated-target", "tester"); err != nil {
		t.Fatal(err)
	}
	backup, err := rt.ExportBackup()
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]json.RawMessage
	if err = json.Unmarshal(backup, &body); err != nil {
		t.Fatal(err)
	}
	body["profileId"] = json.RawMessage(`"reload-retry"`)
	body["migrationId"] = json.RawMessage(`"mig-reload-retry-1"`)
	body["saveGeneration"] = json.RawMessage("1")
	rawReq, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	var req migrationRequest
	if err = json.Unmarshal(rawReq, &req); err != nil {
		t.Fatal(err)
	}
	var id profile.Identity
	if err = json.Unmarshal(req.Identity, &id); err != nil {
		t.Fatal(err)
	}
	refs, fishCount, err := validateMigration(p.profile, req, id)
	if err != nil {
		t.Fatal(err)
	}
	blocker := filepath.Join(p.profile.Dir, "snapshot.bin.tmp")
	p.mu.Lock()
	err = p.runtime.ReplaceState(func() (bool, error) {
		marker, e := commitMigration(p, req, id.Actor, fishCount, refs)
		if e == nil {
			// Commit and compaction succeeded, so marker is durable; block reload's checkpoint.
			e = os.Mkdir(blocker, 0700)
		}
		return marker.CommitSeq != 0, e
	})
	p.mu.Unlock()
	if err == nil {
		t.Fatal("expected reload failure after durable migration commit")
	}
	if !p.runtime.ReplacementPending() {
		t.Fatal("expected replacementPending after reload failure")
	}
	// Retrying while reload is still blocked must fail rather than reporting migrated.
	if w := migrateRequest(t, app, "POST", "commit", body, "secret"); w.Code != 500 {
		t.Fatalf("expected 500 while reload still blocked, got %d %s", w.Code, w.Body)
	}
	if err = os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	// Once unblocked, retry completes reload and restores writability.
	if w := migrateRequest(t, app, "POST", "commit", body, "secret"); w.Code != 200 {
		t.Fatalf("expected 200 after unblocking reload, got %d %s", w.Code, w.Body)
	}
	if p.runtime.ReplacementPending() {
		t.Fatal("replacementPending remained true after retry")
	}
	if got := p.runtime.Hello()["actor"]; got != rt.Identity.Actor {
		t.Fatalf("runtime retained old actor %v, want %v", got, rt.Identity.Actor)
	}
	if err = p.runtime.SubmitChat("after-reload-retry", "tester"); err != nil {
		t.Fatalf("runtime still unwritable after retry: %v", err)
	}
}
