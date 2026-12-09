package profile

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	fishcrypto "fishcome/internal/crypto"
)

func makeIdentity(t *testing.T, nick string) Identity {
	t.Helper()
	pub, secret, _, err := fishcrypto.GenerateKeyJWK()
	if err != nil {
		t.Fatal(err)
	}
	actor, err := fishcrypto.ActorID(pub)
	if err != nil {
		t.Fatal(err)
	}
	return Identity{Nick: nick, Actor: actor, Pub: pub, Secret: secret, Remainder: 12.5, Serial: 3}
}

func openTestProfile(t *testing.T, root, id string) *Profile {
	t.Helper()
	p, err := NewManager(root).OpenProfile(id)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := p.Close(); err != nil {
			t.Error(err)
		}
	})
	return p
}

func TestDataRootAndProfiles(t *testing.T) {
	base := t.TempDir()
	if runtime.GOOS == "windows" {
		t.Setenv("LOCALAPPDATA", base)
		base = filepath.Join(base, "Fishcome")
	} else {
		t.Setenv("XDG_DATA_HOME", base)
		base = filepath.Join(base, "fishcome")
	}
	for _, port := range []int{0, 39241, 40001} {
		want := base
		if port == 40001 {
			want = filepath.Join(base, "port-40001")
		}
		got, err := ResolveDataRoot("", port)
		if err != nil || got != want {
			t.Fatalf("port %d: %q %v, want %q", port, got, err, want)
		}
	}
	override := t.TempDir()
	if got, err := ResolveDataRoot(override, 40001); err != nil || got != override {
		t.Fatalf("override: %q %v", got, err)
	}
	manager := NewManager(base)
	for _, id := range []string{"", "..", "../escape", "a/b", "a\\b", "a.b", "你好", strings.Repeat("a", 65)} {
		if p, err := manager.OpenProfile(id); err == nil {
			p.Close()
			t.Fatalf("accepted %q", id)
		}
	}
	p := openTestProfile(t, base, "A-1_a")
	owner := makeIdentity(t, "Alice")
	if err := p.SaveIdentity(owner); err != nil {
		t.Fatal(err)
	}
	other := openTestProfile(t, filepath.Join(base, "port-40001"), "A-1_a")
	if _, err := other.LoadIdentity(); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("other tenant identity: %v", err)
	}
	profiles, err := manager.ListLocalProfiles()
	if err != nil || len(profiles) != 1 || profiles[0].ProfileID != "A-1_a" || profiles[0].Nick != "Alice" || profiles[0].Actor != owner.Actor || profiles[0].HasWorld || profiles[0].UpdatedAt <= 0 {
		t.Fatalf("list locked profile: %+v %v", profiles, err)
	}
	if _, err := NewManager(base).OpenProfile("A-1_a"); !errors.Is(err, ErrProfileLocked) {
		t.Fatalf("same process lock: %v", err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := openTestProfile(t, base, "A-1_a")
	got, err := reopened.LoadIdentity()
	if err != nil || got.Actor != owner.Actor || got.Remainder != 12.5 || got.Serial != 3 {
		t.Fatalf("reloaded identity: %+v %v", got, err)
	}
	another := openTestProfile(t, base, "other")
	if _, err := another.LoadIdentity(); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("separate profile ID has another profile's identity: %v", err)
	}
}

func TestDataRootFallback(t *testing.T) {
	home := t.TempDir()
	var want string
	if runtime.GOOS == "windows" {
		t.Setenv("LOCALAPPDATA", "")
		t.Setenv("APPDATA", home)
		want = filepath.Join(home, "Fishcome")
	} else {
		t.Setenv("XDG_DATA_HOME", "")
		t.Setenv("HOME", home)
		want = filepath.Join(home, ".local", "share", "fishcome")
	}
	got, err := ResolveDataRoot("", 39241)
	if err != nil || got != want {
		t.Fatalf("fallback: %q %v, want %q", got, err, want)
	}
	list, err := NewManager(got).ListLocalProfiles()
	if err != nil || len(list) != 0 {
		t.Fatalf("empty profile listing: %v %v", list, err)
	}
	if _, err := os.Stat(got); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read-only listing created storage: %v", err)
	}
}

func TestHelperHoldLock(t *testing.T) {
	root := os.Getenv("FISHCOME_TEST_LOCK_ROOT")
	if root == "" {
		return
	}
	p, err := NewManager(root).OpenProfile("shared")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if _, err := fmt.Fprintln(os.Stdout, "locked"); err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
		t.Fatal(err)
	}
}

