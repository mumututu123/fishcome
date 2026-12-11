package profile

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"fishcome/internal/mesh"
	"fishcome/internal/sim"
)

func TestOnlineRuntimeRetriesUnavailableKnownPeer(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	manager := NewManager(t.TempDir())
	peer := openRegressionRuntime(t, manager, "peer", now)
	rejected := make(chan struct{}, 1)
	var available atomic.Bool
	transport := mesh.Transport{OnConnect: func(conn *mesh.Conn) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = peer.AttachPeer(ctx, conn)
	}}
	upgrade := transport.Handler(http.NotFoundHandler())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !available.Load() {
			select {
			case rejected <- struct{}{}:
			default:
			}
			http.Error(w, "peer is restarting", http.StatusServiceUnavailable)
			return
		}
		upgrade.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	peer.EnableMesh(server.Listener.Addr().String())
	peer.Node.SetOnline(true)
	invite, err := sim.EncodeInvite(server.URL, peer.Identity.Actor)
	if err != nil {
		t.Fatal(err)
	}
	// Start with a persisted invitation and no transient discovery candidates.
	saved := openRegressionRuntime(t, manager, "local", now)
	saved.known = []string{invite}
	if err := saved.checkpoint(); err != nil {
		t.Fatal(err)
	}
	closeRegressionRuntime(t, saved)
	local := openRegressionRuntime(t, manager, "local", now)
	local.EnableMesh("")
	if err := local.Advance(now, true, 0); err != nil {
		t.Fatal(err)
	}
	select {
	case <-rejected:
	case <-time.After(5 * time.Second):
		t.Fatal("the saved invitation was never dialed")
	}
	local.reconnectWG.Wait()
	if local.Node.Degree() != 0 {
		t.Fatal("the unavailable peer was reported as connected")
	}
	const body = "sent while the known peer was restarting"
	if err := local.SubmitChat(body, "local"); err != nil {
		t.Fatal(err)
	}
	available.Store(true)
	if err := local.Advance(now.Add(mesh.LeaseTTL+time.Millisecond), true, 0); err != nil {
		t.Fatal(err)
	}
	waitRegressionMesh(t, func() bool {
		if local.Node.Degree() == 0 || peer.Node.Degree() == 0 {
			return false
		}
		peer.mu.Lock()
		defer peer.mu.Unlock()
		for _, chat := range peer.World.Chats {
			if chat.Body.Text == body {
				return true
			}
		}
		return false
	})
}
