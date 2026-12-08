// Package store implements the per-profile snapshot, WAL and archive store.
// The caller is responsible for exclusive ownership of the profile directory.
package store

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	walHeaderSize            = 17
	batchBytes               = 256 * 1024
	batchWaiters             = 64
	defaultGroupCommitWindow = 50 * time.Millisecond
)

type Frame struct {
	Seq     uint64
	Kind    uint8
	Payload []byte
}

type RecoveryReport struct {
	SnapshotFallback bool
	TruncatedTail    bool
	WALCorrupted     bool
}

type options struct{ groupCommitWindow time.Duration }
type Option func(*options)

// WithGroupCommitWindow sets the maximum batching interval before a flush.
func WithGroupCommitWindow(window time.Duration) Option {
	return func(o *options) { o.groupCommitWindow = window }
}

type Store struct {
	dir      string
	window   time.Duration
	report   RecoveryReport
	snapshot Snapshot
	frames   []Frame

	// mu guards sequence allocation, active generation and buffered frames.
	// No disk operations are performed while holding it.
	mu       sync.Mutex
	seq      uint64
	active   *walWriter
	writeErr error
	closed   bool
	closeErr error

	// Only compaction and close need serialization with one another.
	compactMu sync.Mutex
	commitSeq uint64
	walMax    map[uint64]uint64
}

type walWriter struct {
	gen          uint64
	file         *os.File
	pending      [][]byte
	pendingBytes int
	waiters      []chan error
	maxSeq       uint64
	wake         chan struct{}
	stop         chan struct{}
	done         chan struct{}
	err          error // Written by the worker, read only after done is closed.
}

// RecoveredSnapshot and RecoveredFrames expose the state at Open, not a live
// in-memory database. Replay frames in order after loading the snapshot.
func (s *Store) RecoveredSnapshot() Snapshot    { return s.snapshot }
func (s *Store) RecoveredFrames() []Frame       { return s.frames }
func (s *Store) RecoveryReport() RecoveryReport { return s.report }

func walPath(dir string, gen uint64) string {
	return filepath.Join(dir, fmt.Sprintf("wal-%d.log", gen))
}

func walGenerations(dir string) ([]uint64, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var gens []uint64
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasPrefix(name, "wal-") || !strings.HasSuffix(name, ".log") {
			continue
		}
		n, err := strconv.ParseUint(name[4:len(name)-4], 10, 64)
		if err == nil && name == fmt.Sprintf("wal-%d.log", n) {
			gens = append(gens, n)
		}
	}
	sort.Slice(gens, func(i, j int) bool { return gens[i] < gens[j] })
	return gens, nil
}