func TestCrossProcessLock(t *testing.T) {
	root := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperHoldLock$")
	cmd.Env = append(os.Environ(), "FISHCOME_TEST_LOCK_ROOT="+root)
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waited := false
	defer func() {
		in.Close()
		if !waited {
			cmd.Process.Kill()
			cmd.Wait()
		}
	}()
	ready := make(chan string, 1)
	go func() { var word string; fmt.Fscan(out, &word); ready <- word }()
	select {
	case word := <-ready:
		if word != "locked" {
			t.Fatalf("child did not acquire lock: %q", word)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("child lock timed out")
	}
	m := NewManager(root)
	if p, err := m.OpenProfile("shared"); !errors.Is(err, ErrProfileLocked) {
		if p != nil {
			p.Close()
		}
		t.Fatalf("parent acquired child lock: %v", err)
	}
	in.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("child: %v %s", err, stderr.String())
	}
	waited = true
	openTestProfile(t, root, "shared")
}

func gzipChunk(t *testing.T, raw []byte) (string, []byte) {
	t.Helper()
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	if _, err := w.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return fishcrypto.ArchiveHash(raw), b.Bytes()
}

func backupBytes(t *testing.T, identity Identity, checkpoint any, chunks map[string]string) []byte {
	t.Helper()
	data := map[string]any{"format": "tide-backup-1", "identity": identity, "histories": map[string]any{}, "known": []string{"YL1-invite"}}
	if checkpoint != nil {
		data["checkpoint"] = checkpoint
	}
	if chunks != nil {
		data["archiveChunks"] = chunks
	}
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func exportBytes(t *testing.T, p *Profile) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := p.ExportBackup(&buf); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestBackupRoundTripAndTamper(t *testing.T) {
	root := t.TempDir()
	p := openTestProfile(t, root, "source")
	alice := makeIdentity(t, "Alice")
	if err := p.ImportBackup(bytes.NewReader(backupBytes(t, alice, nil, nil))); err != nil {
		t.Fatal(err)
	}
	var legacy map[string]json.RawMessage
	if err := json.Unmarshal(exportBytes(t, p), &legacy); err != nil {
		t.Fatal(err)
	}
	if _, ok := legacy["checkpoint"]; ok {
		t.Fatal("legacy export contains checkpoint")
	}

	raw := []byte(`{"records":{"chats":{}}}`)
	id, gz := gzipChunk(t, raw)
	checkpoint := map[string]any{"at": 123, "lastOnlineAt": 120, "world": map[string]any{"roots": map[string]any{}, "archives": map[string]any{"chunks": map[string]any{id: map[string]any{"id": id, "rawSize": len(raw)}}}}}
	bundle := map[string]string{id: base64.StdEncoding.EncodeToString(gz)}
	full := backupBytes(t, alice, checkpoint, bundle)
	if err := p.ImportBackup(bytes.NewReader(full)); err != nil {
		t.Fatal(err)
	}
	exported := exportBytes(t, p)
	dst := openTestProfile(t, root, "dest")
	if err := dst.ImportBackup(bytes.NewReader(exported)); err != nil {
		t.Fatal(err)
	}
	if got, err := dst.Store.GetArchiveRaw(id); err != nil || !bytes.Equal(got, gz) {
		t.Fatalf("archive roundtrip: %v", err)
	}
	if err := dst.Close(); err != nil {
		t.Fatal(err)
	}
	dst = openTestProfile(t, root, "dest")
	if got := exportBytes(t, dst); !bytes.Equal(exported, got) {
		t.Fatal("restart changed backup")
	}

	wrong := alice
	wrong.Actor = strings.Repeat("0", 64)
	bob := makeIdentity(t, "Bob")
	mismatched := alice
	mismatched.Secret = bob.Secret
	badSize := map[string]any{"world": map[string]any{"archives": map[string]any{"chunks": map[string]any{id: map[string]any{"id": id, "rawSize": len(raw) + 1}}}}}
	freshID, freshGz := gzipChunk(t, []byte("new chunk"))
	invalid := [][]byte{
		backupBytes(t, wrong, checkpoint, bundle),
		backupBytes(t, mismatched, checkpoint, bundle),
		backupBytes(t, bob, map[string]any{}, nil),
		backupBytes(t, bob, badSize, bundle),
		backupBytes(t, bob, checkpoint, map[string]string{}),
		backupBytes(t, bob, checkpoint, map[string]string{id: base64.StdEncoding.EncodeToString(freshGz), freshID: base64.StdEncoding.EncodeToString(freshGz)}),
		append(append([]byte{}, full...), 'x'),
	}
	for i, input := range invalid {
		if err := dst.ImportBackup(bytes.NewReader(input)); err == nil {
			t.Fatalf("accepted invalid backup %d", i)
		}
		if got := exportBytes(t, dst); !bytes.Equal(got, exported) {
			t.Fatalf("bad backup %d changed profile", i)
		}
	}
	if _, err := dst.Store.GetArchiveRaw(freshID); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("invalid import left archive: %v", err)
	}
	if err := dst.ImportBackup(bytes.NewReader(backupBytes(t, bob, nil, nil))); err != nil {
		t.Fatal(err)
	}
	got, err := dst.LoadIdentity()
	if err != nil || got.Actor != bob.Actor {
		t.Fatalf("legacy replacement: %+v %v", got, err)
	}
	var after map[string]json.RawMessage
	if err := json.Unmarshal(exportBytes(t, dst), &after); err != nil {
		t.Fatal(err)
	}
	if len(after["checkpoint"]) == 0 {
		t.Fatal("legacy import erased existing world")
	}
	if summaries, err := NewManager(root).ListLocalProfiles(); err != nil || len(summaries) != 2 || !summaries[0].HasWorld || !summaries[1].HasWorld {
		t.Fatalf("world summaries: %+v %v", summaries, err)
	}
}

