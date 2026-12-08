package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"time"

	fishcrypto "fishcome/internal/crypto"
	"fishcome/internal/profile"
	"fishcome/internal/store"
)

const (
	chunkBodyLimit     = 4 << 20
	commitBodyLimit    = 64 << 20
	migrationFrameKind = 1
)

type migrationRequest struct {
	Token          string          `json:"token"`
	ProfileID      string          `json:"profileId"`
	ID             string          `json:"id"`
	RawSize        int             `json:"rawSize"`
	Encoded        string          `json:"encoded"`
	MigrationID    string          `json:"migrationId"`
	SaveGeneration uint64          `json:"saveGeneration"`
	Identity       json.RawMessage `json:"identity"`
	Histories      json.RawMessage `json:"histories"`
	Known          json.RawMessage `json:"known"`
	Checkpoint     json.RawMessage `json:"checkpoint"`
	LegacyBranches []legacyBranch  `json:"legacyBranches"`
}

type legacyBranch struct {
	ID     string          `json:"id"`
	At     int64           `json:"at"`
	Bundle json.RawMessage `json:"bundle"`
}

type migrationMetadata struct {
	MigrationID    string `json:"migrationId"`
	Actor          string `json:"actor"`
	SaveGeneration uint64 `json:"saveGeneration"`
	FishCount      int    `json:"fishCount"`
	MigratedAt     int64  `json:"migratedAt"`
	LegacyBranches int    `json:"legacyBranches"`
}

type migrationMarker struct {
	migrationMetadata
	CommitSeq uint64 `json:"commitSeq"`
}

type migrationResponse struct {
	OK              bool   `json:"ok"`
	Migrated        bool   `json:"migrated"`
	AlreadyMigrated bool   `json:"alreadyMigrated"`
	ProfileID       string `json:"profileId"`
	migrationMarker
}

type migrationEnvelope struct {
	Migration      *migrationMetadata `json:"migration"`
	Identity       json.RawMessage    `json:"identity,omitempty"`
	Histories      json.RawMessage    `json:"histories,omitempty"`
	Known          json.RawMessage    `json:"known,omitempty"`
	Checkpoint     json.RawMessage    `json:"checkpoint"`
	LegacyBranches []legacyBranch     `json:"legacyBranches,omitempty"`
	Refs           map[string]int     `json:"refs,omitempty"`
}

func migrationFromSnapshot(snap store.Snapshot) (migrationMarker, error) {
	var marker migrationMarker
	if snap.CommitSeq == 0 {
		return marker, nil
	}
	var envelope migrationEnvelope
	if err := json.Unmarshal(snap.Payload, &envelope); err != nil {
		return marker, err
	}
	if envelope.Migration != nil {
		if envelope.Migration.MigrationID == "" || envelope.Migration.Actor == "" {
			return marker, errors.New("invalid snapshot migration metadata")
		}
		marker = migrationMarker{migrationMetadata: *envelope.Migration, CommitSeq: snap.CommitSeq}
	}
	return marker, nil
}

func materializeMigrationSidecars(p *profile.Profile, payload []byte) error {
	var env migrationEnvelope
	if err := json.Unmarshal(payload, &env); err != nil {
		return err
	}
	if len(env.Identity) > 0 {
		req := migrationRequest{
			Identity:       env.Identity,
			Histories:      env.Histories,
			Known:          env.Known,
			Checkpoint:     env.Checkpoint,
			LegacyBranches: env.LegacyBranches,
		}
		if err := importMigration(p, req, env.Refs); err != nil {
			return err
		}
	}
	if len(env.LegacyBranches) > 0 {
		// Disable HTML escaping so any signed JSON inside a preserved bundle
		// remains byte-compatible with the browser's JSON.stringify.
		var raw bytes.Buffer
		enc := json.NewEncoder(&raw)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(env.LegacyBranches); err != nil {
			return err
		}
		if err := writeNativeAtomic(filepath.Join(p.Dir, "legacy-branches.json"), raw.Bytes()); err != nil {
			return err
		}
	}
	return nil
}

