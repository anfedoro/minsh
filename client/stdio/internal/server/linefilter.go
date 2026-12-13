package server

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
)

// defaultMaxMCPLine bounds the size of a single stdio line accepted by the
// transport. The Python reference has no documented line limit; the Go
// transport bounds memory usage against hostile or buggy clients. Overlong
// lines are dropped like any other malformed line, and the session
// continues.
const defaultMaxMCPLine = 64 << 20 // 64 MiB

// lineFilterReader passes well-formed JSON-RPC 2.0 messages to the MCP SDK,
// including client responses to approval elicitation requests.
//
// The Python reference server silently ignores malformed stdio lines and
// keeps the session alive, while the Go SDK treats malformed input as a
// fatal session error. To preserve the reference behavior, the filter drops
// lines that are:
//
//   - empty or whitespace-only,
//   - not exactly one JSON object,
//   - missing a "jsonrpc" field with the string value "2.0",
//   - neither a request/notification nor a response to a server request,
//   - carrying "params" that is present but neither null nor an object,
//   - longer than maxLine.
//
// Surrounding whitespace is trimmed before a line is forwarded: the Python
// json.loads accepts it, while the Go stream decoder rejects any trailing
// data after the JSON value.
type lineFilterReader struct {
	br      *bufio.Reader
	maxLine int
	pending []byte // accepted line bytes not yet returned to Read
}

// newLineFilterReader wraps r with the stdio line filter.
func newLineFilterReader(r io.Reader) *lineFilterReader {
	return &lineFilterReader{
		br:      bufio.NewReaderSize(r, 1<<20),
		maxLine: defaultMaxMCPLine,
	}
}

// Read implements io.Reader.
func (f *lineFilterReader) Read(p []byte) (int, error) {
	for len(f.pending) == 0 {
		line, err := f.nextValidLine()
		if err != nil {
			return 0, err
		}
		f.pending = line
	}
	n := copy(p, f.pending)
	f.pending = f.pending[n:]
	return n, nil
}

// nextValidLine returns the next line the SDK can safely consume, with a
// trailing newline, or (nil, io.EOF) at end of stream.
func (f *lineFilterReader) nextValidLine() ([]byte, error) {
	for {
		line, err := f.readLine()
		if len(line) > 0 && isValidMCPLine(line) {
			return append(bytes.TrimSpace(line), '\n'), nil
		}
		if err != nil {
			return nil, err
		}
	}
}

// readLine returns one line, including the newline when present. Lines
// longer than maxLine are drained and discarded so that later lines keep
// their framing.
func (f *lineFilterReader) readLine() ([]byte, error) {
	var line []byte
	dropping := false
	for {
		chunk, err := f.br.ReadSlice('\n')
		if !dropping {
			line = append(line, chunk...)
			if len(line) > f.maxLine {
				dropping = true
				line = nil
			}
		}
		switch err {
		case nil:
			return line, nil // chunk ends with '\n'
		case bufio.ErrBufferFull:
			// Keep draining a rejected line; never accept its trailing suffix.
		default:
			if len(line) == 0 {
				return nil, err
			}
			return line, nil // final line without newline
		}
	}
}

// isValidMCPLine reports whether b is one JSON-RPC 2.0 message, including
// responses to server-initiated requests on older protocol versions.
func isValidMCPLine(b []byte) bool {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || b[0] != '{' {
		return false
	}
	// The whole line must be exactly one JSON value: the Go stream decoder
	// rejects trailing data after a value, and the Python json.loads rejects
	// concatenated values the same way.
	dec := json.NewDecoder(bytes.NewReader(b))
	var raw json.RawMessage
	if err := dec.Decode(&raw); err != nil {
		return false
	}
	rest, err := io.ReadAll(dec.Buffered())
	if err != nil || len(bytes.TrimSpace(rest)) > 0 {
		return false
	}
	var env struct {
		JSONRPC *string         `json:"jsonrpc"`
		Method  *string         `json:"method"`
		Params  json.RawMessage `json:"params"`
		ID      json.RawMessage `json:"id"`
		Result  json.RawMessage `json:"result"`
		Error   json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return false
	}
	if env.JSONRPC == nil || *env.JSONRPC != "2.0" {
		return false
	}
	if env.Method == nil {
		return len(env.ID) > 0 && string(env.ID) != "null" &&
			((env.Result != nil) != (env.Error != nil))
	}
	if env.Params != nil {
		p := bytes.TrimSpace(env.Params)
		if string(p) != "null" && (len(p) == 0 || p[0] != '{') {
			return false
		}
	}
	return true
}
