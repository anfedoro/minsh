package server

import (
	"context"
	"errors"
	"io"
	"os"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// defaultEOFDrainDelay is how long the stdio transport waits after stdin EOF
// before handing EOF to the SDK. The Go SDK (v1.7.0) rejects response writes
// once its read side reports EOF, which silently drops responses to requests
// that were queued but not yet served. The Python reference server keeps
// draining its queue after the client closes stdin, so we defer EOF long
// enough for in-flight handlers (local file operations, quick searches) to
// flush their responses before the session tears down.
const defaultEOFDrainDelay = 100 * time.Millisecond

// stdioTransport carries MCP protocol data over an explicit reader and
// writer pair (stdin/stdout in production) with the EOF drain delay above.
// It exists only to work around the SDK's early-EOF teardown; all protocol
// mechanics stay with the SDK's IOTransport.
type stdioTransport struct {
	reader   io.ReadCloser
	writer   io.WriteCloser
	eofDelay time.Duration // zero means defaultEOFDrainDelay
}

// Connect implements mcp.Transport. The reader chain is: raw stdin ->
// line filter (drops malformed lines, Python parity) -> deferred EOF
// (drain window for in-flight responses). The writer normalizes SDK error
// responses to the reference wire format.
func (t *stdioTransport) Connect(_ context.Context) (mcp.Connection, error) {
	delay := t.eofDelay
	if delay == 0 {
		delay = defaultEOFDrainDelay
	}
	return (&mcp.IOTransport{
		Reader: newDeferredEOFReader(newLineFilterReader(t.reader), delay),
		Writer: newSanitizingWriter(t.writer),
	}).Connect(context.Background())
}

// deferredEOFReader passes reads through unchanged but defers io.EOF by
// delay (or until Close, whichever is first). This gives in-flight handlers
// a bounded window to write their responses before the SDK observes the
// end of the input stream.
type deferredEOFReader struct {
	r       io.Reader
	delay   time.Duration
	closeCh chan struct{}
	closeMu sync.Once
}

func newDeferredEOFReader(r io.Reader, delay time.Duration) *deferredEOFReader {
	return &deferredEOFReader{r: r, delay: delay, closeCh: make(chan struct{})}
}

// Read implements io.Reader.
func (d *deferredEOFReader) Read(p []byte) (int, error) {
	n, err := d.r.Read(p)
	if errors.Is(err, io.EOF) {
		select {
		case <-time.After(d.delay):
		case <-d.closeCh:
		}
	}
	return n, err
}

// Close signals the deferred EOF (if any) to complete immediately. It does
// not close the underlying reader: the process is shutting down, and closing
// fd 0 has no upside while a lingering goroutine could reuse the descriptor.
func (d *deferredEOFReader) Close() error {
	d.closeMu.Do(func() { close(d.closeCh) })
	return nil
}

// nopCloseWriter wraps a writer whose Close is a no-op (stdout must stay
// valid until process exit; the SDK's own StdioTransport does the same).
type nopCloseWriter struct {
	io.Writer
}

func (nopCloseWriter) Close() error { return nil }

// stdioTransportFor builds the production transport: stdin in, stdout out.
func stdioTransportFor() *stdioTransport {
	return &stdioTransport{
		reader: os.Stdin,
		writer: nopCloseWriter{os.Stdout},
	}
}
