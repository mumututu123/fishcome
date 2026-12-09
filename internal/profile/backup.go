package profile

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	fishcrypto "fishcome/internal/crypto"
	"fishcome/internal/store"
)

const (
	backupFormat   = "tide-backup-1"
	maxArchiveSize = 1024 * 1024
)

func (p *Profile) ExportBackup(w io.Writer) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.lock == nil {
		return os.ErrClosed
	}
	if len(p.state.Identity) == 0 {
		return os.ErrNotExist
	}
	out := bufio.NewWriter(w)
	if _, err := out.WriteString(`{"format":"` + backupFormat + `",`); err != nil {
		return err
	}
	for _, part := range p.state.jsonFields() {
		if _, err := out.Write(part); err != nil {
			return err
		}
	}
	entries, err := os.ReadDir(filepath.Join(p.Dir, "archives"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	first := true
	for _, entry := range entries {
		id, ok := strings.CutSuffix(entry.Name(), ".gz")
		if entry.IsDir() || !ok || !fishcrypto.ValidArchiveID(id) {
			continue
		}
		if first {
			if _, err := out.WriteString(`,"archiveChunks":{`); err != nil {
				return err
			}
			first = false
		} else if err := out.WriteByte(','); err != nil {
			return err
		}
		if err := p.exportChunk(out, id); err != nil {
			return err
		}
	}
	if !first {
		if err := out.WriteByte('}'); err != nil {
			return err
		}
	}
	if err := out.WriteByte('}'); err != nil {
		return err
	}
	return out.Flush()
}

func (p *Profile) exportChunk(w *bufio.Writer, id string) error {
	raw, err := p.Store.GetArchiveRaw(id)
	if err != nil {
		return err
	}
	if _, err = w.WriteString(`"` + id + `":"`); err != nil {
		return err
	}
	enc := base64.NewEncoder(base64.StdEncoding, w)
	_, err = enc.Write(raw)
	if err = errors.Join(err, enc.Close()); err != nil {
		return err
	}
	return w.WriteByte('"')
}

// ImportBackup validates the entire document before changing any live state.
// Archive payloads are staged on disk one by one, not retained in memory.
// Only after validation do we publish immutable blobs and atomically replace
// the account/metadata/checkpoint record.
var errChunkTooLarge = errors.New("compressed archive too large")

type budgetReader struct {
	r     io.Reader
	limit int64
}

func (b *budgetReader) Read(p []byte) (int, error) {
	if b.limit < 0 {
		return b.r.Read(p)
	}
	if b.limit == 0 {
		return 0, errChunkTooLarge
	}
	if int64(len(p)) > b.limit {
		p = p[:b.limit]
	}
	n, err := b.r.Read(p)
	b.limit -= int64(n)
	return n, err
}

func (p *Profile) ImportBackup(r io.Reader) error {
	return p.importBackup(r, nil, p.saveState)
}

// commit runs under Profile.mu after every referenced chunk is synced. Its
// boolean denotes the durable boundary, beyond which chunks must be retained.
func (p *Profile) importBackup(r io.Reader, live *profileState, commit func(profileState) (bool, error)) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.lock == nil {
		return os.ErrClosed
	}
	dir, err := os.MkdirTemp(p.Dir, ".import-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	stage, err := store.Open(dir)
	if err != nil {
		return err
	}
	defer stage.Close()

	br := &budgetReader{r: r, limit: -1}
	dec := json.NewDecoder(br)
	if err := expectDelimiter(dec, '{'); err != nil {
		return err
	}
	var next profileState
	var format string
	sizes := make(map[string]int)
	seen := make(map[string]bool)
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			return err
		}
		field, ok := token.(string)
		if !ok || seen[field] {
			return errors.New("invalid or duplicate backup field")
		}
		seen[field] = true
		switch field {
		case "format":
			err = dec.Decode(&format)
		case "identity":
			err = dec.Decode(&next.Identity)
		case "histories":
			err = dec.Decode(&next.Histories)
		case "known":
			err = dec.Decode(&next.Known)
		case "checkpoint":
			err = dec.Decode(&next.Checkpoint)
		case "archiveChunks":
			err = readChunks(dec, br, stage, sizes)
		default:
			var ignored json.RawMessage
			err = dec.Decode(&ignored)
		}
		if err != nil {
			return fmt.Errorf("backup %s: %w", field, err)
		}
	}
	if err := expectDelimiter(dec, '}'); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("unexpected data after backup")
	}
	if format != backupFormat {
		return errors.New("invalid backup format")
	}
	if _, err := decodeIdentity(next.Identity); err != nil {
		return err
	}
	if err := normalizeMetadata(&next); err != nil {
		return err
	}
	if err := validateManifests(next, sizes); err != nil {
		return err
	}
	if !seen["checkpoint"] {
		// The supplied manifests have already been validated against the
		// staged bundle. Preserved live manifests refer to immutable chunks
		// already in the store, which publishImport leaves in place.
		next.Checkpoint = p.state.Checkpoint
		if live != nil {
			next.Checkpoint = live.Checkpoint
			if !seen["histories"] {
				next.Histories = live.Histories
			}
			if !seen["known"] {
				next.Known = live.Known
			}
		}
	}
	if err := stage.Close(); err != nil {
		return err
	}
	return p.publishImport(next, dir, sizes, commit)
}

func expectDelimiter(dec *json.Decoder, want json.Delim) error {
	token, err := dec.Token()
	if err != nil {
		return err
	}
	if token != want {
		return fmt.Errorf("expected JSON delimiter %q", want)
	}
	return nil
}

