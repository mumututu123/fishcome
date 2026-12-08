package profile

import (
	"encoding/binary"
	"errors"
	"hash/crc32"
	"os"
	"path/filepath"
	"time"
)

const (
	OfflineLife    = 240 * time.Hour
	normalGrace    = 5 * time.Second
	maxOnlineDelta = 90 * time.Second
)

type Clock func() (time.Time, time.Duration)

// OnlineLease is driven by the daemon's heartbeat and connection events.
// The owning profile serializes calls to it; no background timer survives
// a frozen lease or keeps a daemon online by itself.
type OnlineLease struct {
	ActiveConnections int
	LastOnlineAt      int64
	OnlineSeconds     float64
	GracePeriod       time.Duration
	Expired           bool

	clock     Clock
	onFreeze  func(int64)
	prevWall  time.Time
	prevMono  time.Duration
	graceWall time.Time
	graceMono time.Duration
	inGrace   bool
}

func NewOnlineLease(clock Clock, onFreeze func(int64)) *OnlineLease {
	if clock == nil {
		start := time.Now()
		clock = func() (time.Time, time.Duration) { now := time.Now(); return now, time.Since(start) }
	}
	wall, mono := clock()
	return &OnlineLease{clock: clock, onFreeze: onFreeze, prevWall: wall, prevMono: mono, GracePeriod: normalGrace}
}

func (l *OnlineLease) Connect() {
	wall, mono := l.clock()
	l.Tick(wall, mono)
	if l.ActiveConnections == 0 {
		l.inGrace = false
		l.GracePeriod = normalGrace
	}
	l.ActiveConnections++
	if !l.Expired {
		l.LastOnlineAt = wall.UnixMilli()
	}
}

// ResetDeadline advances LastOnlineAt after the caller finishes settling a 240h expiration.
func (l *OnlineLease) ResetDeadline(wallNow time.Time, monoNow time.Duration) {
	l.Expired = false
	l.LastOnlineAt = wallNow.UnixMilli()
	l.prevWall, l.prevMono = wallNow, monoNow
}

func (l *OnlineLease) Disconnect() {
	if l.ActiveConnections == 0 {
		return
	}
	wall, mono := l.clock()
	l.Tick(wall, mono)
	l.ActiveConnections--
	if l.ActiveConnections == 0 {
		l.inGrace = true
		l.graceWall = wall.Add(l.GracePeriod)
		l.graceMono = mono + l.GracePeriod
	}
}

func (l *OnlineLease) BeginUpdateHandoff(grace time.Duration) {
	if grace <= 0 {
		return
	}
	wall, mono := l.clock()
	l.Tick(wall, mono)
	if l.ActiveConnections == 0 && !l.inGrace {
		return
	}
	if l.inGrace {
		l.graceWall = l.graceWall.Add(grace - l.GracePeriod)
		l.graceMono += grace - l.GracePeriod
	}
	l.GracePeriod = grace
}

func (l *OnlineLease) Tick(wallNow time.Time, monoNow time.Duration) {
	// Check the 240h wall-clock deadline before refreshing LastOnlineAt so a
	// multi-day OS sleep never erases an expired world's deadline.
	if l.Expired || (l.LastOnlineAt > 0 && IsExpired(time.UnixMilli(l.LastOnlineAt), wallNow)) {
		wasInGrace := l.inGrace
		l.Expired = true
		l.inGrace = false
		l.GracePeriod = normalGrace
		l.prevWall, l.prevMono = wallNow, monoNow
		if wasInGrace && l.onFreeze != nil {
			l.onFreeze(l.LastOnlineAt)
		}
		return
	}
	// Use wall timestamps stripped of Go's embedded monotonic clock, since the
	// independently supplied monotonic duration is used for jump detection.
	wallDelta := wallNow.Round(0).Sub(l.prevWall.Round(0))
	monoDelta := monoNow - l.prevMono
	valid := wallDelta >= 0 && wallDelta <= maxOnlineDelta && wallDelta-monoDelta <= maxOnlineDelta && monoDelta >= 0
	if l.ActiveConnections > 0 {
		if valid {
			l.OnlineSeconds += wallDelta.Seconds()
		}
		l.LastOnlineAt = wallNow.UnixMilli()
	} else if l.inGrace {
		wallRemaining := l.graceWall.Round(0).Sub(l.prevWall.Round(0))
		monoRemaining := l.graceMono - l.prevMono
		freeze := wallDelta >= wallRemaining || monoDelta >= monoRemaining
		if valid {
			delta := wallDelta
			if freeze {
				delta = min(delta, wallRemaining, monoRemaining)
			}
			if delta > 0 {
				l.OnlineSeconds += delta.Seconds()
				l.LastOnlineAt = l.prevWall.Add(delta).UnixMilli()
			}
		}
		if freeze {
			l.inGrace = false
			l.GracePeriod = normalGrace
			l.prevWall, l.prevMono = wallNow, monoNow
			if l.onFreeze != nil {
				l.onFreeze(l.LastOnlineAt)
			}
			return
		}
	}
	l.prevWall, l.prevMono = wallNow, monoNow
}

func IsExpired(lastOnlineAt, now time.Time) bool {
	return now.Round(0).Sub(lastOnlineAt.Round(0)) >= OfflineLife
}

func SavePriorWorld(dir string, raw []byte) error {
	path := filepath.Join(dir, "prior-world.snap")
	var crc [4]byte
	binary.BigEndian.PutUint32(crc[:], crc32.ChecksumIEEE(raw))
	_, err := atomicWrite(path, 0400, crc[:], raw)
	return err
}

func LoadPriorWorld(dir string) ([]byte, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "prior-world.snap"))
	if err != nil {
		return nil, err
	}
	if len(raw) < 4 || binary.BigEndian.Uint32(raw[:4]) != crc32.ChecksumIEEE(raw[4:]) {
		return nil, errors.New("prior world checksum mismatch")
	}
	return raw[4:], nil
}

func ClearPriorWorld(dir string) error {
	path := filepath.Join(dir, "prior-world.snap")
	if err := os.Chmod(path, 0600); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if err := os.Remove(path); err != nil {
		_ = os.Chmod(path, 0400)
		return err
	}
	return syncDir(dir)
}

// Active includes the bounded disconnected grace period.
func (l *OnlineLease) Active() bool { return !l.Expired && (l.ActiveConnections > 0 || l.inGrace) }