func Open(dir string, opts ...Option) (*Store, error) {
	o := options{groupCommitWindow: defaultGroupCommitWindow}
	for _, opt := range opts {
		opt(&o)
	}
	if o.groupCommitWindow <= 0 {
		return nil, errors.New("group commit window must be positive")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	s := &Store{dir: dir, window: o.groupCommitWindow, walMax: make(map[uint64]uint64)}
	snap, fallback, err := loadSnapshot(dir)
	if err != nil {
		return nil, err
	}
	s.snapshot, s.report.SnapshotFallback = snap, fallback
	s.seq, s.commitSeq = snap.CommitSeq, snap.CommitSeq
	gens, err := walGenerations(dir)
	if err != nil {
		return nil, err
	}
	var lastSeq uint64
	nextExpected := s.snapshot.CommitSeq + 1
	gen := uint64(1)
	for _, g := range gens {
		gen = g
		maxSeq, err := s.replayWAL(g, &lastSeq, &nextExpected)
		if err != nil {
			return nil, err
		}
		s.walMax[g] = maxSeq
		if s.report.WALCorrupted {
			// Do not publish a partial transaction history or append over evidence
			// of corruption. The caller can inspect the last good snapshot.
			s.frames = nil
			s.writeErr = errors.New("WAL corrupted; store is read-only")
			return s, nil
		}
		if lastSeq > s.seq {
			s.seq = lastSeq
		}
	}
	w, err := s.newWriter(gen, false)
	if err != nil {
		return nil, err
	}
	w.maxSeq = s.walMax[gen]
	s.active = w
	return s, nil
}

// replayWAL verifies all complete frames, including those already covered by
// the snapshot. Only an incomplete final frame is eligible for truncation.
func (s *Store) replayWAL(gen uint64, lastSeq, nextExpected *uint64) (uint64, error) {
	f, err := os.OpenFile(walPath(s.dir, gen), os.O_RDWR, 0600)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	size := info.Size()
	var maxSeq uint64
	for offset := int64(0); offset < size; {
		var header [8]byte
		remaining := size - offset
		if remaining < 8 {
			return maxSeq, s.truncateTail(f, offset)
		}
		if _, err := f.ReadAt(header[:], offset); err != nil {
			return 0, err
		}
		length := int64(binary.BigEndian.Uint32(header[:4]))
		if length < 9 {
			s.report.WALCorrupted = true
			return maxSeq, nil
		}
		if length > remaining-8 {
			// A corrupted length can disguise a middle frame as a partial tail.
			// First check whether a shorter body already matches this frame's CRC
			// (even if the following frame was itself truncated).
			complete, err := shorterCompleteFrame(f, offset+8, remaining-8, binary.BigEndian.Uint32(header[4:]), *lastSeq)
			if err != nil {
				return 0, err
			}
			if complete {
				s.report.WALCorrupted = true
				return maxSeq, nil
			}
			// Also check for a later valid frame if this one's CRC was damaged.
			later, err := laterValidFrame(f, offset+1, size, *lastSeq)
			if err != nil {
				return 0, err
			}
			if later {
				s.report.WALCorrupted = true
				return maxSeq, nil
			}
			return maxSeq, s.truncateTail(f, offset)
		}
		if length > int64(math.MaxInt) {
			s.report.WALCorrupted = true
			return maxSeq, nil
		}
		body := make([]byte, int(length))
		if _, err := f.ReadAt(body, offset+8); err != nil {
			return 0, err
		}
		seq := binary.BigEndian.Uint64(body[:8])
		if crc32.ChecksumIEEE(body) != binary.BigEndian.Uint32(header[4:]) || seq <= *lastSeq {
			s.report.WALCorrupted = true
			return maxSeq, nil
		}
		*lastSeq, maxSeq = seq, seq
		if seq > s.snapshot.CommitSeq {
			if seq != *nextExpected {
				s.report.WALCorrupted = true
				return maxSeq, nil
			}
			*nextExpected = seq + 1
			s.frames = append(s.frames, Frame{Seq: seq, Kind: body[8], Payload: body[9:]})
		}
		offset += 8 + length
	}
	return maxSeq, nil
}

func (s *Store) truncateTail(f *os.File, offset int64) error {
	if err := f.Truncate(offset); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	s.report.TruncatedTail = true
	return nil
}

func shorterCompleteFrame(f *os.File, start, size int64, wantCRC uint32, lastSeq uint64) (bool, error) {
	if size < 9 {
		return false, nil
	}
	r := bufio.NewReader(io.NewSectionReader(f, start, size))
	var head [9]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		return false, err
	}
	if binary.BigEndian.Uint64(head[:8]) <= lastSeq {
		return false, nil
	}
	checksum := crc32.ChecksumIEEE(head[:])
	for checksum != wantCRC {
		b, err := r.ReadByte()
		if err == io.EOF {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		checksum = crc32.Update(checksum, crc32.IEEETable, []byte{b})
	}
	return true, nil
}

func laterValidFrame(f *os.File, start, size int64, lastSeq uint64) (bool, error) {
	r := bufio.NewReaderSize(io.NewSectionReader(f, start, size-start), 64*1024)
	for pos := start; size-pos >= walHeaderSize; pos++ {
		h, err := r.Peek(walHeaderSize)
		if err != nil {
			return false, err
		}
		length := int64(binary.BigEndian.Uint32(h[:4]))
		if length >= 9 && length <= size-pos-8 && binary.BigEndian.Uint64(h[8:16]) > lastSeq {
			checksum := crc32.NewIEEE()
			if _, err := io.Copy(checksum, io.NewSectionReader(f, pos+8, length)); err != nil {
				return false, err
			}
			if checksum.Sum32() == binary.BigEndian.Uint32(h[4:8]) {
				return true, nil
			}
		}
		if _, err := r.Discard(1); err != nil {
			return false, err
		}
	}
	return false, nil
}

func (s *Store) newWriter(gen uint64, exclusive bool) (*walWriter, error) {
	flags := os.O_CREATE | os.O_WRONLY | os.O_APPEND
	if exclusive {
		flags |= os.O_EXCL
	}
	f, err := os.OpenFile(walPath(s.dir, gen), flags, 0600)
	if err != nil {
		return nil, err
	}
	w := &walWriter{gen: gen, file: f, wake: make(chan struct{}, 1), stop: make(chan struct{}), done: make(chan struct{})}
	go s.runWriter(w)
	return w, nil
}

func (s *Store) Append(kind uint8, payload []byte, durable bool) (uint64, error) {
	if uint64(len(payload)) > math.MaxUint32-9 || len(payload) > math.MaxInt-walHeaderSize {
		return 0, errors.New("WAL payload too large")
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return 0, os.ErrClosed
	}
	if s.writeErr != nil {
		err := s.writeErr
		s.mu.Unlock()
		return 0, err
	}
	if s.seq == math.MaxUint64 {
		s.mu.Unlock()
		return 0, errors.New("WAL sequence exhausted")
	}
	s.seq++
	seq, w := s.seq, s.active
	var header [walHeaderSize]byte
	binary.BigEndian.PutUint32(header[:4], uint32(9+len(payload)))
	binary.BigEndian.PutUint64(header[8:16], seq)
	header[16] = kind
	crc := crc32.Update(crc32.ChecksumIEEE(header[8:]), crc32.IEEETable, payload)
	binary.BigEndian.PutUint32(header[4:8], crc)
	// Keep full frames in independently sized chunks. A slow disk must not
	// cause Append to repeatedly copy a growing backlog under the mutex.
	frameSize := walHeaderSize + len(payload)
	last := len(w.pending) - 1
	if last < 0 || cap(w.pending[last])-len(w.pending[last]) < frameSize {
		capacity := batchBytes
		if last < 0 {
			capacity = 4096
		}
		w.pending = append(w.pending, make([]byte, 0, max(capacity, frameSize)))
		last++
	}
	w.pending[last] = append(w.pending[last], header[:]...)
	w.pending[last] = append(w.pending[last], payload...)
	w.pendingBytes += frameSize
	w.maxSeq = seq
	var waiter chan error
	if durable {
		waiter = make(chan error, 1)
		w.waiters = append(w.waiters, waiter)
	}
	if w.pendingBytes >= batchBytes || len(w.waiters) >= batchWaiters {
		select {
		case w.wake <- struct{}{}:
		default:
		}
	}
	s.mu.Unlock()
	if durable {
		if err := <-waiter; err != nil {
			return 0, err
		}
	}
	return seq, nil
}

func (s *Store) runWriter(w *walWriter) {
	defer close(w.done)
	ticker := time.NewTicker(s.window)
	defer ticker.Stop()
	for {
		select {
		case <-w.wake:
			s.flushWriter(w)
		case <-ticker.C:
			s.flushWriter(w)
		case <-w.stop:
			s.flushWriter(w)
			if w.err == nil {
				w.err = w.file.Sync()
			}
			w.err = errors.Join(w.err, w.file.Close())
			return
		}
	}
}

func (s *Store) flushWriter(w *walWriter) {
	s.mu.Lock()
	pending, waiters := w.pending, w.waiters
	w.pending, w.waiters = nil, nil
	w.pendingBytes = 0
	s.mu.Unlock()
	if len(pending) == 0 {
		return
	}
	if w.err == nil {
		for _, chunk := range pending {
			if _, w.err = w.file.Write(chunk); w.err != nil {
				break
			}
		}
		if w.err == nil {
			w.err = w.file.Sync()
		}
	}
	if w.err != nil {
		s.mu.Lock()
		if s.writeErr == nil {
			s.writeErr = w.err
		}
		s.mu.Unlock()
	}
	for _, waiter := range waiters {
		waiter <- w.err
	}
}

func (s *Store) Close() error {
	s.compactMu.Lock()
	defer s.compactMu.Unlock()
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return s.closeErr
	}
	s.closed = true
	w := s.active
	if w != nil {
		close(w.stop)
	}
	s.mu.Unlock()
	if w != nil {
		<-w.done
		s.closeErr = w.err
	}
	return s.closeErr
}
