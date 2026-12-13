package tunnel

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestWebSocketDialHandshakeAndRoundTrip(t *testing.T) {
	server := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/tunnels/t-1/ws" || r.Header.Get("Authorization") != "Bearer secret" {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		h, ok := w.(http.Hijacker)
		if !ok {
			t.Error("server does not support hijacking")
			return
		}
		conn, rw, err := h.Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		key := r.Header.Get("Sec-WebSocket-Key")
		accept := base64.StdEncoding.EncodeToString(sha1Sum(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
		fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", accept)
		if err := rw.Flush(); err != nil {
			t.Error(err)
			return
		}
		br := bufio.NewReader(conn)
		opcode, payload, err := readTestFrame(br)
		if err != nil {
			t.Error(err)
			return
		}
		if opcode != 1 || string(payload) != "hello" {
			t.Errorf("received opcode=%d payload=%q", opcode, payload)
		}
		_, _ = conn.Write([]byte{0x81, 5, 'w', 'o', 'r', 'l', 'd'})
	}))
	defer server.Close()

	d := NewWebSocketDialer(server.URL, "t-1", "secret")
	conn, err := d.Dial(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.Write(context.Background(), []byte("hello")); err != nil {
		t.Fatal(err)
	}
	payload, err := conn.Read(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if string(payload) != "world" {
		t.Fatalf("payload=%q", payload)
	}
}

func TestWebSocketDialerReturnsHTTPStatusError(t *testing.T) {
	for _, status := range []int{401, 403, 404} {
		s := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
		d := NewWebSocketDialer(s.URL, "t-1", "secret")
		_, err := d.Dial(context.Background())
		s.Close()
		var statusErr HTTPStatusError
		if err == nil || !errors.As(err, &statusErr) || statusErr.StatusCode() != status {
			t.Fatalf("status=%d err=%v", status, err)
		}
	}
}

func TestWebSocketReadWithoutDeadlineWaitsForFrame(t *testing.T) {
	server, client := net.Pipe()
	deadlines := make(chan time.Time, 2)
	conn := &deadlineConn{Conn: client, readDeadlines: deadlines}
	w := &websocketConn{conn: conn, reader: bufio.NewReader(conn)}
	readDone := make(chan struct {
		payload []byte
		err     error
	}, 1)
	go func() {
		payload, err := w.Read(context.Background())
		readDone <- struct {
			payload []byte
			err     error
		}{payload: payload, err: err}
	}()

	if deadline := receiveDeadline(t, deadlines); !deadline.IsZero() {
		t.Fatalf("background read deadline = %v, want no deadline", deadline)
	}
	select {
	case result := <-readDone:
		t.Fatalf("read returned before a frame: payload=%q err=%v", result.payload, result.err)
	case <-time.After(time.Millisecond):
	}
	_, _ = server.Write([]byte{0x81, 1, 'x'})
	result := receiveRead(t, readDone)
	if result.err != nil || string(result.payload) != "x" {
		t.Fatalf("read result payload=%q err=%v", result.payload, result.err)
	}
	_ = server.Close()
}

func TestWebSocketReadCancellationInterruptsIdleRead(t *testing.T) {
	server, client := net.Pipe()
	deadlines := make(chan time.Time, 2)
	conn := &deadlineConn{Conn: client, readDeadlines: deadlines}
	w := &websocketConn{conn: conn, reader: bufio.NewReader(conn)}
	ctx, cancel := context.WithCancel(context.Background())
	readDone := make(chan error, 1)
	go func() {
		_, err := w.Read(ctx)
		readDone <- err
	}()

	if deadline := receiveDeadline(t, deadlines); !deadline.IsZero() {
		t.Fatalf("background read deadline = %v, want no deadline", deadline)
	}
	cancel()
	if deadline := receiveDeadline(t, deadlines); deadline.IsZero() {
		t.Fatal("cancellation did not interrupt the read")
	}
	if err := receiveError(t, readDone); !errors.Is(err, context.Canceled) {
		t.Fatalf("read error = %v, want context cancellation", err)
	}
	_ = server.Close()
}

func TestWebSocketRejectsInvalidUTF8AndClosePayloads(t *testing.T) {
	for name, frame := range map[string][]byte{
		"text":        {0x81, 1, 0xff},
		"close-short": {0x88, 1, 0x03},
		"close-code":  {0x88, 2, 0x03, 0xed}, // 1005 is reserved
		"close-text":  {0x88, 3, 0x03, 0xe8, 0xff},
	} {
		t.Run(name, func(t *testing.T) {
			conn := &websocketConn{reader: bufio.NewReader(bytes.NewReader(frame)), conn: &nopNetConn{}}
			_, err := conn.Read(context.Background())
			if err == nil {
				t.Fatal("Read accepted malformed websocket payload")
			}
		})
	}
}

func TestWebSocketRejectsNonMinimalPayloadLength(t *testing.T) {
	for _, frame := range [][]byte{
		{0x82, 126, 0, 1, 0},
		{0x82, 127, 0, 0, 0, 0, 0, 0, 0, 1, 0},
	} {
		conn := &websocketConn{reader: bufio.NewReader(bytes.NewReader(frame)), conn: &nopNetConn{}}
		if _, err := conn.Read(context.Background()); err == nil {
			t.Fatal("Read accepted non-minimal websocket length")
		}
	}
}

type nopNetConn struct{}

func (*nopNetConn) Read([]byte) (int, error)         { return 0, io.EOF }
func (*nopNetConn) Write([]byte) (int, error)        { return 0, nil }
func (*nopNetConn) Close() error                     { return nil }
func (*nopNetConn) LocalAddr() net.Addr              { return nopAddr{} }
func (*nopNetConn) RemoteAddr() net.Addr             { return nopAddr{} }
func (*nopNetConn) SetDeadline(time.Time) error      { return nil }
func (*nopNetConn) SetReadDeadline(time.Time) error  { return nil }
func (*nopNetConn) SetWriteDeadline(time.Time) error { return nil }

type nopAddr struct{}

func (nopAddr) Network() string { return "nop" }
func (nopAddr) String() string  { return "nop" }

type deadlineConn struct {
	net.Conn
	readDeadlines chan<- time.Time
}

func (c *deadlineConn) SetReadDeadline(deadline time.Time) error {
	c.readDeadlines <- deadline
	return c.Conn.SetReadDeadline(deadline)
}

func receiveDeadline(t *testing.T, deadlines <-chan time.Time) time.Time {
	t.Helper()
	select {
	case deadline := <-deadlines:
		return deadline
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for read deadline")
		return time.Time{}
	}
}

func receiveRead(t *testing.T, results <-chan struct {
	payload []byte
	err     error
}) struct {
	payload []byte
	err     error
} {
	t.Helper()
	select {
	case result := <-results:
		return result
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for websocket read")
		return struct {
			payload []byte
			err     error
		}{}
	}
}

func receiveError(t *testing.T, results <-chan error) error {
	t.Helper()
	select {
	case err := <-results:
		return err
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for canceled websocket read")
		return nil
	}
}

func newTestServer(t *testing.T, handler http.Handler) *httptest.Server {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Skipf("loopback-dependent websocket test skipped: %v", err)
	}
	server := httptest.NewUnstartedServer(handler)
	server.Listener = listener
	server.Start()
	return server
}

func readTestFrame(r *bufio.Reader) (byte, []byte, error) {
	var h [2]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return 0, nil, err
	}
	n := int(h[1] & 0x7f)
	if n == 126 {
		return 0, nil, fmt.Errorf("unexpected extended test frame")
	}
	mask := make([]byte, 4)
	if _, err := io.ReadFull(r, mask); err != nil {
		return 0, nil, err
	}
	p := make([]byte, n)
	if _, err := io.ReadFull(r, p); err != nil {
		return 0, nil, err
	}
	for i := range p {
		p[i] ^= mask[i&3]
	}
	return h[0] & 0xf, p, nil
}

func sha1Sum(value string) []byte {
	h := sha1.New()
	_, _ = io.WriteString(h, value)
	return h.Sum(nil)
}
