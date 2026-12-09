package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"
	"time"

	"fishcome/internal/mesh"
)

func TestInvitesPublishOnlyUsableAddresses(t *testing.T) {
	publicDefault := net.ParseIP("198.51.100.10")
	lan := net.ParseIP("192.168.1.10")
	vpn := net.ParseIP("100.64.1.10")
	got := inviteEndpoints(39241, []net.IP{publicDefault, lan, vpn, lan})
	want := []string{"http://192.168.1.10:39241", "http://100.64.1.10:39241"}
	if !slices.Equal(got, want) {
		t.Fatalf("usable LAN endpoints = %v, want %v", got, want)
	}
	got = inviteEndpoints(39241, []net.IP{publicDefault, nil})
	if !slices.Equal(got, []string{"http://127.0.0.1:39241"}) {
		t.Fatalf("without a usable LAN address, endpoints = %v, want loopback", got)
	}
}

func TestInviteExcludesAPIPA(t *testing.T) {
	got := inviteEndpoints(39241, []net.IP{net.ParseIP("169.254.1.2"), net.ParseIP("192.168.1.4"), net.ParseIP("100.64.1.2")})
	want := []string{"http://192.168.1.4:39241", "http://100.64.1.2:39241"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestInviteVirtualAdapters(t *testing.T) {
	for _, name := range []string{"vEthernet (WSL)", "docker0", "Hyper-V Virtual Ethernet Adapter", "br-1234", "vmnet8", "podman0", "virbr0", "vboxnet0", "VirtualBox Host-Only Network", "cni0", "flannel.1", "kube0", "Default Switch"} {
		if !isVirtualInterface(name) {
			t.Errorf("not filtered: %s", name)
		}
	}
	for _, name := range []string{"Ethernet", "Wi-Fi", "en0", "eth0"} {
		if isVirtualInterface(name) {
			t.Errorf("filtered physical: %s", name)
		}
	}
}

func TestInviteRefreshMetaAndInvite(t *testing.T) {
	urls := []string{"http://192.168.1.4:39241"}
	app := &launcher{cfg: config{port: 39241}, discoverURLs: func(config) []string { return urls }}
	fetch := func(path string) string {
		t.Helper()
		r := httptest.NewRequest("GET", "http://localhost:39241"+path, nil)
		r.RemoteAddr = "127.0.0.1:1234"
		w := httptest.NewRecorder()
		app.ServeHTTP(w, r)
		var obj map[string]any
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &obj) != nil {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		key := "invite"
		if path == "/local/meta" {
			key = "url"
		}
		address, err := decodeInvite(obj[key].(string))
		if err != nil {
			t.Fatal(err)
		}
		return address
	}
	if got := fetch("/local/meta"); got != urls[0] {
		t.Fatal(got)
	}
	urls = []string{"http://10.0.0.2:39241"}
	// Expire the discovery cache without a wall-clock sleep. The next
	// request, not an explicit refresh call, must pick up the new NIC.
	app.urlsAt = time.Now().Add(-3 * time.Second)
	for _, path := range []string{"/local/meta", "/invite"} {
		if got := fetch(path); got != urls[0] {
			t.Fatal(got)
		}
	}
}

func TestLauncherInviteMeshUpgradeCoexists(t *testing.T) {
	app, srv := setupDownloadTestLauncher(t, 64*1024)
	received := make(chan mesh.Frame, 1)
	app.onMeshConnect = func(c *mesh.Conn) {
		t.Cleanup(func() { c.Close(); c.Wait() })
		go func() {
			f, err := c.Read()
			if err == nil {
				received <- f
				c.TrySend(mesh.Frame{Kind: mesh.KindAck, Payload: []byte("pong")})
			}
		}()
	}
	code, err := encodeInvite(srv.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	endpoint, err := decodeInvite(code)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	conn, err := mesh.DialUpgrade(ctx, u.Host)
	if err != nil {
		t.Fatalf("mesh.DialUpgrade failed: %v", err)
	}
	defer func() { conn.Close(); conn.Wait() }()
	if !conn.TrySend(mesh.Frame{Kind: mesh.KindPing, Payload: []byte("hello")}) {
		t.Fatal("failed to send ping")
	}
	got := <-received
	if got.Kind != mesh.KindPing || string(got.Payload) != "hello" {
		t.Fatalf("unexpected server frame: %+v", got)
	}
	ack, err := conn.Read()
	if err != nil || ack.Kind != mesh.KindAck || string(ack.Payload) != "pong" {
		t.Fatalf("unexpected client ack: %+v %v", ack, err)
	}
	// Verify /status and /download.zip continue working cleanly alongside the active binary connection.
	for _, path := range []string{"/status", "/download.zip"} {
		resp, err := srv.Client().Get(srv.URL + path)
		if err != nil {
			t.Fatalf("GET %s failed: %v", path, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200", path, resp.StatusCode)
		}
	}
}
