package store

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	fishcrypto "fishcome/internal/crypto"
)

func openStore(t testing.TB, dir string, opts ...Option) *Store {
	t.Helper()
	s, err := Open(dir, opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s
}

func appendFrame(t testing.TB, s *Store, kind uint8, payload []byte, durable bool) uint64 {
	t.Helper()
	seq, err := s.Append(kind, payload, durable)
	if err != nil {
		t.Fatal(err)
	}
	return seq
}

func closeStore(t testing.TB, s *Store) {
	t.Helper()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

// Independent encoding check: tests the on-disk contract rather than the writer.
func wireFrame(seq uint64, kind uint8, payload []byte) []byte {
	b := make([]byte, 17+len(payload))
	binary.BigEndian.PutUint32(b, uint32(9+len(payload)))
	binary.BigEndian.PutUint64(b[8:], seq)
	b[16] = kind
	copy(b[17:], payload)
	binary.BigEndian.PutUint32(b[4:], crc32.ChecksumIEEE(b[8:]))
	return b
}

func readFile(t testing.TB, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func writeFile(t testing.TB, path string, b []byte) {
	t.Helper()
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestTailTruncationRecoversEveryCompleteFrame(t *testing.T) {
	for _, cut := range []int{1, 7, 8, 16, 19} {
		t.Run(strconv.Itoa(cut), func(t *testing.T) {
			dir := t.TempDir()
			s := openStore(t, dir)
			appendFrame(t, s, 3, []byte("fish"), false)
			appendFrame(t, s, 4, []byte("scene"), true)
			closeStore(t, s)
			path := filepath.Join(dir, "wal-1.log")
			valid := append(wireFrame(1, 3, []byte("fish")), wireFrame(2, 4, []byte("scene"))...)
			if !bytes.Equal(readFile(t, path), valid) {
				t.Fatal("incorrect WAL bytes")
			}
			writeFile(t, path, append(bytes.Clone(valid), wireFrame(3, 5, []byte("partial"))[:cut]...))
			s = openStore(t, dir)
			if r := s.RecoveryReport(); !r.TruncatedTail || r.WALCorrupted {
				t.Fatalf("report: %+v", r)
			}
			frames := s.RecoveredFrames()
			if len(frames) != 2 || frames[0].Seq != 1 || frames[1].Kind != 4 || string(frames[1].Payload) != "scene" {
				t.Fatalf("frames: %+v", frames)
			}
			if !bytes.Equal(readFile(t, path), valid) {
				t.Fatal("did not truncate to complete frames")
			}
			if seq := appendFrame(t, s, 5, []byte("next"), false); seq != 3 {
				t.Fatalf("seq=%d", seq)
			}
			closeStore(t, s)
			s = openStore(t, dir)
			if len(s.RecoveredFrames()) != 3 || s.RecoveryReport().TruncatedTail {
				t.Fatal("second recovery lost frames")
			}
		})
	}
}

func TestMiddleWALCorruptionRollsBackToSnapshot(t *testing.T) {
	for _, corrupt := range []struct {
		name   string
		mutate func([]byte)
	}{
		{"crc", func(b []byte) { b[4] ^= 1 }},
		{"short-length", func(b []byte) { binary.BigEndian.PutUint32(b, 3) }},
		{"oversized-length", func(b []byte) { binary.BigEndian.PutUint32(b, 0xFFFFFFFF) }},
	} {
		t.Run(corrupt.name, func(t *testing.T) {
			dir := t.TempDir()
			s := openStore(t, dir)
			appendFrame(t, s, 1, []byte("base"), false)
			if err := s.Compact(1, []byte("snapshot")); err != nil {
				t.Fatal(err)
			}
			appendFrame(t, s, 1, []byte("valid"), false)
			appendFrame(t, s, 2, []byte("damaged"), false)
			appendFrame(t, s, 3, []byte("later"), false)
			closeStore(t, s)
			path := filepath.Join(dir, "wal-2.log")
			raw := readFile(t, path)
			corrupt.mutate(raw[len(wireFrame(2, 1, []byte("valid"))):])
			writeFile(t, path, raw)
			// A later generation must not get applied either.
			writeFile(t, filepath.Join(dir, "wal-10.log"), wireFrame(5, 4, []byte("later generation")))
			s = openStore(t, dir)
			r := s.RecoveryReport()
			if !r.WALCorrupted || r.TruncatedTail {
				t.Fatalf("report: %+v", r)
			}
			if snap := s.RecoveredSnapshot(); snap.CommitSeq != 1 || string(snap.Payload) != "snapshot" || len(s.RecoveredFrames()) != 0 {
				t.Fatal("did not roll back to snapshot")
			}
			if !bytes.Equal(readFile(t, path), raw) {
				t.Fatal("damaged WAL was modified")
			}
			if _, err := s.Append(1, []byte("unsafe"), false); err == nil {
				t.Fatal("accepted append after corruption")
			}
		})
	}
}

func TestCorruptLengthBeforeIncompleteTailIsNotTruncated(t *testing.T) {
	dir := t.TempDir()
	first := wireFrame(1, 1, []byte("valid"))
	damaged := wireFrame(2, 2, []byte("length corrupted"))
	binary.BigEndian.PutUint32(damaged, 0xffffffff)
	partial := wireFrame(3, 3, []byte("partial"))[:10]
	raw := append(append(first, damaged...), partial...)
	path := filepath.Join(dir, "wal-1.log")
	writeFile(t, path, raw)
	s := openStore(t, dir)
	if r := s.RecoveryReport(); !r.WALCorrupted || r.TruncatedTail {
		t.Fatalf("invalid length mistaken for incomplete tail: %+v", r)
	}
	if !bytes.Equal(readFile(t, path), raw) {
		t.Fatal("corrupt WAL was truncated")
	}
}

func TestReplayWALGenerationsNumerically(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "wal-10.log"), wireFrame(2, 2, []byte("second")))
	writeFile(t, filepath.Join(dir, "wal-2.log"), wireFrame(1, 1, []byte("first")))
	s := openStore(t, dir)
	frames := s.RecoveredFrames()
	if len(frames) != 2 || frames[0].Seq != 1 || frames[1].Seq != 2 || s.RecoveryReport().WALCorrupted {
		t.Fatalf("wrong generation order: %+v", frames)
	}
	if seq := appendFrame(t, s, 3, nil, true); seq != 3 {
		t.Fatalf("seq=%d", seq)
	}
}

func TestSnapshotFallback(t *testing.T) {
	dir := t.TempDir()
	s := openStore(t, dir)
	appendFrame(t, s, 1, []byte("first"), false)
	if err := s.Compact(1, []byte("first snapshot")); err != nil {
		t.Fatal(err)
	}
	appendFrame(t, s, 1, []byte("second"), false)
	if err := s.Compact(2, []byte("second snapshot")); err != nil {
		t.Fatal(err)
	}
	closeStore(t, s)
	path := filepath.Join(dir, "snapshot.bin")
	raw := readFile(t, path)
	wantCRC := crc32.Update(crc32.ChecksumIEEE(raw[4:20]), crc32.IEEETable, raw[24:])
	if string(raw[:4]) != "FCSN" || binary.BigEndian.Uint32(raw[4:]) != 1 || binary.BigEndian.Uint64(raw[8:]) != 2 || binary.BigEndian.Uint32(raw[16:]) != uint32(len("second snapshot")) || binary.BigEndian.Uint32(raw[20:]) != wantCRC {
		t.Fatal("invalid snapshot wire header")
	}
	raw[len(raw)-1] ^= 1
	writeFile(t, path, raw)
	s = openStore(t, dir)
	if !s.RecoveryReport().SnapshotFallback {
		t.Fatal("missing fallback report")
	}
	if snap := s.RecoveredSnapshot(); snap.CommitSeq != 1 || string(snap.Payload) != "first snapshot" {
		t.Fatalf("snapshot: %+v", snap)
	}
	// A later compaction must not rotate the corrupt primary onto the only good backup.
	if err := s.Compact(1, []byte("recovered snapshot")); err != nil {
		t.Fatal(err)
	}
	closeStore(t, s)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	s = openStore(t, dir)
	if !s.RecoveryReport().SnapshotFallback || string(s.RecoveredSnapshot().Payload) != "first snapshot" {
		t.Fatal("missing primary did not fall back to the known good backup")
	}
}

func TestFailedSnapshotWriteKeepsWAL(t *testing.T) {
	dir := t.TempDir()
	s := openStore(t, dir, WithGroupCommitWindow(time.Millisecond))
	appendFrame(t, s, 1, []byte("before"), false)
	tmp := filepath.Join(dir, "snapshot.bin.tmp")
	if err := os.Mkdir(tmp, 0700); err != nil {
		t.Fatal(err)
	}
	if err := s.Compact(1, []byte("snapshot")); err == nil {
		t.Fatal("snapshot failure not returned")
	}
	if seq := appendFrame(t, s, 2, []byte("after"), true); seq != 2 {
		t.Fatalf("seq=%d", seq)
	}
	closeStore(t, s)
	s = openStore(t, dir)
	if frames := s.RecoveredFrames(); len(frames) != 2 || string(frames[0].Payload) != "before" || string(frames[1].Payload) != "after" {
		t.Fatalf("failed compaction lost data: %+v", frames)
	}
}

func TestCompactionRetainsUncommittedFramesAndAllowsConcurrentAppends(t *testing.T) {
	dir := t.TempDir()
	s := openStore(t, dir, WithGroupCommitWindow(5*time.Millisecond))
	for i := 0; i < 10; i++ {
		appendFrame(t, s, 1, []byte("base"), false)
	}
	// Partial compaction: even though the old generation is closed, its newer
	// entries must remain available for recovery.
	compactDone := make(chan error, 1)
	snapshot := bytes.Repeat([]byte("fish"), 4*1024*1024)
	go func() { compactDone <- s.Compact(5, snapshot) }()
	const workers = 4
	const count = 100
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	sequences := make(chan uint64, workers*count)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < count; j++ {
				seq, err := s.Append(2, []byte("concurrent"), j%20 == 0)
				if err != nil {
					errs <- err
					return
				}
				sequences <- seq
			}
		}()
	}
	wg.Wait()
	close(errs)
	close(sequences)
	for err := range errs {
		t.Fatal(err)
	}
	if err := <-compactDone; err != nil {
		t.Fatal(err)
	}
	seen := make(map[uint64]bool)
	for seq := range sequences {
		if seen[seq] {
			t.Fatal("duplicate seq")
		}
		seen[seq] = true
	}
	if len(seen) != workers*count {
		t.Fatal("lost append")
	}
	closeStore(t, s)
	s = openStore(t, dir)
	if got := s.RecoveredSnapshot(); got.CommitSeq != 5 || !bytes.Equal(got.Payload, snapshot) {
		t.Fatal("snapshot mismatch")
	}
	frames := s.RecoveredFrames()
	if len(frames) != 5+workers*count {
		t.Fatalf("lost frames: %d", len(frames))
	}
	for i, frame := range frames {
		if frame.Seq != uint64(i+6) {
			t.Fatalf("out of order: %d", frame.Seq)
		}
	}
	if err := s.Compact(uint64(10+workers*count), []byte("all")); err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(dir, "wal-*.log"))
	if err != nil || len(files) != 1 {
		t.Fatalf("old WAL not cleaned: %v %v", files, err)
	}
}