func readMigrationMarker(p *nativeProfile) (migrationMarker, error) {
	// RecoveredSnapshot and RecoveredFrames are the state at Store.Open.
	// Cache a commit made by this instance under the owning profile mutex.
	if p.migration.MigrationID != "" {
		return p.migration, nil
	}
	if p.pendingMigration.CommitSeq != 0 {
		return withMigrationRuntime(p, func() (migrationMarker, error) { return finishMigration(p) })
	}
	recoveredSnap := p.profile.Store.RecoveredSnapshot()
	marker, err := migrationFromSnapshot(recoveredSnap)
	if err != nil {
		return marker, err
	}
	if marker.MigrationID != "" {
		if _, statErr := os.Stat(filepath.Join(p.profile.Dir, "identity.json")); errors.Is(statErr, os.ErrNotExist) {
			if err := materializeMigrationSidecars(p.profile, recoveredSnap.Payload); err != nil {
				return marker, err
			}
		}
		p.migration = marker
		return marker, nil
	}
	// A crash after the durable append but before compaction also must not
	// allocate another sequence. Replay the migration frame as its snapshot.
	for _, frame := range p.profile.Store.RecoveredFrames() {
		if frame.Kind != migrationFrameKind {
			continue
		}
		snap := store.Snapshot{CommitSeq: frame.Seq, Payload: frame.Payload}
		marker, err = migrationFromSnapshot(snap)
		if err != nil {
			return marker, err
		}
		if marker.MigrationID != "" {
			p.pendingMigration = snap
			return finishMigration(p)
		}
	}
	// Older M2 snapshots had only a checkpoint, with a separate marker.
	raw, err := os.ReadFile(filepath.Join(p.profile.Dir, "migration.json"))
	if errors.Is(err, os.ErrNotExist) {
		return marker, nil
	}
	if err != nil {
		return marker, err
	}
	err = json.Unmarshal(raw, &marker)
	if err == nil && (marker.MigrationID == "" || marker.CommitSeq == 0) {
		err = errors.New("invalid migration marker")
	}
	if err == nil {
		p.migration = marker
	}
	return marker, err
}

func writeNativeAtomic(path string, raw []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".native-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(raw); err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func (app *launcher) serveMigrate(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req migrationRequest
	token := r.Header.Get("X-Fishcome-Token")
	if !app.local(r) {
		failure(w, 403, "local migration authorization required")
		return
	}
	if token != "" && !app.authorized(r, token) {
		failure(w, 403, "local migration authorization required")
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/local/migrate/status":
		req.ProfileID = r.URL.Query().Get("profile")
		if token == "" {
			token = r.URL.Query().Get("token")
		}
	case r.Method == http.MethodPost && (r.URL.Path == "/local/migrate/chunk" || r.URL.Path == "/local/migrate/commit"):
		limit := int64(chunkBodyLimit)
		if r.URL.Path == "/local/migrate/commit" {
			limit = commitBodyLimit
		}
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
		if err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				failure(w, 413, "migration request too large")
			} else {
				failure(w, 400, "invalid migration request")
			}
			return
		}
		if json.Unmarshal(raw, &req) != nil {
			failure(w, 400, "invalid migration request")
			return
		}
		if token == "" {
			token = req.Token
		}
	default:
		failure(w, 404, "unknown migration endpoint")
		return
	}
	if token == "" || !app.authorized(r, token) {
		failure(w, 403, "local migration authorization required")
		return
	}
	id := profileIDOrDefault(req.ProfileID)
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
	defer p.mu.Unlock()
	if p.closed {
		failure(w, 503, "profile closed")
		return
	}
	marker, err := readMigrationMarker(p)
	if err != nil {
		failure(w, 500, "cannot read migration marker")
		return
	}
	if marker.MigrationID != "" && p.runtime != nil && p.runtime.ReplacementPending() {
		if err := p.runtime.CompleteReplacement(); err != nil {
			failure(w, 500, "cannot reload migrated runtime: "+err.Error())
			return
		}
	}
	result := migrationResponse{OK: true, Migrated: marker.MigrationID != "", ProfileID: id, migrationMarker: marker}
	switch r.URL.Path {
	case "/local/migrate/status":
		respond(w, 200, result)
	case "/local/migrate/chunk":
		raw, err := base64.StdEncoding.Strict().DecodeString(req.Encoded)
		if err == nil {
			_, err = fishcrypto.VerifyArchiveGzip(raw, req.ID, req.RawSize)
		}
		if err != nil {
			failure(w, 400, "invalid archive chunk")
			return
		}
		existing, err := p.profile.Store.GetArchiveRaw(req.ID)
		if err == nil {
			if _, err = fishcrypto.VerifyArchiveGzip(existing, req.ID, req.RawSize); err != nil {
				failure(w, 500, "stored archive is invalid")
				return
			}
		} else if errors.Is(err, os.ErrNotExist) {
			if err = p.profile.Store.PutArchiveRaw(req.ID, raw, req.RawSize); err != nil {
				failure(w, 500, "cannot store archive")
				return
			}
		} else {
			failure(w, 500, "cannot read archive")
			return
		}
		respond(w, 200, map[string]any{"ok": true, "id": req.ID})
	case "/local/migrate/commit":
		var identity profile.Identity
		_ = json.Unmarshal(req.Identity, &identity)
		if marker.MigrationID != "" && (req.MigrationID == marker.MigrationID || (identity.Actor == marker.Actor && marker.SaveGeneration >= req.SaveGeneration)) {
			result.AlreadyMigrated = true
			respond(w, 200, result)
			return
		}
		if marker.MigrationID != "" {
			failure(w, 409, "profile already migrated to a different save")
			return
		}
		refs, fishCount, err := validateMigration(p.profile, req, identity)
		if err != nil {
			failure(w, 400, err.Error())
			return
		}
		marker, err = withMigrationRuntime(p, func() (migrationMarker, error) { return commitMigration(p, req, identity.Actor, fishCount, refs) })
		if err != nil {
			failure(w, 500, "cannot commit migration: "+err.Error())
			return
		}
		respond(w, 200, migrationResponse{OK: true, Migrated: true, ProfileID: id, migrationMarker: marker})
	}
}

