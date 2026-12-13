package server

import (
	"bytes"
	"strings"
	"testing"
)

func writeLines(t *testing.T, lines ...string) string {
	t.Helper()
	var in bytes.Buffer
	for _, l := range lines {
		in.WriteString(l)
		in.WriteByte('\n')
	}
	var out bytes.Buffer
	w := newSanitizingWriter(&out)
	if _, err := w.Write(in.Bytes()); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	return out.String()
}

func TestSanitizerNormalizesCodeZeroUnmarshal(t *testing.T) {
	in := `{"jsonrpc":"2.0","id":1,"error":{"code":0,"message":"handling 'initialize': unmarshaling \"{\\\"protocolVersion\\\":123}\" into a *mcp.initializeParamsV2: json: cannot unmarshal into Go struct field mcp.initializeParamsV2.protocolVersion of type string"}}`
	got := writeLines(t, in)
	want := `{"jsonrpc":"2.0","id":1,"error":{"code":-32602,"message":"Invalid request parameters","data":""}}`
	if got != want+"\n" {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestSanitizerDropsInitPhaseError(t *testing.T) {
	in := `{"jsonrpc":"2.0","id":3,"error":{"code":0,"message":"method \"tools/list\" is invalid during session initialization"}}`
	got := writeLines(t, in)
	if got != "" {
		t.Fatalf("expected the response to be dropped, got %q", got)
	}
}

func TestSanitizerCodeZeroFallbackIsInternalError(t *testing.T) {
	in := `{"jsonrpc":"2.0","id":7,"error":{"code":0,"message":"some unexpected internal failure: secret detail /etc/passwd"}}`
	got := writeLines(t, in)
	want := `{"jsonrpc":"2.0","id":7,"error":{"code":-32603,"message":"Internal error"}}`
	if got != want+"\n" {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestSanitizerRewritesMethodNotFound(t *testing.T) {
	in := `{"jsonrpc":"2.0","id":9,"error":{"code":-32601,"message":"method not found: \"no/suchmethod\""}}`
	got := writeLines(t, in)
	want := `{"jsonrpc":"2.0","id":9,"error":{"code":-32601,"message":"Method not found","data":"no/suchmethod"}}`
	if got != want+"\n" {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestSanitizerPassthroughByteIdentical(t *testing.T) {
	lines := []string{
		`{"jsonrpc":"2.0","id":1,"result":{"capabilities":{"prompts":{}},"protocolVersion":"2025-11-25","serverInfo":{"name":"minsh"}}}`,
		`{"jsonrpc":"2.0","id":2,"error":{"code":-32602,"message":"Invalid request parameters","data":""}}`,
		`{"jsonrpc":"2.0","method":"notifications/tools/list_changed"}`,
		`{"jsonrpc":"2.0","id":"str","result":{"tools":[{"name":"fs.read"}],"ttlMs":0,"cacheScope":"public"}}`,
	}
	got := writeLines(t, lines...)
	want := strings.Join(lines, "\n") + "\n"
	if got != want {
		t.Fatalf("passthrough changed bytes:\n got %q\nwant %q", got, want)
	}
}

func TestSanitizerReassemblesPartialWrites(t *testing.T) {
	line := `{"jsonrpc":"2.0","id":1,"error":{"code":0,"message":"handling 'initialize': unmarshaling x"}}`
	var out bytes.Buffer
	w := newSanitizingWriter(&out)
	full := []byte(line + "\n")
	for i := 0; i < len(full); i++ {
		if _, err := w.Write(full[i : i+1]); err != nil {
			t.Fatalf("write at %d: %v", i, err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	want := `{"jsonrpc":"2.0","id":1,"error":{"code":-32602,"message":"Invalid request parameters","data":""}}`
	if out.String() != want+"\n" {
		t.Fatalf("got %q, want %q", out.String(), want)
	}
}

func TestSanitizerCloseFlushesIncompleteTail(t *testing.T) {
	var out bytes.Buffer
	w := newSanitizingWriter(&out)
	if _, err := w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}`)); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if out.String() != `{"jsonrpc":"2.0","id":1,"result":{}}` {
		t.Fatalf("tail not flushed: %q", out.String())
	}
}

func TestSanitizerMissingIDRendersNull(t *testing.T) {
	in := `{"jsonrpc":"2.0","error":{"code":0,"message":"handling 'ping': unmarshaling x"}}`
	got := writeLines(t, in)
	want := `{"jsonrpc":"2.0","id":null,"error":{"code":-32602,"message":"Invalid request parameters","data":""}}`
	if got != want+"\n" {
		t.Fatalf("got %q, want %q", got, want)
	}
}
