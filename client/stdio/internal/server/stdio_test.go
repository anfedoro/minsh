package server

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"minsh/client/stdio/internal/config"
)

// eofPipe is a ReadCloser over a fixed byte stream that returns io.EOF after
// the data is exhausted, like a closed stdin pipe.
type eofPipe struct {
	data []byte
	pos  int
}

func (p *eofPipe) Read(buf []byte) (int, error) {
	if p.pos >= len(p.data) {
		return 0, io.EOF
	}
	n := copy(buf, p.data[p.pos:])
	p.pos += n
	return n, nil
}

func (p *eofPipe) Close() error { return nil }

func TestDeferredEOFReaderDefersEOF(t *testing.T) {
	in := &eofPipe{data: []byte("abc")}
	d := newDeferredEOFReader(in, 80*time.Millisecond)

	var buf [4]byte
	n, err := d.Read(buf[:])
	if n != 3 || err != nil {
		t.Fatalf("data read = %d, %v; want 3, nil", n, err)
	}

	start := time.Now()
	n, err = d.Read(buf[:])
	if n != 0 || !errors.Is(err, io.EOF) {
		t.Fatalf("eof read = %d, %v; want 0, EOF", n, err)
	}
	if elapsed := time.Since(start); elapsed < 50*time.Millisecond {
		t.Fatalf("EOF returned after %v; want the deferred window to elapse", elapsed)
	}
}

func TestDeferredEOFReaderCloseUnblocksEOF(t *testing.T) {
	in := &eofPipe{data: []byte{}}
	d := newDeferredEOFReader(in, 5*time.Second)

	done := make(chan error, 1)
	go func() {
		var buf [1]byte
		_, err := d.Read(buf[:])
		done <- err
	}()

	// Close during the deferred window must end the wait immediately.
	time.Sleep(50 * time.Millisecond)
	if err := d.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, io.EOF) {
			t.Fatalf("read after Close = %v; want EOF", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Close did not unblock the deferred EOF")
	}
	// Close is idempotent.
	if err := d.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

// TestStdioTransportFastCloseKeepsResponses is a regression test for the Go
// SDK behavior of rejecting response writes after the read side reports EOF.
// The client writes the whole session and closes stdin immediately; the
// server must still answer every queued request and exit cleanly, matching
// the Python reference server.
func TestStdioTransportFastCloseKeepsResponses(t *testing.T) {
	// os.Pipe returns (read end, write end); pairs have independent
	// directions, like real stdio (net.Pipe would close both directions and
	// cannot model this).
	// stdin direction: server reads from serverStdin; client writes to clientStdin.
	serverStdin, clientStdin, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	// stdout direction: server writes to serverStdout; client reads from clientStdout.
	clientStdout, serverStdout, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		clientStdin.Close()
		serverStdin.Close()
		serverStdout.Close()
		clientStdout.Close()
	})

	ws := t.TempDir()
	srv, err := newFixtureServer(config.NewMinshConfig(ws))
	if err != nil {
		t.Fatal(err)
	}
	runDone := make(chan error, 1)
	go func() {
		runDone <- srv.run(context.Background(), &stdioTransport{
			reader:   serverStdin,
			writer:   nopCloseWriter{serverStdout},
			eofDelay: 150 * time.Millisecond,
		})
	}()

	go func() {
		defer clientStdin.Close()
		lines := []string{
			`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"t","version":"0"}}}`,
			`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
			`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
			`{"jsonrpc":"2.0","id":3,"method":"ping"}`,
		}
		for _, line := range lines {
			if _, werr := clientStdin.Write(append([]byte(line), '\n')); werr != nil {
				t.Errorf("client write: %v", werr)
				return
			}
		}
	}()

	var out bytes.Buffer
	outDone := make(chan struct{})
	go func() {
		io.Copy(&out, clientStdout)
		close(outDone)
	}()

	// The server must drain the queued requests and return cleanly after
	// stdin EOF (the deferred-EOF behavior under test).
	select {
	case err = <-runDone:
	case <-time.After(5 * time.Second):
		t.Fatal("server did not finish within 5s")
	}
	if err != nil {
		t.Fatalf("server run after stdin EOF: %v; want clean exit", err)
	}

	// Simulate process exit: closing the write end delivers EOF to the
	// client reader (in the real binary, process exit closes stdout).
	if err := serverStdout.Close(); err != nil {
		t.Fatalf("close serverStdout: %v", err)
	}

	select {
	case <-outDone:
	case <-time.After(5 * time.Second):
		t.Fatalf("client did not receive all output; partial: %q", out.String())
	}

	lines := splitNDJSON(out.String())
	if len(lines) != 3 {
		t.Fatalf("want 3 response lines, got %d: %q", len(lines), out.String())
	}
	joined := strings.Join(lines, "\n")
	for _, want := range []string{`"id":1`, `"id":2`, `"id":3`, `"tools":`, `"protocolVersion":"2025-11-25"`} {
		if !strings.Contains(joined, want) {
			t.Fatalf("output missing %s: %q", want, joined)
		}
	}
}