type migrationManifest struct {
	ID      string `json:"id"`
	RawSize int    `json:"rawSize"`
}
type migrationOwner struct {
	Archives struct {
		Chunks map[string]migrationManifest `json:"chunks"`
	} `json:"archives"`
}
type migrationWorld struct {
	migrationOwner
	Ops         map[string]json.RawMessage `json:"ops"`
	Chats       map[string]json.RawMessage `json:"chats"`
	ChatSources map[string]json.RawMessage `json:"chatSources"`
	Fishes      map[string]json.RawMessage `json:"fishes"`
}
type migrationCheckpoint struct {
	World *migrationWorld `json:"world"`
}
type migrationBundle struct {
	Checkpoint migrationCheckpoint       `json:"checkpoint"`
	Histories  map[string]migrationOwner `json:"histories"`
}

// Match replica.js: JSON.stringify(op without proof) must equal
// JSON.stringify(proof.body). Preserve member order and numeric spelling;
// decoding to map[string]any and re-encoding would lose both.
func operationBody(raw []byte) ([]byte, error) {
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		return nil, err
	}
	raw = compact.Bytes()
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, errors.New("invalid operation")
	}
	body := []byte{'{'}
	seen := make(map[string]bool)
	for dec.More() {
		start := int(dec.InputOffset())
		if raw[start] == ',' {
			start++
		}
		name, err := dec.Token()
		if err != nil {
			return nil, err
		}
		field := name.(string)
		if seen[field] {
			return nil, errors.New("duplicate operation field")
		}
		seen[field] = true
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, err
		}
		if field != "proof" {
			if len(body) > 1 {
				body = append(body, ',')
			}
			body = append(body, raw[start:dec.InputOffset()]...)
		}
	}
	return append(body, '}'), nil
}

func verifyMigrationOperation(id string, raw json.RawMessage) error {
	var op struct {
		ID        string          `json:"id"`
		Actor     string          `json:"actor"`
		Genesis   string          `json:"genesis"`
		Proof     json.RawMessage `json:"proof"`
		Signature json.RawMessage `json:"signature"`
	}
	if err := json.Unmarshal(raw, &op); err != nil {
		return errors.New("invalid operation")
	}
	if op.Genesis == "" && len(op.Proof) == 0 && len(op.Signature) == 0 {
		return errors.New("missing operation proof")
	}
	if len(op.Signature) > 0 {
		if _, ok := fishcrypto.VerifyEnvelopeJSON(raw); !ok {
			return errors.New("invalid signed envelope")
		}
	}
	if len(op.Proof) > 0 {
		header, ok := fishcrypto.VerifyEnvelopeJSON(op.Proof)
		if !ok || header.Kind != "op" || header.Actor != op.Actor || id != op.ID {
			return errors.New("invalid operation proof")
		}
		var proof struct {
			Body json.RawMessage `json:"body"`
		}
		var compact bytes.Buffer
		body, err := operationBody(raw)
		if err != nil || json.Unmarshal(op.Proof, &proof) != nil ||
			json.Compact(&compact, proof.Body) != nil || !bytes.Equal(body, compact.Bytes()) {
			return errors.New("operation proof body mismatch")
		}
	}
	return nil
}