func normalizeMetadata(s *profileState) error {
	if len(s.Histories) == 0 || bytes.Equal(s.Histories, []byte("null")) {
		s.Histories = json.RawMessage("{}")
	}
	var cards map[string]json.RawMessage
	if err := json.Unmarshal(s.Histories, &cards); err != nil {
		return fmt.Errorf("invalid histories: %w", err)
	}
	if len(s.Known) == 0 || bytes.Equal(s.Known, []byte("null")) {
		s.Known = json.RawMessage("[]")
	}
	var known []json.RawMessage
	if err := json.Unmarshal(s.Known, &known); err != nil {
		return fmt.Errorf("invalid known: %w", err)
	}
	for _, v := range known {
		if len(v) == 0 || v[0] != '"' {
			return errors.New("known invitations must be strings")
		}
	}
	return nil
}

func readChunks(dec *json.Decoder, br *budgetReader, stage *store.Store, sizes map[string]int) error {
	token, err := dec.Token()
	if err != nil {
		return err
	}
	if token == nil {
		return nil
	}
	if token != json.Delim('{') {
		return errors.New("archiveChunks must be an object")
	}
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			return err
		}
		id, ok := token.(string)
		if !ok || !fishcrypto.ValidArchiveID(id) || sizes[id] != 0 {
			return errors.New("invalid or duplicate archive ID")
		}
		size, err := readChunk(dec, br, stage, id)
		if err != nil {
			return fmt.Errorf("archive %s: %w", id, err)
		}
		sizes[id] = size
	}
	return expectDelimiter(dec, '}')
}

func readChunk(dec *json.Decoder, br *budgetReader, stage *store.Store, id string) (int, error) {
	maxEncoded := base64.StdEncoding.EncodedLen(2 * maxArchiveSize)
	// Enforce the read bound on the stream before json.Decoder can allocate an
	// arbitrarily large string in memory.
	br.limit = int64(maxEncoded) + 8192
	defer func() { br.limit = -1 }()
	var encoded string
	if err := dec.Decode(&encoded); err != nil {
		return 0, err
	}
	if len(encoded) > maxEncoded {
		return 0, errChunkTooLarge
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil {
		return 0, err
	}
	// The manifest may appear after the bundle in the incoming JSON. Compute
	// its bounded raw size now; PutArchiveRaw checks SHA-256 and gzip integrity.
	z, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(io.Discard, io.LimitReader(z, maxArchiveSize+1))
	err = errors.Join(err, z.Close())
	if err != nil {
		return 0, err
	}
	if n < 1 || n > maxArchiveSize {
		return 0, errors.New("archive raw size out of range")
	}
	if err := stage.PutArchiveRaw(id, raw, int(n)); err != nil {
		return 0, err
	}
	return int(n), nil
}

type archiveManifest struct {
	ID      string `json:"id"`
	RawSize int    `json:"rawSize"`
}

type archiveOwner struct {
	Archives struct {
		Chunks map[string]archiveManifest `json:"chunks"`
	} `json:"archives"`
}

func validateManifests(s profileState, sizes map[string]int) error {
	check := func(owner archiveOwner) error {
		for id, m := range owner.Archives.Chunks {
			if !fishcrypto.ValidArchiveID(id) || id != m.ID || m.RawSize < 1 || m.RawSize > maxArchiveSize || sizes[id] != m.RawSize {
				return fmt.Errorf("archive manifest missing or invalid: %s", id)
			}
		}
		return nil
	}
	if len(s.Checkpoint) > 0 {
		var checkpoint struct {
			World *archiveOwner `json:"world"`
		}
		if err := json.Unmarshal(s.Checkpoint, &checkpoint); err != nil {
			return err
		}
		if checkpoint.World == nil {
			return errors.New("checkpoint missing world")
		}
		if err := check(*checkpoint.World); err != nil {
			return err
		}
	}
	var histories map[string]archiveOwner
	if err := json.Unmarshal(s.Histories, &histories); err != nil {
		return err
	}
	for _, card := range histories {
		if err := check(card); err != nil {
			return err
		}
	}
	return nil
}

func (p *Profile) publishImport(next profileState, stage string, sizes map[string]int, commit func(profileState) (bool, error)) error {
	dir := filepath.Join(p.Dir, "archives")
	if len(sizes) > 0 {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return err
		}
	}
	// Existing content-addressed chunks are immutable. In particular, a
	// rejected backup must never overwrite any existing gzip byte stream.
	for id := range sizes {
		path := filepath.Join(dir, id+".gz")
		if _, err := os.Stat(path); err == nil {
			raw, err := p.Store.GetArchiveRaw(id)
			if err != nil {
				return err
			}
			if _, err := fishcrypto.VerifyArchiveGzip(raw, id, sizes[id]); err != nil {
				return err
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	var added []string
	committed := false
	defer func() {
		if !committed {
			for _, path := range added {
				_ = os.Remove(path)
			}
		}
	}()
	for id := range sizes {
		path := filepath.Join(dir, id+".gz")
		if _, err := os.Stat(path); err == nil {
			continue
		}
		if err := replaceFile(filepath.Join(stage, "archives", id+".gz"), path); err != nil {
			return err
		}
		added = append(added, path)
	}
	if len(added) > 0 {
		if err := syncDir(dir); err != nil {
			return err
		}
	}
	committed, err := commit(next)
	return err
}
