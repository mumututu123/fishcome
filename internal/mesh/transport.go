package mesh

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	UpgradeProtocol  = "fishcome-p2p/1"
	sendQueueSize    = 32
	writeTimeout     = 2 * time.Second
	handshakeTimeout = 3 * time.Second
)

// Conn has one reader and one asynchronous writer. Callers must not mutate
// a payload after handing it to TrySend.
type Conn struct {
	raw            net.Conn
	reader         io.Reader
	out            chan Frame
	done           chan struct{}
	writerDone     chan struct{}
	closeOnce      sync.Once
	sent, received atomic.Uint64
}

type countedReader struct {
	io.Reader
	count *atomic.Uint64
}

func (r countedReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	r.count.Add(uint64(n))
	return n, err
}

type countedWriter struct {
	io.Writer
	count *atomic.Uint64
}

func (w countedWriter) Write(p []byte) (int, error) {
	n, err := w.Writer.Write(p)
	w.count.Add(uint64(n))
	return n, err
}

func NewConn(raw net.Conn) *Conn {
	return newConn(raw, raw)
}

func newConn(raw net.Conn, reader io.Reader) *Conn {
	c := &Conn{raw: raw, out: make(chan Frame, sendQueueSize), done: make(chan struct{}), writerDone: make(chan struct{})}
	c.reader = countedReader{reader, &c.received}
	go c.writeLoop()
	return c
}

func (c *Conn) writeLoop() {
	defer close(c.writerDone)
	defer c.Close()
	w := bufio.NewWriterSize(countedWriter{c.raw, &c.sent}, 16*1024)
	for {
		select {
		case <-c.done:
			return
		case f := <-c.out:
			if err := c.raw.SetWriteDeadline(time.Now().Add(writeTimeout)); err != nil {
				return
			}
			if err := WriteFrame(w, f); err != nil {
				return
			}
			if err := w.Flush(); err != nil {
				return
			}
		}
	}
}

// TrySend returns false if the peer has closed or its bounded queue is full.
func (c *Conn) TrySend(f Frame) bool {
	if len(f.Payload) > MaxFrameSize-1 {
		return false
	}
	select {
	case <-c.done:
		return false
	default:
	}
	select {
	case c.out <- f:
		return true
	case <-c.done:
		return false
	default:
		return false
	}
}

func (c *Conn) Read() (Frame, error) {
	f, err := ReadFrame(c.reader)
	if err != nil {
		c.Close()
	}
	return f, err
}

func (c *Conn) Close() error {
	var err error
	c.closeOnce.Do(func() {
		close(c.done)
		err = c.raw.Close()
	})
	return err
}

func (c *Conn) Done() <-chan struct{} { return c.done }
func (c *Conn) Wait()                 { <-c.writerDone }

// Bytes reports framed wire bytes (including headers, excluding HTTP upgrade).
func (c *Conn) Bytes() (sent, received uint64) {
	return c.sent.Load(), c.received.Load()
}

func hasToken(values []string, token string) bool {
	for _, value := range values {
		for _, part := range strings.Split(value, ",") {
			if strings.EqualFold(strings.TrimSpace(part), token) {
				return true
			}
		}
	}
	return false
}

func isUpgrade(h http.Header) bool {
	return hasToken(h.Values("Connection"), "Upgrade") &&
		hasToken(h.Values("Upgrade"), UpgradeProtocol)
}

func ServeUpgrade(w http.ResponseWriter, r *http.Request) (*Conn, error) {
	if r.Method != http.MethodGet || !isUpgrade(r.Header) {
		http.Error(w, "expected mesh upgrade", http.StatusBadRequest)
		return nil, errors.New("mesh: invalid upgrade request")
	}
	h, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "upgrade unsupported", http.StatusInternalServerError)
		return nil, errors.New("mesh: response writer cannot hijack")
	}
	raw, rw, err := h.Hijack()
	if err != nil {
		return nil, err
	}
	if err = raw.SetDeadline(time.Now().Add(handshakeTimeout)); err == nil {
		_, err = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: " + UpgradeProtocol + "\r\n\r\n")
	}
	if err == nil {
		err = rw.Flush()
	}
	if err == nil {
		err = raw.SetDeadline(time.Time{})
	}
	if err != nil {
		raw.Close()
		return nil, err
	}
	return newConn(raw, rw.Reader), nil
}

func DialUpgrade(ctx context.Context, addr string) (*Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()
	hostPort, rawQuery, hasQuery := strings.Cut(addr, "?")
	raw, err := (&net.Dialer{}).DialContext(ctx, "tcp", hostPort)
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			raw.Close()
		}
	}()
	stop := context.AfterFunc(ctx, func() { raw.Close() })
	defer stop()
	deadline, _ := ctx.Deadline()
	if err := raw.SetDeadline(deadline); err != nil {
		return nil, err
	}
	targetURL := "http://" + hostPort + "/p2p"
	if hasQuery && rawQuery != "" {
		targetURL += "?" + rawQuery
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", UpgradeProtocol)
	if err := req.Write(raw); err != nil {
		return nil, err
	}
	reader := bufio.NewReader(raw)
	resp, err := http.ReadResponse(reader, req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusSwitchingProtocols || !isUpgrade(resp.Header) {
		return nil, fmt.Errorf("mesh: rejected upgrade: %s", resp.Status)
	}
	if !stop() {
		return nil, ctx.Err()
	}
	if err := raw.SetDeadline(time.Time{}); err != nil {
		return nil, err
	}
	ok = true
	return newConn(raw, reader), nil
}

// Transport routes mesh upgrade requests to OnConnect and ordinary HTTP
// requests to fallback. OnConnect owns each successfully upgraded connection.
type Transport struct {
	OnConnect func(*Conn)
}

func (t Transport) Handler(fallback http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !hasToken(r.Header.Values("Upgrade"), UpgradeProtocol) {
			fallback.ServeHTTP(w, r)
			return
		}
		c, err := ServeUpgrade(w, r)
		if err != nil {
			return
		}
		if t.OnConnect == nil {
			c.Close()
			return
		}
		t.OnConnect(c)
	})
}
