package tunnel

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const maxWebSocketMessage = 16 << 20

// WebSocketCloseError preserves the peer's close code without logging its payload.
type WebSocketCloseError struct{ Code int }

func (e *WebSocketCloseError) Error() string {
	return fmt.Sprintf("websocket peer closed connection (code %d)", e.Code)
}

func (e *WebSocketCloseError) Unwrap() error { return io.EOF }

type websocketDialer struct {
	endpoint, tunnelID, token string
}

// NewWebSocketDialer creates the concrete RFC 6455 transport for one tunnel.
func NewWebSocketDialer(endpoint, tunnelID, token string) Dialer {
	return &websocketDialer{endpoint: endpoint, tunnelID: tunnelID, token: token}
}

func (d *websocketDialer) Dial(ctx context.Context) (Conn, error) {
	u, err := websocketURL(d.endpoint, d.tunnelID)
	if err != nil {
		return nil, err
	}
	host := u.Host
	if !strings.Contains(host, ":") {
		if u.Scheme == "wss" {
			host += ":443"
		} else {
			host += ":80"
		}
	}
	var raw net.Conn
	if u.Scheme == "wss" {
		raw, err = (&tls.Dialer{NetDialer: &net.Dialer{}, Config: &tls.Config{ServerName: u.Hostname(), MinVersion: tls.VersionTLS12}}).DialContext(ctx, "tcp", host)
	} else {
		raw, err = (&net.Dialer{}).DialContext(ctx, "tcp", host)
	}
	if err != nil {
		return nil, err
	}
	c := &websocketConn{conn: raw, reader: bufio.NewReader(raw)}
	if err := c.handshake(ctx, u, d.token); err != nil {
		raw.Close()
		return nil, err
	}
	return c, nil
}

func websocketURL(endpoint, tunnelID string) (*url.URL, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("invalid MINSH endpoint")
	}
	switch u.Scheme {
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	case "ws", "wss":
	default:
		return nil, fmt.Errorf("unsupported MINSH endpoint scheme %q", u.Scheme)
	}
	u.RawQuery = ""
	u.Fragment = ""
	u.Path = "/v1/tunnels/" + url.PathEscape(tunnelID) + "/ws"
	return u, nil
}

type websocketStatusError struct{ status int }

func (e *websocketStatusError) Error() string {
	return fmt.Sprintf("websocket handshake failed (HTTP %d)", e.status)
}
func (e *websocketStatusError) StatusCode() int { return e.status }

type websocketConn struct {
	conn           net.Conn
	reader         *bufio.Reader
	writeMu        sync.Mutex
	closeOnce      sync.Once
	closed         bool
	fragment       []byte
	fragmenting    bool
	fragmentOpcode byte
}

func (c *websocketConn) handshake(ctx context.Context, u *url.URL, token string) error {
	if strings.ContainsAny(token, "\r\n") {
		return errors.New("access token contains invalid header characters")
	}
	keyBytes := make([]byte, 16)
	if _, err := rand.Read(keyBytes); err != nil {
		return err
	}
	key := base64.StdEncoding.EncodeToString(keyBytes)
	if err := setDeadline(c.conn, ctx, true); err != nil {
		return err
	}
	request := "GET " + u.RequestURI() + " HTTP/1.1\r\nHost: " + u.Host + "\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: " + key + "\r\nSec-WebSocket-Version: 13\r\nAuthorization: Bearer " + token + "\r\n\r\n"
	if _, err := io.WriteString(c.conn, request); err != nil {
		return err
	}
	response, err := http.ReadResponse(c.reader, nil)
	if err != nil {
		return err
	}
	if response.StatusCode != http.StatusSwitchingProtocols {
		return &websocketStatusError{status: response.StatusCode}
	}
	if !strings.EqualFold(response.Header.Get("Upgrade"), "websocket") || !headerToken(response.Header.Get("Connection"), "upgrade") {
		return errors.New("invalid websocket upgrade response")
	}
	digest := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	expected := base64.StdEncoding.EncodeToString(digest[:])
	if response.Header.Get("Sec-WebSocket-Accept") != expected {
		return errors.New("invalid websocket accept key")
	}
	return nil
}

func headerToken(value, want string) bool {
	for _, item := range strings.Split(value, ",") {
		if strings.EqualFold(strings.TrimSpace(item), want) {
			return true
		}
	}
	return false
}

func (c *websocketConn) Read(ctx context.Context) ([]byte, error) {
	cancelDone := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(cancelDone)
		_ = c.conn.SetReadDeadline(time.Now())
	})
	defer func() {
		if !stop() {
			<-cancelDone
		}
	}()
	for {
		if err := setDeadline(c.conn, ctx, false); err != nil {
			return nil, err
		}
		opcode, fin, payload, err := c.readFrame()
		if err != nil {
			if isTimeout(err) && ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, err
		}
		switch opcode {
		case 0x1, 0x2:
			if c.fragmenting {
				return nil, errors.New("unexpected websocket data frame")
			}
			if fin {
				if opcode == 0x1 && !utf8.Valid(payload) {
					return nil, errors.New("invalid websocket text payload")
				}
				return payload, nil
			}
			c.fragment = append(c.fragment[:0], payload...)
			c.fragmenting = true
			c.fragmentOpcode = opcode
		case 0x0:
			if !c.fragmenting {
				return nil, errors.New("unexpected websocket continuation")
			}
			if len(c.fragment)+len(payload) > maxWebSocketMessage {
				return nil, errors.New("websocket message exceeds limit")
			}
			c.fragment = append(c.fragment, payload...)
			if fin {
				payload = c.fragment
				c.fragment = nil
				c.fragmenting = false
				if c.fragmentOpcode == 0x1 && !utf8.Valid(payload) {
					return nil, errors.New("invalid websocket text payload")
				}
				return payload, nil
			}
		case 0x8:
			if err := validateClosePayload(payload); err != nil {
				return nil, err
			}
			_ = c.writeFrame(context.Background(), 0x8, payload)
			code := 1005
			if len(payload) >= 2 {
				code = int(payload[0])<<8 | int(payload[1])
			}
			return nil, &WebSocketCloseError{Code: code}
		case 0x9:
			if err := c.writeFrame(ctx, 0xa, payload); err != nil {
				return nil, err
			}
		case 0xa:
		default:
			return nil, errors.New("unsupported websocket opcode")
		}
	}
}

