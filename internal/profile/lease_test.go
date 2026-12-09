package profile

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type testClock struct {
	wall time.Time
	mono time.Duration
}

func (c *testClock) now() (time.Time, time.Duration) { return c.wall, c.mono }
func (c *testClock) step(lease *OnlineLease, wall, mono time.Duration) {
	c.wall = c.wall.Add(wall)
	c.mono += mono
	lease.Tick(c.wall, c.mono)
}

func TestLeaseGraceAndIdle(t *testing.T) {
	c := testClock{wall: time.Unix(1700000000, 0)}
	var frozen []int64
	l := NewOnlineLease(c.now, func(at int64) { frozen = append(frozen, at) })
	c.step(l, 10*time.Second, 10*time.Second)
	if l.OnlineSeconds != 0 {
		t.Fatal("idle daemon accrued online time")
	}
	l.Connect()
	l.Connect()
	c.step(l, 10*time.Second, 10*time.Second)
	l.Disconnect()
	c.step(l, 5*time.Second, 5*time.Second)
	if len(frozen) != 0 {
		t.Fatal("froze with one remaining tab")
	}
	l.Disconnect()
	c.step(l, 4*time.Second, 4*time.Second)
	if len(frozen) != 0 {
		t.Fatal("froze before grace expired")
	}
	c.step(l, 3*time.Second, 3*time.Second)
	if l.OnlineSeconds != 20 || len(frozen) != 1 || frozen[0] != c.wall.Add(-2*time.Second).UnixMilli() || l.LastOnlineAt != frozen[0] {
		t.Fatalf("freeze: online=%v callback=%v last=%v", l.OnlineSeconds, frozen, l.LastOnlineAt)
	}
	c.step(l, 24*time.Hour, 24*time.Hour)
	if l.OnlineSeconds != 20 || len(frozen) != 1 {
		t.Fatal("frozen daemon accrued time")
	}
	l.Connect()
	c.step(l, time.Second, time.Second)
	if l.OnlineSeconds != 21 {
		t.Fatal("did not resume accrual")
	}
}

func TestLeaseUpdateHandoff(t *testing.T) {
	c := testClock{wall: time.Unix(1700000000, 0)}
	frozen := 0
	l := NewOnlineLease(c.now, func(int64) { frozen++ })
	l.Connect()
	l.BeginUpdateHandoff(20 * time.Second)
	l.Disconnect()
	c.step(l, 15*time.Second, 15*time.Second)
	l.Connect()
	if frozen != 0 || l.OnlineSeconds != 15 {
		t.Fatalf("handoff froze: %d %v", frozen, l.OnlineSeconds)
	}
	l.Disconnect()
	c.step(l, 5*time.Second, 5*time.Second)
	if frozen != 1 || l.OnlineSeconds != 20 {
		t.Fatal("ordinary grace not restored after handoff")
	}
}

func TestLeaseUpdateHandoffWithMultipleTabs(t *testing.T) {
	c := testClock{wall: time.Unix(1700000000, 0)}
	frozen := 0
	l := NewOnlineLease(c.now, func(int64) { frozen++ })
	l.Connect()
	l.BeginUpdateHandoff(20 * time.Second)
	// Another tab opening before the old tabs close is not the end of
	// the handoff. The grace period starts when the last tab closes.
	l.Connect()
	l.Disconnect()
	l.Disconnect()
	c.step(l, 15*time.Second, 15*time.Second)
	if frozen != 0 {
		t.Fatal("additional tab cancelled the update grace")
	}
	l.Connect()
	l.Disconnect()
	c.step(l, 5*time.Second, 5*time.Second)
	if frozen != 1 {
		t.Fatal("ordinary grace not restored after reconnection")
	}
}

func TestLeaseClockJumps(t *testing.T) {
	c := testClock{wall: time.Unix(1700000000, 0)}
	l := NewOnlineLease(c.now, nil)
	l.Connect()
	c.step(l, time.Second, time.Second)
	for _, jump := range []struct{ wall, mono time.Duration }{
		{120 * time.Second, 120 * time.Second}, {101 * time.Second, time.Second}, {-time.Minute, time.Second},
	} {
		c.step(l, jump.wall, jump.mono)
		if l.OnlineSeconds != 1 {
			t.Fatalf("clock jump accrued %v", l.OnlineSeconds)
		}
	}
	c.step(l, 2*time.Second, 2*time.Second)
	if l.OnlineSeconds != 3 {
		t.Fatalf("anchor not reset: %v", l.OnlineSeconds)
	}
}

