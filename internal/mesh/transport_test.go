package mesh

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestTransportFrameWireFormat(t *testing.T) {
	var wire bytes.Buffer
	want := Frame{Kind: KindDelta, Payload: []byte{0, 1, 255}}
	if err := WriteFrame(&wire, want); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(wire.Bytes(), []byte{0, 0, 0, 4, byte(KindDelta), 0, 1, 255}) {
		t.Fatalf("invalid wire format: %x", wire.Bytes())
	}
	got, err := ReadFrame(&wire)
	if err != nil || got.Kind != want.Kind || !bytes.Equal(got.Payload, want.Payload) {
		t.Fatalf("round trip: %+v, %v", got, err)
	}
	for _, size := range []uint32{0, MaxFrameSize + 1} {
		var header [4]byte
		binary.BigEndian.PutUint32(header[:], size)
		if _, err := ReadFrame(bytes.NewReader(header[:])); err == nil {
			t.Fatalf("accepted invalid size %d", size)
		}
	}
	if err := WriteFrame(io.Discard, Frame{Kind: KindDelta, Payload: make([]byte, MaxFrameSize)}); err == nil {
		t.Fatal("accepted oversized outbound frame")
	}
}

func TestTransportUpgradeCoexists(t *testing.T) {
	incoming := make(chan *Conn, 1)
	transport := Transport{OnConnect: func(c *Conn) { incoming <- c }}
	mux := http.NewServeMux()
	mux.HandleFunc("/status", func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "ready") })
	mux.HandleFunc("/download.zip", func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "zip data") })
	server := httptest.NewServer(transport.Handler(mux))
	defer server.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	client, err := DialUpgrade(ctx, strings.TrimPrefix(server.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { client.Close(); client.Wait() }()
	var peer *Conn
	select {
	case peer = <-incoming:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	defer func() { peer.Close(); peer.Wait() }()

	for _, pair := range [][2]*Conn{{client, peer}, {peer, client}} {
		if !pair[0].TrySend(Frame{Kind: KindPing, Payload: []byte("ping")}) {
			t.Fatal("send rejected")
		}
		got, err := pair[1].Read()
		if err != nil || got.Kind != KindPing || string(got.Payload) != "ping" {
			t.Fatalf("invalid ping: %+v, %v", got, err)
		}
	}
	eventually(t, time.Second, func() bool {
		cs, cr := client.Bytes()
		ps, pr := peer.Bytes()
		return cs == 9 && cr == 9 && ps == 9 && pr == 9
	})
	for path, want := range map[string]string{"/status": "ready", "/download.zip": "zip data"} {
		resp, err := http.Get(server.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		content, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != 200 || string(content) != want {
			t.Fatalf("%s: %d %q %v", path, resp.StatusCode, content, err)
		}
	}
}

func TestTransportSlowPeerDoesNotBlockFastPeer(t *testing.T) {
	a, b := net.Pipe()
	slow := NewConn(a)
	defer func() { slow.Close(); slow.Wait() }()
	defer b.Close()
	c, d := net.Pipe()
	fast, receiver := NewConn(c), NewConn(d)
	defer func() { fast.Close(); fast.Wait() }()
	defer func() { receiver.Close(); receiver.Wait() }()
	payload := []byte("delta")
	dropped := false
	start := time.Now()
	for i := 0; i < 1000; i++ {
		if !slow.TrySend(Frame{Kind: KindDelta, Payload: payload}) {
			dropped = true
			break
		}
	}
	if !dropped {
		t.Fatal("slow peer queue is unbounded")
	}
	if !fast.TrySend(Frame{Kind: KindDelta, Payload: payload}) {
		t.Fatal("fast peer rejected send")
	}
	_ = d.SetReadDeadline(time.Now().Add(time.Second))
	got, err := receiver.Read()
	if err != nil || string(got.Payload) != "delta" {
		t.Fatalf("fast peer stalled: %v", err)
	}
	if time.Since(start) > 250*time.Millisecond {
		t.Fatal("slow peer blocked fast peer")
	}
}

func TestTransportPreservesBytesBufferedDuringUpgrade(t *testing.T) {
	incoming := make(chan *Conn, 1)
	server := httptest.NewServer(Transport{OnConnect: func(c *Conn) { incoming <- c }}.Handler(http.NotFoundHandler()))
	defer server.Close()
	raw, err := net.Dial("tcp", strings.TrimPrefix(server.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	_ = raw.SetDeadline(time.Now().Add(time.Second))
	var request bytes.Buffer
	request.WriteString("GET /p2p HTTP/1.1\r\nHost: localhost\r\nConnection: keep-alive, UpGrAdE\r\nUpgrade: fishcome-p2p/1\r\n\r\n")
	if err := WriteFrame(&request, Frame{Kind: KindPing, Payload: []byte("early")}); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Write(request.Bytes()); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(raw), nil)
	if err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("upgrade failed: %v", err)
	}
	var peer *Conn
	select {
	case peer = <-incoming:
	case <-time.After(time.Second):
		t.Fatal("upgrade handler did not return connection")
	}
	defer func() { peer.Close(); peer.Wait() }()
	_ = peer.raw.SetReadDeadline(time.Now().Add(time.Second))
	f, err := peer.Read()
	if err != nil || f.Kind != KindPing || string(f.Payload) != "early" {
		t.Fatalf("buffered frame lost: %+v %v", f, err)
	}
}

func TestTransportRejectsInvalidUpgradeHeaders(t *testing.T) {
	server := httptest.NewServer(Transport{}.Handler(http.NotFoundHandler()))
	defer server.Close()
	req, err := http.NewRequest(http.MethodGet, server.URL+"/p2p", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Upgrade", UpgradeProtocol)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("missing Connection: Upgrade returned %d", resp.StatusCode)
	}
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Connection", "Upgrade")
		w.Header().Set("Upgrade", "wrong/1")
		w.WriteHeader(http.StatusSwitchingProtocols)
	}))
	defer bad.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if c, err := DialUpgrade(ctx, strings.TrimPrefix(bad.URL, "http://")); err == nil {
		c.Close()
		c.Wait()
		t.Fatal("accepted wrong upgrade protocol")
	}
}