func TestAppendDoesNotWaitForCompactionIO(t *testing.T) {
	s := openStore(t, t.TempDir(), WithGroupCommitWindow(5*time.Second))
	// Force the old writer to block in a real OS write, without adding a
	// test-only hook to the Store. The new generation must still accept appends.
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	old := s.active
	if err := old.file.Close(); err != nil {
		t.Fatal(err)
	}
	old.file = writer
	appendFrame(t, s, 1, make([]byte, 1024*1024), false)
	compacted := make(chan error, 1)
	go func() { compacted <- s.Compact(1, []byte("snapshot")) }()
	select {
	case <-old.stop:
	case <-time.After(2 * time.Second):
		t.Fatal("compaction could not rotate a busy WAL")
	}
	appended := make(chan struct {
		seq uint64
		err error
	}, 1)
	go func() {
		seq, err := s.Append(2, []byte("new generation"), false)
		appended <- struct {
			seq uint64
			err error
		}{seq, err}
	}()
	select {
	case result := <-appended:
		if result.err != nil || result.seq != 2 {
			t.Fatalf("append: %+v", result)
		}
	case <-compacted:
		t.Fatal("compaction finished before blocked write was released")
	case <-time.After(2 * time.Second):
		t.Fatal("append waited for compaction IO")
	}
	// Releasing the pipe causes the intentional old-generation write failure.
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-compacted; err == nil {
		t.Fatal("old writer failure was not reported")
	}
}

