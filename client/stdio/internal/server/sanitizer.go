package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
)

// sanitizingWriter normalizes the JSON-RPC error responses the Go SDK emits
// so the wire format matches the Python reference server.
//
// The Go SDK has two error shapes the reference does not produce:
//
//  1. Plain (non-protocol) errors are serialized as {"code":0,...} with the
//     full Go error text, which leaks internal implementation detail and is
//     not a valid JSON-RPC error code. The reference reports parameter
//     validation failures as {"code":-32602,"message":"Invalid request
//     parameters","data":""}, drops responses for methods rejected during
//     session initialization, and never exposes internal text.
//  2. Method-not-found errors use the message 'method not found: <method>'
//     instead of the reference "Method not found" with the method name in
//     the data field.
//
// Every other line (successful results, notifications, standard errors)
// passes through byte-identical.
type sanitizingWriter struct {
	w   io.Writer
	buf []byte
}

// newSanitizingWriter wraps w with error-response normalization.
func newSanitizingWriter(w io.Writer) *sanitizingWriter {
	return &sanitizingWriter{w: w}
}

var (
	reMethodNotFound = regexp.MustCompile(`^method not found: "(.*)"$`)
	reUnmarshal      = regexp.MustCompile(`^handling '[^']*': unmarshaling`)
	reInitPhase      = regexp.MustCompile(`^method "[^"]*" is invalid during session initialization`)
)

// Write implements io.Writer. Lines are processed once their newline
// arrives, so partial writes are reassembled before normalization.
func (s *sanitizingWriter) Write(p []byte) (int, error) {
	s.buf = append(s.buf, p...)
	for {
		i := bytes.IndexByte(s.buf, '\n')
		if i < 0 {
			break
		}
		line := s.buf[:i]
		s.buf = append(s.buf[i+1:], s.buf[:0]...)
		out, keep := normalizeOutboundLine(line)
		if !keep {
			continue // reference drops this response entirely
		}
		if _, err := s.w.Write(out); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

// Close flushes an incomplete trailing line verbatim. It never closes the
// underlying writer: stdout must stay valid until process exit.
func (s *sanitizingWriter) Close() error {
	if len(s.buf) == 0 {
		return nil
	}
	_, err := s.w.Write(s.buf)
	s.buf = nil
	return err
}

type outboundErr struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// normalizeOutboundLine rewrites one outbound NDJSON line (without its
// newline). It returns the line to write, newline included, and whether to
// write it at all.
func normalizeOutboundLine(line []byte) ([]byte, bool) {
	var env struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Error  *outboundErr    `json:"error"`
	}
	if err := json.Unmarshal(line, &env); err != nil || env.Method != "" || env.Error == nil {
		return passthroughLine(line)
	}
	switch env.Error.Code {
	case -32601:
		if m := reMethodNotFound.FindStringSubmatch(env.Error.Message); m != nil {
			data, err := json.Marshal(m[1])
			if err == nil {
				return errorLine(env.ID, -32601, "Method not found", data)
			}
		}
		return passthroughLine(line)
	case 0:
		switch {
		case reUnmarshal.MatchString(env.Error.Message):
			return errorLine(env.ID, -32602, "Invalid request parameters", json.RawMessage(`""`))
		case reInitPhase.MatchString(env.Error.Message):
			return nil, false
		default:
			return errorLine(env.ID, -32603, "Internal error", nil)
		}
	default:
		return passthroughLine(line)
	}
}

// errorLine renders an error response in the reference byte layout:
// {"jsonrpc":"2.0","id":<id>,"error":{"code":N,"message":"M"[,"data":D]}}
func errorLine(id json.RawMessage, code int, message string, data json.RawMessage) ([]byte, bool) {
	var b bytes.Buffer
	b.WriteString(`{"jsonrpc":"2.0","id":`)
	if len(id) == 0 {
		b.WriteString("null")
	} else {
		b.Write(id)
	}
	fmt.Fprintf(&b, `,"error":{"code":%d,"message":"%s"`, code, message)
	if data != nil {
		b.WriteString(`,"data":`)
		b.Write(data)
	}
	b.WriteString("}}")
	return append(b.Bytes(), '\n'), true
}

func passthroughLine(line []byte) ([]byte, bool) {
	return append(append([]byte{}, line...), '\n'), true
}