func (c *websocketConn) Write(ctx context.Context, payload []byte) error {
	return c.writeFrame(ctx, 0x1, payload)
}
func (c *websocketConn) Ping(ctx context.Context) error { return c.writeFrame(ctx, 0x9, nil) }

func (c *websocketConn) writeFrame(ctx context.Context, opcode byte, payload []byte) error {
	if len(payload) > maxWebSocketMessage {
		return errors.New("websocket message exceeds limit")
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if err := setDeadline(c.conn, ctx, true); err != nil {
		return err
	}
	mask := make([]byte, 4)
	if _, err := rand.Read(mask); err != nil {
		return err
	}
	header := []byte{0x80 | opcode, 0x80}
	if len(payload) < 126 {
		header[1] |= byte(len(payload))
	} else if len(payload) <= 65535 {
		header[1] |= 126
		header = append(header, byte(len(payload)>>8), byte(len(payload)))
	} else {
		header[1] |= 127
		for shift := 56; shift >= 0; shift -= 8 {
			header = append(header, byte(uint64(len(payload))>>shift))
		}
	}
	header = append(header, mask...)
	frame := make([]byte, len(header)+len(payload))
	copy(frame, header)
	for i, b := range payload {
		frame[len(header)+i] = b ^ mask[i&3]
	}
	_, err := c.conn.Write(frame)
	return err
}

func (c *websocketConn) readFrame() (byte, bool, []byte, error) {
	var h [2]byte
	if _, err := io.ReadFull(c.reader, h[:]); err != nil {
		return 0, false, nil, err
	}
	if h[0]&0x70 != 0 {
		return 0, false, nil, errors.New("websocket reserved bits set")
	}
	fin := h[0]&0x80 != 0
	opcode := h[0] & 0xf
	masked := h[1]&0x80 != 0
	n := int64(h[1] & 0x7f)
	if masked {
		return 0, false, nil, errors.New("masked server websocket frame")
	}
	if n == 126 {
		var b [2]byte
		if _, err := io.ReadFull(c.reader, b[:]); err != nil {
			return 0, false, nil, err
		}
		n = int64(b[0])<<8 | int64(b[1])
		if n < 126 {
			return 0, false, nil, errors.New("non-minimal websocket length")
		}
	} else if n == 127 {
		var b [8]byte
		if _, err := io.ReadFull(c.reader, b[:]); err != nil {
			return 0, false, nil, err
		}
		if b[0]&0x80 != 0 {
			return 0, false, nil, errors.New("invalid websocket length")
		}
		for _, v := range b {
			n = n<<8 | int64(v)
		}
		if n < 65536 {
			return 0, false, nil, errors.New("non-minimal websocket length")
		}
	}
	if n > maxWebSocketMessage {
		return 0, false, nil, errors.New("websocket message exceeds limit")
	}
	if opcode >= 8 && (!fin || n > 125) {
		return 0, false, nil, errors.New("invalid websocket control frame")
	}
	if opcode != 0x0 && opcode != 0x1 && opcode != 0x2 && opcode != 0x8 && opcode != 0x9 && opcode != 0xa {
		return 0, false, nil, errors.New("unsupported websocket opcode")
	}
	payload := make([]byte, n)
	_, err := io.ReadFull(c.reader, payload)
	return opcode, fin, payload, err
}

func validateClosePayload(payload []byte) error {
	if len(payload) == 1 {
		return errors.New("invalid websocket close payload")
	}
	if len(payload) == 0 {
		return nil
	}
	code := int(payload[0])<<8 | int(payload[1])
	if (code < 1000 || code > 1003) && (code < 1007 || code > 1014) && (code < 3000 || code > 4999) {
		return errors.New("invalid websocket close code")
	}
	if !utf8.Valid(payload[2:]) {
		return errors.New("invalid websocket close reason")
	}
	return nil
}

func (c *websocketConn) Close() error {
	var err error
	c.closeOnce.Do(func() {
		c.closed = true
		err = c.writeFrame(context.Background(), 0x8, []byte{0x03, 0xe8})
		closeErr := c.conn.Close()
		if err == nil {
			err = closeErr
		}
	})
	return err
}

func setDeadline(conn net.Conn, ctx context.Context, write bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !write {
		if deadline, ok := ctx.Deadline(); ok {
			return conn.SetReadDeadline(deadline)
		}
		return conn.SetReadDeadline(time.Time{})
	}
	deadline := time.Now().Add(250 * time.Millisecond)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	return conn.SetWriteDeadline(deadline)
}
func isTimeout(err error) bool { var e net.Error; return errors.As(err, &e) && e.Timeout() }