func TestWorldDeadlinePriorWorld(t *testing.T) {
	root := t.TempDir()
	p := openTestProfile(t, root, "world")
	last := time.Unix(1700000000, 0)
	if IsExpired(last, last.Add(OfflineLife-time.Millisecond)) || !IsExpired(last, last.Add(OfflineLife)) || IsExpired(last, last.Add(-time.Second)) {
		t.Fatal("incorrect 240h boundary")
	}
	raw := []byte(`{"world":{"oldRoot":"still alive"}}`)
	if err := SavePriorWorld(p.Dir, raw); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(p.Dir, "prior-world.snap"))
	if err != nil || info.Mode().Perm()&0222 != 0 {
		t.Fatalf("prior world not read-only: %v %v", info, err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	p = openTestProfile(t, root, "world")
	if got, err := LoadPriorWorld(p.Dir); err != nil || !bytes.Equal(got, raw) {
		t.Fatalf("resurrection: %q %v", got, err)
	}
	raw = []byte("replacement")
	if err := SavePriorWorld(p.Dir, raw); err != nil {
		t.Fatal(err)
	}
	if got, err := LoadPriorWorld(p.Dir); err != nil || !bytes.Equal(got, raw) {
		t.Fatalf("replacement: %q %v", got, err)
	}
	path := filepath.Join(p.Dir, "prior-world.snap")
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	b[len(b)-1] ^= 1
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadPriorWorld(p.Dir); err == nil {
		t.Fatal("corrupt prior world accepted")
	}
	if err := os.Chmod(path, 0400); err != nil {
		t.Fatal(err)
	}
	if err := ClearPriorWorld(p.Dir); err != nil {
		t.Fatal(err)
	}
	if err := ClearPriorWorld(p.Dir); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadPriorWorld(p.Dir); !os.IsNotExist(err) {
		t.Fatalf("prior world not cleared: %v", err)
	}
}

func TestLeaseSleepBeyond240hPreservesDeadline(t *testing.T) {
	c := testClock{wall: time.Unix(1700000000, 0)}
	l := NewOnlineLease(c.now, nil)
	l.Connect()
	c.step(l, 5*time.Second, 5*time.Second)
	beforeSleep := l.LastOnlineAt
	if l.OnlineSeconds != 5 {
		t.Fatalf("expected 5s online, got %v", l.OnlineSeconds)
	}
	// Simulate 241h OS sleep while connection is open: Tick must NOT accrue online
	// seconds AND must NOT overwrite LastOnlineAt before 240h settlement runs.
	c.step(l, OfflineLife+time.Hour, time.Second)
	if !l.Expired {
		t.Fatal("expected Expired=true after 241h sleep")
	}
	if l.OnlineSeconds != 5 {
		t.Fatalf("241h sleep accrued online seconds: %v", l.OnlineSeconds)
	}
	if l.LastOnlineAt != beforeSleep {
		t.Fatalf("241h sleep overwrote LastOnlineAt: got %d want %d", l.LastOnlineAt, beforeSleep)
	}
	if !IsExpired(time.UnixMilli(l.LastOnlineAt), c.wall) {
		t.Fatal("IsExpired returned false after 241h sleep")
	}
	// Even if wall clock steps backwards before settlement, Expired stays latched until ResetDeadline.
	c.step(l, -2*time.Hour, time.Second)
	if !l.Expired || l.LastOnlineAt != beforeSleep || l.OnlineSeconds != 5 {
		t.Fatalf("backward clock erased expired state: expired=%v last=%d online=%v", l.Expired, l.LastOnlineAt, l.OnlineSeconds)
	}
	// A reconnect before settlement also preserves the expired deadline until ResetDeadline.
	l.Connect()
	if !l.Expired || l.LastOnlineAt != beforeSleep {
		t.Fatalf("Connect erased expired deadline: expired=%v last=%d", l.Expired, l.LastOnlineAt)
	}
	l.ResetDeadline(c.wall, c.mono)
	if l.Expired || l.LastOnlineAt != c.wall.UnixMilli() {
		t.Fatalf("ResetDeadline failed: expired=%v last=%d", l.Expired, l.LastOnlineAt)
	}
}