func TestGroupCommitAndClose(t *testing.T) {
	dir := t.TempDir()
	s := openStore(t, dir, WithGroupCommitWindow(10*time.Millisecond))
	payload := []byte("before")
	seq := appendFrame(t, s, 1, payload, false)
	payload[0] = 'X'
	if seq != 1 {
		t.Fatal(seq)
	}
	var wg sync.WaitGroup
	done := make(chan uint64, 8)
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			seq, err := s.Append(2, []byte("durable"), true)
			if err != nil {
				errs <- err
				return
			}
			done <- seq
		}()
	}
	wg.Wait()
	close(done)
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if len(done) != 8 {
		t.Fatal("durable append lost")
	}
	wal := readFile(t, filepath.Join(dir, "wal-1.log"))
	if !bytes.HasPrefix(wal, wireFrame(1, 1, []byte("before"))) || len(wal) != len(wireFrame(1, 1, []byte("before")))+8*len(wireFrame(2, 2, []byte("durable"))) {
		t.Fatal("durable acknowledgements before write")
	}
	appendFrame(t, s, 3, []byte("passive final"), false)
	closeStore(t, s)
	closeStore(t, s)
	if _, err := s.Append(1, nil, true); err == nil {
		t.Fatal("append after close")
	}
	s = openStore(t, dir)
	if frames := s.RecoveredFrames(); len(frames) != 10 || string(frames[9].Payload) != "passive final" {
		t.Fatalf("close lost frames: %+v", frames)
	}
}

