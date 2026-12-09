package store

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"math"
	"os"
	"path/filepath"
)

const snapshotHeaderSize = 24

type Snapshot struct {
	CommitSeq uint64
	Payload   []byte
}

func snapshotCRC(header, payload []byte) uint32 {
	c := crc32.ChecksumIEEE(header[4:20])
	return crc32.Update(c, crc32.IEEETable, payload)
}

func readSnapshot(path string) (Snapshot, error) {
	var snap Snapshot
	b, err := os.ReadFile(path)
	if err != nil {
		return snap, err
	}
	if len(b) < snapshotHeaderSize || string(b[:4]) != "FCSN" || binary.BigEndian.Uint32(b[4:8]) != 1 || uint64(binary.BigEndian.Uint32(b[16:20])) != uint64(len(b)-snapshotHeaderSize) || binary.BigEndian.Uint32(b[20:24]) != snapshotCRC(b[:snapshotHeaderSize], b[snapshotHeaderSize:]) {
		return snap, fmt.Errorf("invalid snapshot: %s", path)
	}
	return Snapshot{CommitSeq: binary.BigEndian.Uint64(b[8:16]), Payload: b[snapshotHeaderSize:]}, nil
}

func loadSnapshot(dir string) (Snapshot, bool, error) {
	current, err := readSnapshot(filepath.Join(dir, "snapshot.bin"))
	if err == nil {
		return current, false, nil
	}
	prev, prevErr := readSnapshot(filepath.Join(dir, "snapshot.prev.bin"))
	if prevErr == nil {
		return prev, true, nil
	}
	if errors.Is(err, os.ErrNotExist) && errors.Is(prevErr, os.ErrNotExist) {
		return Snapshot{}, false, nil
	}
	return Snapshot{}, true, errors.Join(err, prevErr)
}

// writeSynced closes the file even on an unsuccessful write or sync.
func writeSynced(f *os.File, parts ...[]byte) error {
	var err error
	for _, p := range parts {
		if _, err = f.Write(p); err != nil {
			break
		}
	}
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

func writeSnapshot(dir string, seq uint64, payload []byte) error {
	path := filepath.Join(dir, "snapshot.bin")
	temp := path + ".tmp"
	prev := filepath.Join(dir, "snapshot.prev.bin")
	prevTemp := prev + ".tmp"
	var h [snapshotHeaderSize]byte
	copy(h[:4], "FCSN")
	binary.BigEndian.PutUint32(h[4:8], 1)
	binary.BigEndian.PutUint64(h[8:16], seq)
	binary.BigEndian.PutUint32(h[16:20], uint32(len(payload)))
	binary.BigEndian.PutUint32(h[20:24], snapshotCRC(h[:], payload))
	f, err := os.OpenFile(temp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer os.Remove(temp)
	if err := writeSynced(f, h[:], payload); err != nil {
		return err
	}
	// Preserve a synced backup of the current valid primary before replacing it
	// in place, so snapshot.bin is never absent and recovery never loses a valid
	// previous snapshot to a corrupt primary. Any backup failure aborts compaction
	// so old WAL files are retained.
	if existing, err := os.ReadFile(path); err == nil && len(existing) >= snapshotHeaderSize &&
		string(existing[:4]) == "FCSN" && binary.BigEndian.Uint32(existing[4:8]) == 1 &&
		uint64(binary.BigEndian.Uint32(existing[16:20])) == uint64(len(existing)-snapshotHeaderSize) &&
		binary.BigEndian.Uint32(existing[20:24]) == snapshotCRC(existing[:snapshotHeaderSize], existing[snapshotHeaderSize:]) {
		pf, err := os.OpenFile(prevTemp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		defer os.Remove(prevTemp)
		if err := writeSynced(pf, existing); err != nil {
			return err
		}
		if err := replaceFile(prevTemp, prev); err != nil {
			return err
		}
		if err := syncDir(dir); err != nil {
			return err
		}
	}
	if err := replaceFile(temp, path); err != nil {
		return err
	}
	return syncDir(dir)
}

// Compact switches appends to the next generation before doing any old-WAL
// flush, snapshot IO or cleanup. New appends never wait for the snapshot disk IO.
func (s *Store) Compact(commitSeq uint64, snapshotPayload []byte) error {
	if uint64(len(snapshotPayload)) > math.MaxUint32 {
		return errors.New("snapshot payload too large")
	}
	s.compactMu.Lock()
	defer s.compactMu.Unlock()
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return os.ErrClosed
	}
	if s.writeErr != nil {
		err := s.writeErr
		s.mu.Unlock()
		return err
	}
	if commitSeq < s.commitSeq || commitSeq > s.seq {
		s.mu.Unlock()
		return errors.New("invalid snapshot commit sequence")
	}
	old := s.active
	if old.gen == math.MaxUint64 {
		s.mu.Unlock()
		return errors.New("WAL generation exhausted")
	}
	s.mu.Unlock()
	// Opening the new file is outside the append lock as well.
	next, err := s.newWriter(old.gen+1, true)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.active = next
	s.walMax[old.gen] = old.maxSeq
	close(old.stop)
	s.mu.Unlock()
	<-old.done
	if old.err != nil {
		s.mu.Lock()
		if s.writeErr == nil {
			s.writeErr = old.err
		}
		s.mu.Unlock()
		return old.err
	}
	if err := writeSnapshot(s.dir, commitSeq, snapshotPayload); err != nil {
		return err
	}
	s.commitSeq = commitSeq
	// Retain generations containing entries beyond the snapshot boundary.
	var cleanupErr error
	for gen, maxSeq := range s.walMax {
		if gen < next.gen && maxSeq <= commitSeq {
			if err := os.Remove(walPath(s.dir, gen)); err != nil && !errors.Is(err, os.ErrNotExist) {
				cleanupErr = errors.Join(cleanupErr, err)
				continue
			}
			delete(s.walMax, gen)
		}
	}
	return cleanupErr
}