func validateMigration(p *profile.Profile, req migrationRequest, identity profile.Identity) (map[string]int, int, error) {
	if req.MigrationID == "" || len(req.MigrationID) > 256 {
		return nil, 0, errors.New("invalid migration ID")
	}
	actor, err := fishcrypto.ActorID(identity.Pub)
	if err != nil || actor != identity.Actor {
		return nil, 0, errors.New("invalid identity actor")
	}
	priv, err := fishcrypto.ParsePrivateKeyJWK(identity.Secret)
	if err != nil {
		return nil, 0, err
	}
	pub, err := fishcrypto.ParsePublicKeyJWK(identity.Pub)
	if err != nil {
		return nil, 0, err
	}
	challenge := []byte("fishcome migration identity")
	sig, err := fishcrypto.SignRaw(priv, challenge)
	if err != nil || !fishcrypto.VerifyRaw(pub, challenge, sig) {
		return nil, 0, errors.New("invalid identity keypair")
	}
	refs := make(map[string]int)
	checkOwner := func(owner migrationOwner) error {
		for id, m := range owner.Archives.Chunks {
			if id != m.ID || !fishcrypto.ValidArchiveID(id) || m.RawSize <= 0 {
				return errors.New("invalid archive manifest")
			}
			if size, ok := refs[id]; ok {
				if size != m.RawSize {
					return errors.New("conflicting archive manifest")
				}
				continue
			}
			raw, err := p.Store.GetArchiveRaw(id)
			if err != nil {
				return fmt.Errorf("missing archive %s", id)
			}
			if _, err = fishcrypto.VerifyArchiveGzip(raw, id, m.RawSize); err != nil {
				return err
			}
			refs[id] = m.RawSize
		}
		return nil
	}
	checkWorld := func(world *migrationWorld) error {
		if world == nil {
			return errors.New("missing checkpoint world")
		}
		for id, raw := range world.Ops {
			if err := verifyMigrationOperation(id, raw); err != nil {
				return err
			}
		}
		for _, entries := range []map[string]json.RawMessage{world.Chats, world.ChatSources} {
			for id, raw := range entries {
				header, ok := fishcrypto.VerifyEnvelopeJSON(raw)
				if !ok || header.Kind != "chat" || header.ID != id {
					return errors.New("invalid signed chat envelope")
				}
			}
		}
		return checkOwner(world.migrationOwner)
	}
	var checkpoint migrationCheckpoint
	if err = json.Unmarshal(req.Checkpoint, &checkpoint); err != nil {
		return nil, 0, err
	}
	if err = checkWorld(checkpoint.World); err != nil {
		return nil, 0, err
	}
	var histories map[string]migrationOwner
	if len(req.Histories) == 0 {
		req.Histories = json.RawMessage("{}")
	}
	if err = json.Unmarshal(req.Histories, &histories); err != nil {
		return nil, 0, err
	}
	for _, owner := range histories {
		if err = checkOwner(owner); err != nil {
			return nil, 0, err
		}
	}
	var known []string
	if len(req.Known) > 0 && json.Unmarshal(req.Known, &known) != nil {
		return nil, 0, errors.New("invalid known invitations")
	}
	seen := make(map[string]bool)
	for _, branch := range req.LegacyBranches {
		if branch.ID == "" || branch.At < 0 || seen[branch.ID] || len(branch.Bundle) == 0 || !json.Valid(branch.Bundle) || bytes.Equal(bytes.TrimSpace(branch.Bundle), []byte("null")) {
			return nil, 0, errors.New("invalid legacy branch")
		}
		seen[branch.ID] = true
		var bundle migrationBundle
		if err = json.Unmarshal(branch.Bundle, &bundle); err != nil {
			return nil, 0, err
		}
		if bundle.Checkpoint.World != nil {
			if err = checkWorld(bundle.Checkpoint.World); err != nil {
				return nil, 0, err
			}
		}
		for _, owner := range bundle.Histories {
			if err = checkOwner(owner); err != nil {
				return nil, 0, err
			}
		}
	}
	return refs, len(checkpoint.World.Fishes), nil
}