func TestGroupCommitFlushesFullBatchBeforeTimer(t *testing.T) {
	dir := t.TempDir()
	s := openStore(t, dir, WithGroupCommitWindow(5*time.Second))
	done := make(chan error, 1)
	go func() { _, err := s.Append(1, make([]byte, 256*1024), true); done <- err }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("full group waited for periodic flush")
	}
}

func TestPassiveWriteFlushesWithoutDurableAppend(t *testing.T) {
	dir := t.TempDir()
	s := openStore(t, dir, WithGroupCommitWindow(5*time.Millisecond))
	appendFrame(t, s, 1, []byte("swimming"), false)
	want := wireFrame(1, 1, []byte("swimming"))
	deadline := time.Now().Add(time.Second)
	for !bytes.Equal(readFile(t, filepath.Join(dir, "wal-1.log")), want) {
		if time.Now().After(deadline) {
			t.Fatal("passive write did not flush asynchronously")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestDurableWriteErrorWakesAllWaiters(t *testing.T) {
	s, err := Open(t.TempDir(), WithGroupCommitWindow(5*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// A real failed file write, not a mock of the group commit implementation.
	if err := s.active.file.Close(); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	results := make(chan error, 8)
	for i := 0; i < cap(results); i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _, err := s.Append(1, []byte("asset"), true); results <- err }()
	}
	wg.Wait()
	close(results)
	for err := range results {
		if err == nil {
			t.Fatal("durable append claimed success after write failure")
		}
	}
	if _, err := s.Append(1, nil, false); err == nil {
		t.Fatal("store did not expose persistent write failure")
	}
	if err := s.Close(); err == nil {
		t.Fatal("close concealed the failed write")
	}
}

func TestArchiveRawRoundTrip(t *testing.T) {
	s := openStore(t, t.TempDir())
	raw := []byte(`{"fish":"鱼"}`)
	id := fishcrypto.ArchiveHash(raw)
	var compressed bytes.Buffer
	w := gzip.NewWriter(&compressed)
	w.Name = "original.json"
	if _, err := w.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := s.PutArchiveRaw(id, compressed.Bytes(), len(raw)); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetArchiveRaw(id)
	if err != nil || !bytes.Equal(got, compressed.Bytes()) {
		t.Fatalf("archive changed: %v", err)
	}
	bad := bytes.Clone(got)
	bad[len(bad)-8] ^= 1
	if err := s.PutArchiveRaw(id, bad, len(raw)); err == nil {
		t.Fatal("accepted bad gzip")
	}
	if err := s.PutArchiveRaw("../"+id, got, len(raw)); err == nil {
		t.Fatal("accepted path traversal")
	}
	if _, err := s.GetArchiveRaw("../" + id); err == nil {
		t.Fatal("accepted path traversal")
	}
	if got, err := s.GetArchiveRaw(id); err != nil || !bytes.Equal(got, compressed.Bytes()) {
		t.Fatal("rejected archive overwrote valid file")
	}
}

func TestCorruptedSnapshotCommitSeqFallsBackToPrevious(t *testing.T) {
	dir := t.TempDir()
	s := openStore(t, dir)
	appendFrame(t, s, 1, []byte("f1"), true)
	if err := s.Compact(1, []byte("snap-1")); err != nil {
		t.Fatal(err)
	}
	appendFrame(t, s, 1, []byte("f2"), true)
	if err := s.Compact(2, []byte("snap-2")); err != nil {
		t.Fatal(err)
	}
	closeStore(t, s)

	// Corrupt ONLY commitSeq in snapshot.bin header while leaving payload intact.
	snapPath := filepath.Join(dir, "snapshot.bin")
	raw := readFile(t, snapPath)
	raw[15] ^= 0x55
	writeFile(t, snapPath, raw)

	reopened := openStore(t, dir)
	if !reopened.RecoveryReport().SnapshotFallback || reopened.RecoveredSnapshot().CommitSeq != 1 || string(reopened.RecoveredSnapshot().Payload) != "snap-1" {
		t.Fatalf("corrupted commitSeq was not rejected: report=%+v snap=%+v", reopened.RecoveryReport(), reopened.RecoveredSnapshot())
	}
}

func TestSnapshotFallbackWithWALSequenceGapRejectsDisconnectedReplay(t *testing.T) {
	dir := t.TempDir()
	s := openStore(t, dir)
	appendFrame(t, s, 1, []byte("f1"), true)
	if err := s.Compact(1, []byte("snap-1")); err != nil {
		t.Fatal(err)
	}
	appendFrame(t, s, 1, []byte("f2"), true)
	if err := s.Compact(2, []byte("snap-2")); err != nil {
		t.Fatal(err)
	}
	// Append seq 3 after seq 2's WAL was deleted by Compact(2).
	appendFrame(t, s, 1, []byte("f3"), true)
	closeStore(t, s)

	// Corrupt snapshot 2 so Open falls back to snapshot 1 (commitSeq=1), while WAL starts at seq=3.
	snapPath := filepath.Join(dir, "snapshot.bin")
	raw := readFile(t, snapPath)
	raw[len(raw)-1] ^= 0xff
	writeFile(t, snapPath, raw)

	reopened := openStore(t, dir)
	report := reopened.RecoveryReport()
	if !report.SnapshotFallback || !report.WALCorrupted {
		t.Fatalf("expected SnapshotFallback + WALCorrupted on sequence gap, got %+v", report)
	}
	if len(reopened.RecoveredFrames()) != 0 {
		t.Fatalf("disconnected WAL frame replayed after gap: %+v", reopened.RecoveredFrames())
	}
	if reopened.RecoveredSnapshot().CommitSeq != 1 || string(reopened.RecoveredSnapshot().Payload) != "snap-1" {
		t.Fatalf("unexpected fallback snapshot: %+v", reopened.RecoveredSnapshot())
	}
	if _, err := reopened.Append(1, []byte("more"), true); err == nil {
		t.Fatal("store accepted appends after detecting WAL sequence gap")
	}
}

func TestSnapshotRotationPreservesValidPreviousAndPrimary(t *testing.T) {
	dir := t.TempDir()
	s := openStore(t, dir)
	appendFrame(t, s, 1, []byte("f1"), true)
	if err := s.Compact(1, []byte("snap-1")); err != nil {
		t.Fatal(err)
	}
	appendFrame(t, s, 1, []byte("f2"), true)
	if err := s.Compact(2, []byte("snap-2")); err != nil {
		t.Fatal(err)
	}
	closeStore(t, s)

	prev, err := readSnapshot(filepath.Join(dir, "snapshot.prev.bin"))
	if err != nil || prev.CommitSeq != 1 || string(prev.Payload) != "snap-1" {
		t.Fatalf("previous snapshot invalid: %+v err=%v", prev, err)
	}
	curr, err := readSnapshot(filepath.Join(dir, "snapshot.bin"))
	if err != nil || curr.CommitSeq != 2 || string(curr.Payload) != "snap-2" {
		t.Fatalf("primary snapshot invalid: %+v err=%v", curr, err)
	}
}

func TestSnapshotBackupFailureAbortsCompactionAndKeepsWAL(t *testing.T) {
	dir := t.TempDir()
	s := openStore(t, dir)
	appendFrame(t, s, 1, []byte("f1"), true)
	if err := s.Compact(1, []byte("snap-1")); err != nil {
		t.Fatal(err)
	}
	appendFrame(t, s, 1, []byte("f2"), true)
	// Block snapshot.prev.bin replacement with a directory so backup fails.
	if err := os.Mkdir(filepath.Join(dir, "snapshot.prev.bin"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := s.Compact(2, []byte("snap-2")); err == nil {
		t.Fatal("compaction succeeded despite snapshot.prev.bin backup failure")
	}
	closeStore(t, s)

	// Primary snapshot must remain snap-1 and frame 2's WAL must be preserved.
	if err := os.Remove(filepath.Join(dir, "snapshot.prev.bin")); err != nil {
		t.Fatal(err)
	}
	reopened := openStore(t, dir)
	if reopened.RecoveredSnapshot().CommitSeq != 1 || string(reopened.RecoveredSnapshot().Payload) != "snap-1" {
		t.Fatalf("primary snapshot altered after backup failure: %+v", reopened.RecoveredSnapshot())
	}
	if frames := reopened.RecoveredFrames(); len(frames) != 1 || frames[0].Seq != 2 || string(frames[0].Payload) != "f2" {
		t.Fatalf("WAL not preserved after backup failure: %+v", frames)
	}
}

// 5,006 fish, each with four 32-bit values in a packed delta record.
func fishDeltaPayload() []byte {
	b := make([]byte, 5006*16)
	for i := 0; i < 5006; i++ {
		for j := 0; j < 4; j++ {
			binary.BigEndian.PutUint32(b[i*16+j*4:], uint32(i+j))
		}
	}
	return b
}

// Match the fish, travel, operation and two-cell body records of the browser's
// capacity fixture rather than treating the much smaller delta as a snapshot.
func fishSnapshotPayload(b *testing.B) []byte {
	b.Helper()
	fishes, travel, ops, chars := map[string]any{}, map[string]any{}, map[string]any{}, map[string]any{}
	const at int64 = 1760000000000
	const root = "00000000-0000-4000-8000-000000000001"
	for i := 0; i < 5006; i++ {
		id := fmt.Sprintf("00000000-0000-4000-a000-%012x", i)
		actor := fmt.Sprintf("owner-%d", i/8)
		x, y := (i%320)*6, 3+(i/320)*4
		cells := []map[string]any{{"x": 0, "y": 0, "ch": "o", "color": "#8be7df"}, {"x": 1, "y": 0, "ch": "鱼", "color": "#8be7df"}}
		fishes[id] = map[string]any{"id": id, "actor": actor, "nick": "压测", "gender": "male", "x": x, "y": y, "facing": 1, "created": at, "lastFed": at, "hungerAt": at + 86400000, "cx": 0, "cy": 0, "posAt": at}
		travel[id] = map[string]any{"since": at, "days": map[string]any{}}
		ops[id] = map[string]any{"id": id, "kind": "fish", "actor": actor, "nick": "压测", "gender": "male", "x": x, "y": y, "t": at, "cost": len(cells), "roots": []string{root}, "cells": cells}
		for j, cell := range cells {
			key := fmt.Sprintf("%s:%d", id, j)
			chars[key] = map[string]any{"x": cell["x"], "y": cell["y"], "ch": cell["ch"], "color": cell["color"], "id": key, "payer": actor, "kind": "fish", "entity": id, "path": []any{}, "created": at}
		}
	}
	payload, err := json.Marshal(map[string]any{"fishes": fishes, "travel": travel, "ops": ops, "chars": chars})
	if err != nil {
		b.Fatal(err)
	}
	return payload
}

func BenchmarkDeltaAppend5006(b *testing.B) {
	s := openStore(b, b.TempDir())
	payload := fishDeltaPayload()
	b.SetBytes(int64(len(payload)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := s.Append(1, payload, false); err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()
	closeStore(b, s)
}

func BenchmarkColdSnapshot5006(b *testing.B) {
	dir := b.TempDir()
	s := openStore(b, dir)
	payload := fishSnapshotPayload(b)
	appendFrame(b, s, 1, payload, false)
	if err := s.Compact(1, payload); err != nil {
		b.Fatal(err)
	}
	closeStore(b, s)
	b.SetBytes(int64(len(payload)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		s, err := Open(dir)
		if err != nil {
			b.Fatal(err)
		}
		if len(s.RecoveredSnapshot().Payload) != len(payload) {
			b.Fatal("snapshot mismatch")
		}
		if err := s.Close(); err != nil {
			b.Fatal(err)
		}
	}
}
