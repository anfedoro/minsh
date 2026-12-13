package server

import (
	"bufio"
	"errors"
	"io"
	"strings"
	"testing"
)

// readAllLines drains a lineFilterReader and returns the lines it forwarded
// (without trailing newlines).
func readAllLinesFrom(t *testing.T, f *lineFilterReader) []string {
	t.Helper()
	var out []string
	var buf [4096]byte
	for {
		n, err := f.Read(buf[:])
		if n > 0 {
			s := string(buf[:n])
			for {
				i := strings.IndexByte(s, '\n')
				if i < 0 {
					break
				}
				out = append(out, s[:i])
				s = s[i+1:]
			}
		}
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatalf("read: %v", err)
		}
	}
}

func readAllLines(t *testing.T, in string) []string {
	t.Helper()
	return readAllLinesFrom(t, newLineFilterReader(strings.NewReader(in)))
}

func TestLineFilterAcceptsWellFormedLines(t *testing.T) {
	in := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/list","params":null}`,
		`  {"jsonrpc":"2.0","id":4,"method":"ping"}  `, // surrounding whitespace
	}, "\n") + "\n"

	got := readAllLines(t, in)
	if len(got) != 5 {
		t.Fatalf("forwarded %d lines, want 5: %q", len(got), got)
	}
	if !strings.HasPrefix(got[4], `{"jsonrpc":"2.0","id":4`) {
		t.Fatalf("whitespace line not trimmed: %q", got[4])
	}
}

// TestLineFilterDropsMalformedLines mirrors the probe battery against the
// Python reference: every malformed line is dropped silently and the
// following valid line is still forwarded.
func TestLineFilterDropsMalformedLines(t *testing.T) {
	malformed := []string{
		"this is not json at all",
		"123",
		"[1,2]",
		"null",
		`"hello"`,
		`{"foo":"bar"}`,
		`{"jsonrpc":"2.0"}`,
		`{"jsonrpc":"2.0","id":9}`,
		`{"jsonrpc":"2.0","id":9,"method":123}`,
		`{"jsonrpc":"2.0","id":9,"method":"tools/list","params":"oops"}`,
		`{}`,
		``,
		"   ",
		`{"jsonrpc":"1.0","id":1,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":3,"method":"ping"}x`, // trailing data after value
		`{"jsonrpc":"2.0","id":3,"method":"ping"}{"jsonrpc":"2.0","id":4,"method":"ping"}`,
	}
	ping := `{"jsonrpc":"2.0","id":2,"method":"ping"}`
	var b strings.Builder
	for _, m := range malformed {
		b.WriteString(m)
		b.WriteByte('\n')
		b.WriteString(ping)
		b.WriteByte('\n')
	}

	got := readAllLines(t, b.String())
	if len(got) != len(malformed) {
		t.Fatalf("forwarded %d lines, want %d (one ping per malformed line)", len(got), len(malformed))
	}
	for i, l := range got {
		if l != ping {
			t.Fatalf("line %d = %q, want the ping line", i, l)
		}
	}
}

func TestLineFilterMaxLine(t *testing.T) {
	f := newLineFilterReader(strings.NewReader(""))
	f.maxLine = 50
	in := `{"jsonrpc":"2.0","id":1,"method":"very-long-method-name","params":{}}` + "\n" +
		`{"jsonrpc":"2.0","id":2,"method":"ping"}` + "\n"

	f.br = bufio.NewReader(strings.NewReader(in))
	got := readAllLinesFrom(t, f)
	if len(got) != 1 || got[0] != `{"jsonrpc":"2.0","id":2,"method":"ping"}` {
		t.Fatalf("overlong line not dropped: %q", got)
	}
}

func TestLineFilterDropsEntireOversizeLineAcrossBufferChunks(t *testing.T) {
	ping := `{"jsonrpc":"2.0","id":2,"method":"ping"}`
	input := strings.Repeat("x", 128) + ping + "\n" + ping + "\n"
	f := newLineFilterReader(strings.NewReader(input))
	f.maxLine = 50
	f.br = bufio.NewReaderSize(strings.NewReader(input), 64)
	got := readAllLinesFrom(t, f)
	if len(got) != 1 || got[0] != ping {
		t.Fatalf("oversize suffix reached the SDK: %q", got)
	}
}

func TestLineFilterEOFWithoutTrailingNewline(t *testing.T) {
	got := readAllLines(t, `{"jsonrpc":"2.0","id":1,"method":"ping"}`)
	if len(got) != 1 {
		t.Fatalf("final line without newline lost: %q", got)
	}
}

func TestIsValidMCPLineRejects(t *testing.T) {
	for _, bad := range []string{
		``,
		`not json`,
		`1`,
		`[1]`,
		`null`,
		`{}`,
		`{"jsonrpc":"2.0"}`,
		`{"jsonrpc":"2.0","id":1}`,
		`{"jsonrpc":"1.0","method":"ping"}`,
		`{"jsonrpc":123,"method":"ping"}`,
		`{"jsonrpc":"2.0","method":123}`,
		`{"jsonrpc":"2.0","method":"ping","params":[1]}`,
		`{"jsonrpc":"2.0","method":"ping","params":"x"}`,
		`{"jsonrpc":"2.0","id":1,"result":{},"error":{}}`,
		`{"jsonrpc":"2.0","result":{}}`,
	} {
		if isValidMCPLine([]byte(bad)) {
			t.Fatalf("isValidMCPLine accepted malformed line %q", bad)
		}
	}
}

func TestIsValidMCPLineAccepts(t *testing.T) {
	for _, good := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"ping"}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":"s","method":"tools/list","params":{}}`,
		`{"jsonrpc":"2.0","id":null,"method":"tools/list","params":null}`,
		`  {"jsonrpc":"2.0","id":1,"method":"ping"}  `,
		`{"jsonrpc":"2.0","id":1,"method":"","params":{"x":1}}`, // empty method: unknown method
		`{"jsonrpc":"2.0","id":"approval","result":{"action":"accept","content":{"approved":true}}}`,
		`{"jsonrpc":"2.0","id":2,"error":{"code":-32601,"message":"Unsupported"}}`,
	} {
		if !isValidMCPLine([]byte(good)) {
			t.Fatalf("isValidMCPLine rejected well-formed line %q", good)
		}
	}
}

var errBoom = errors.New("boom")

func TestLineFilterReadErrorPropagates(t *testing.T) {
	f := &lineFilterReader{}
	f.br = bufio.NewReader(newErrorReader(errBoom))
	_, err := f.Read(make([]byte, 1))
	if !errors.Is(err, errBoom) {
		t.Fatalf("read error = %v, want boom", err)
	}
}

type testErrorReader struct{ err error }

func (e testErrorReader) Read([]byte) (int, error) { return 0, e.err }

func newErrorReader(err error) io.Reader { return testErrorReader{err} }