type countingStream struct {
	prefix []byte
	pos    int
	body   int64
	read   int64
}

func (c *countingStream) Read(p []byte) (int, error) {
	if c.pos < len(c.prefix) {
		n := copy(p, c.prefix[c.pos:])
		c.pos += n
		c.read += int64(n)
		return n, nil
	}
	if c.body <= 0 {
		return 0, io.EOF
	}
	n := len(p)
	if int64(n) > c.body {
		n = int(c.body)
	}
	for i := 0; i < n; i++ {
		p[i] = 'A'
	}
	c.body -= int64(n)
	c.read += int64(n)
	return n, nil
}

func TestOversizedArchiveChunkAbortsBeforeFullAllocation(t *testing.T) {
	root := t.TempDir()
	p := openTestProfile(t, root, "bounded")
	fakeID := strings.Repeat("a", 64)
	stream := &countingStream{
		prefix: []byte(`{"format":"tide-backup-1","archiveChunks":{"` + fakeID + `":"`),
		body:   64 * 1024 * 1024, // 64 MiB single string payload
	}
	err := p.ImportBackup(stream)
	if err == nil {
		t.Fatal("expected oversized archive chunk to fail")
	}
	if stream.read >= 4*1024*1024 {
		t.Fatalf("read %d bytes before aborting oversized chunk; expected bounded stream abort < 4 MiB", stream.read)
	}
}

func measureHeap(t *testing.T, name string, work func() error) {
	t.Helper()
	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	done := make(chan struct{})
	peak := make(chan uint64, 1)
	go func() {
		max := before.HeapAlloc
		ticker := time.NewTicker(time.Millisecond)
		defer ticker.Stop()
		for {
			var stats runtime.MemStats
			runtime.ReadMemStats(&stats)
			if stats.HeapAlloc > max {
				max = stats.HeapAlloc
			}
			select {
			case <-done:
				peak <- max
				return
			case <-ticker.C:
			}
		}
	}()
	err := work()
	close(done)
	delta := <-peak - before.HeapAlloc
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s peak heap delta: %.2f MiB", name, float64(delta)/(1024*1024))
	if delta >= 16*1024*1024 {
		t.Fatalf("%s heap delta exceeds 16 MiB", name)
	}
}