// ImportBackup expects referenced archives in the backup stream. Feed it the
// already verified immutable gzip bytes one chunk at a time; it preserves the
// input JSON member bytes and never replaces an existing archive.
func importMigration(p *profile.Profile, req migrationRequest, refs map[string]int) error {
	reader, writer := io.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		err := writeMigrationBackup(writer, p, req, refs)
		writer.CloseWithError(err)
	}()
	err := p.ImportBackup(reader)
	reader.CloseWithError(err)
	<-done
	return err
}

func writeMigrationBackup(w io.Writer, p *profile.Profile, req migrationRequest, refs map[string]int) error {
	histories, known := req.Histories, req.Known
	if len(histories) == 0 {
		histories = json.RawMessage("{}")
	}
	if len(known) == 0 {
		known = json.RawMessage("[]")
	}
	for _, part := range [][]byte{[]byte(`{"format":"tide-backup-1","identity":`), req.Identity, []byte(`,"histories":`), histories, []byte(`,"known":`), known, []byte(`,"checkpoint":`), req.Checkpoint, []byte(`,"archiveChunks":{`)} {
		if _, err := w.Write(part); err != nil {
			return err
		}
	}
	first := true
	for id := range refs {
		raw, err := p.Store.GetArchiveRaw(id)
		if err != nil {
			return err
		}
		if !first {
			if _, err = io.WriteString(w, ","); err != nil {
				return err
			}
		}
		first = false
		if _, err = fmt.Fprintf(w, `"%s":"`, id); err != nil {
			return err
		}
		enc := base64.NewEncoder(base64.StdEncoding, w)
		if _, err = enc.Write(raw); err != nil {
			return err
		}
		if err = enc.Close(); err != nil {
			return err
		}
		if _, err = io.WriteString(w, `"`); err != nil {
			return err
		}
	}
	_, err := io.WriteString(w, "}}")
	return err
}

func commitMigration(native *nativeProfile, req migrationRequest, actor string, fishCount int, refs map[string]int) (migrationMarker, error) {
	var marker migrationMarker
	p := native.profile
	metadata := migrationMetadata{MigrationID: req.MigrationID, Actor: actor, SaveGeneration: req.SaveGeneration, FishCount: fishCount, MigratedAt: time.Now().UnixMilli(), LegacyBranches: len(req.LegacyBranches)}
	var payload bytes.Buffer
	enc := json.NewEncoder(&payload)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(migrationEnvelope{
		Migration:      &metadata,
		Identity:       req.Identity,
		Histories:      req.Histories,
		Known:          req.Known,
		Checkpoint:     req.Checkpoint,
		LegacyBranches: req.LegacyBranches,
		Refs:           refs,
	}); err != nil {
		return marker, err
	}
	// Single durable commit boundary: no profile state files are modified until
	// the migration envelope has been durably appended to the WAL.
	seq, err := p.Store.Append(migrationFrameKind, payload.Bytes(), true)
	if err != nil {
		return marker, err
	}
	native.pendingMigration = store.Snapshot{CommitSeq: seq, Payload: payload.Bytes()}
	return finishMigration(native)
}

func finishMigration(p *nativeProfile) (migrationMarker, error) {
	snap := p.pendingMigration
	marker, err := migrationFromSnapshot(snap)
	if err != nil {
		return marker, err
	}
	if err := materializeMigrationSidecars(p.profile, snap.Payload); err != nil {
		return marker, err
	}
	if err := p.profile.Store.Compact(snap.CommitSeq, snap.Payload); err != nil {
		return marker, err
	}
	p.migration = marker
	p.pendingMigration = store.Snapshot{}
	// The snapshot is the durable commit marker. The sidecar is only a
	// convenience for inspecting the migration; failure cannot undo a commit.
	raw, err := json.Marshal(marker)
	if err == nil {
		err = writeNativeAtomic(filepath.Join(p.profile.Dir, "migration.json"), raw)
	}
	if err != nil {
		log.Print(err)
	}
	return marker, nil
}

// nativeProfile.mu is held by the caller. Runtime.mu is acquired before the
// first durable append and held until the runtime has its new baseline.
func withMigrationRuntime(p *nativeProfile, commit func() (migrationMarker, error)) (marker migrationMarker, err error) {
	if p.runtime == nil {
		return commit()
	}
	err = p.runtime.ReplaceState(func() (bool, error) {
		var e error
		marker, e = commit()
		return marker.CommitSeq != 0 || p.pendingMigration.CommitSeq != 0, e
	})
	return marker, err
}