// TestStdioTransportMalformedLinesKeepSession verifies the full stdio
// transport chain: malformed lines are dropped (Python parity) instead of
// killing the session, and SDK error responses are normalized to the
// reference wire format.
func TestStdioTransportMalformedLinesKeepSession(t *testing.T) {
	serverStdin, clientStdin, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	clientStdout, serverStdout, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		clientStdin.Close()
		serverStdin.Close()
		serverStdout.Close()
		clientStdout.Close()
	})

	ws := t.TempDir()
	srv, err := newFixtureServer(config.NewMinshConfig(ws))
	if err != nil {
		t.Fatal(err)
	}
	runDone := make(chan error, 1)
	go func() {
		runDone <- srv.run(context.Background(), &stdioTransport{
			reader:   serverStdin,
			writer:   nopCloseWriter{serverStdout},
			eofDelay: 150 * time.Millisecond,
		})
	}()

	go func() {
		defer clientStdin.Close()
		lines := []string{
			`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"t","version":"0"}}}`,
			`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
			`this is not json`,
			`{"jsonrpc":"2.0","id":2,"method":"no/suchmethod","params":{}}`,
			`{"jsonrpc":"2.0","id":3,"method":"tools/list","params":"oops"}`,
			`{"jsonrpc":"2.0","id":4,"method":"ping"}`,
		}
		for _, line := range lines {
			if _, werr := clientStdin.Write(append([]byte(line), '\n')); werr != nil {
				t.Errorf("client write: %v", werr)
				return
			}
		}
	}()

	var out bytes.Buffer
	outDone := make(chan struct{})
	go func() {
		io.Copy(&out, clientStdout)
		close(outDone)
	}()

	select {
	case err = <-runDone:
	case <-time.After(5 * time.Second):
		t.Fatal("server did not finish within 5s")
	}
	if err != nil {
		t.Fatalf("server run with malformed lines: %v; want clean exit", err)
	}
	if err := serverStdout.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-outDone:
	case <-time.After(5 * time.Second):
		t.Fatalf("client did not receive all output; partial: %q", out.String())
	}

	got := splitNDJSON(out.String())
	if len(got) != 3 {
		t.Fatalf("want 3 response lines (id 1, 2, 4), got %d: %q", len(got), out.String())
	}
	joined := strings.Join(got, "\n")
	for _, want := range []string{
		`"id":1`, `"protocolVersion":"2025-11-25"`,
		`"id":2`, `"code":-32601`, `"Method not found"`, `"no/suchmethod"`,
		`"id":4`,
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("output missing %s: %q", want, joined)
		}
	}
	if strings.Contains(joined, `"id":3`) {
		t.Fatalf("non-object params line must be dropped, got: %q", joined)
	}
}

func splitNDJSON(s string) []string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		if strings.TrimSpace(line) != "" {
			out = append(out, line)
		}
	}
	return out
}