func TestStreamingLargeBackup(t *testing.T) {
	root := t.TempDir()
	src := openTestProfile(t, root, "src")
	fixture, err := os.Create(filepath.Join(root, "fixture.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer fixture.Close()
	// Put the archive bundle first to ensure the decoder does not rely on
	// field order, and generate the fixture itself without buffering 32 MiB.
	if _, err := fmt.Fprint(fixture, `{"format":"tide-backup-1","archiveChunks":{`); err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewSource(42))
	chunks, chunkSize, minCompressed := 64, 512*1024, 32*1024*1024
	if testing.Short() {
		chunks, chunkSize, minCompressed = 4, 128*1024, 512*1024
	}
	ids := make([]string, 0, chunks)
	manifests := make(map[string]map[string]any)
	var compressed int
	for i := 0; i < chunks; i++ {
		random := make([]byte, chunkSize)
		rng.Read(random)
		raw := []byte(`{"data":"` + base64.StdEncoding.EncodeToString(random) + `"}`)
		id, gz := gzipChunk(t, raw)
		if i > 0 {
			if _, err := fmt.Fprint(fixture, ","); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := fmt.Fprintf(fixture, `"%s":"%s"`, id, base64.StdEncoding.EncodeToString(gz)); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
		manifests[id] = map[string]any{"id": id, "version": 1, "rawSize": len(raw)}
		compressed += len(gz)
	}
	if compressed < minCompressed {
		t.Fatalf("fixture too small: %d", compressed)
	}
	owner, err := json.Marshal(makeIdentity(t, "Archive owner"))
	if err != nil {
		t.Fatal(err)
	}
	checkpoint, err := json.Marshal(map[string]any{"world": map[string]any{"archives": map[string]any{"version": 1, "chunks": manifests}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintf(fixture, `},"identity":%s,"histories":{},"known":[],"checkpoint":%s}`, owner, checkpoint); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	t.Logf("fixture: %d chunks, %.2f MiB compressed", len(ids), float64(compressed)/(1024*1024))
	run := func(name string, work func() error) {
		t.Helper()
		if testing.Short() {
			if err := work(); err != nil {
				t.Fatal(err)
			}
			return
		}
		measureHeap(t, name, work)
	}
	run("import (bundle before manifest)", func() error { return src.ImportBackup(fixture) })
	f, err := os.Create(filepath.Join(root, "backup.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	run("export", func() error { return src.ExportBackup(f) })
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	dst := openTestProfile(t, root, "dst")
	run("import", func() error { return dst.ImportBackup(f) })
	for _, id := range ids {
		a, err := src.Store.GetArchiveRaw(id)
		if err != nil {
			t.Fatal(err)
		}
		b, err := dst.Store.GetArchiveRaw(id)
		if err != nil || !bytes.Equal(a, b) {
			t.Fatalf("chunk %s: %v", id, err)
		}
	}
}

func TestBackupPreservesRawJSONAcrossRestart(t *testing.T) {
	root := t.TempDir()
	p := openTestProfile(t, root, "raw")
	owner, err := json.Marshal(makeIdentity(t, "Alice"))
	if err != nil {
		t.Fatal(err)
	}
	// Browser JSON.stringify leaves HTML-significant characters unescaped.
	// Preserve these original bytes, including nested signed payloads.
	histories := `{"old":{"id":"old","description":"<>&","unknown":42}}`
	checkpoint := `{"world":{"message":"<>&","future":true},"at":100}`
	input := `{"format":"tide-backup-1","identity":` + string(owner) + `,"histories":` + histories + `,"known":[],"checkpoint":` + checkpoint + `}`
	if err := p.ImportBackup(strings.NewReader(input)); err != nil {
		t.Fatal(err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	p = openTestProfile(t, root, "raw")
	got := string(exportBytes(t, p))
	if got != input {
		t.Fatal("raw JSON changed after restart")
	}
}

func TestImportMalformedMetadataAndPartialBundle(t *testing.T) {
	root := t.TempDir()
	p := openTestProfile(t, root, "import")
	alice := makeIdentity(t, "Alice")
	if err := p.SaveIdentity(alice); err != nil {
		t.Fatal(err)
	}
	old := exportBytes(t, p)
	bob, err := json.Marshal(makeIdentity(t, "Bob"))
	if err != nil {
		t.Fatal(err)
	}
	prefix := `{"format":"tide-backup-1","identity":` + string(bob)
	id, gz := gzipChunk(t, []byte("valid first chunk"))
	oversizeID, oversizeGz := gzipChunk(t, bytes.Repeat([]byte("a"), 1024*1024+1))
	for _, suffix := range []string{
		`,"checkpoint":null}`,
		`,"checkpoint":{"world":null}}`,
		`,"known":[null]}`,
		`,"histories":[]}`,
		`,"archiveChunks":{"` + id + `":"` + base64.StdEncoding.EncodeToString(gz) + `","` + strings.Repeat("0", 64) + `":"invalid base64!"}}`,
		`,"archiveChunks":{"` + oversizeID + `":"` + base64.StdEncoding.EncodeToString(oversizeGz) + `"}}`,
	} {
		if err := p.ImportBackup(strings.NewReader(prefix + suffix)); err == nil {
			t.Fatalf("accepted malformed input: %s", suffix)
		}
		if got := exportBytes(t, p); !bytes.Equal(got, old) {
			t.Fatal("invalid import changed existing data")
		}
		if _, err := p.Store.GetArchiveRaw(id); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("partial bundle persisted: %v", err)
		}
	}
}
