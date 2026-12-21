package shell

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Limit a complete newline-delimited message before the SDK can buffer it.
// Reject partial JSON across lines, including a stream of empty frames.
type frameReader struct {
	io.Closer
	scanner *bufio.Scanner
	rest    []byte
}

func boundedInput(src io.ReadCloser, size int) *frameReader {
	s := bufio.NewScanner(src)
	s.Buffer(make([]byte, 0, min(4096, size)), size+2)
	return &frameReader{Closer: src, scanner: s}
}

func (r *frameReader) Read(b []byte) (int, error) {
	if len(r.rest) == 0 {
		if !r.scanner.Scan() {
			if r.scanner.Err() != nil {
				return 0, limit
			}
			return 0, io.EOF
		}
		line := r.scanner.Bytes()
		if !json.Valid(line) {
			return 0, downstream
		}
		r.rest = append(line, '\n')
	}
	n := copy(b, r.rest)
	r.rest = r.rest[n:]
	return n, nil
}

// Close stdin first so a well-behaved child can finish. Reap an
// unresponsive provider without holding any other provider's lock.
type childInput struct {
	io.WriteCloser
	cmd  *exec.Cmd
	once sync.Once
}

func (w *childInput) Close() error {
	w.once.Do(func() {
		w.WriteCloser.Close()
		done := make(chan struct{})
		go func() { w.cmd.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(time.Second):
			w.cmd.Process.Kill()
			<-done
		}
	})
	return nil
}

// The SDK decodes an absent readOnlyHint as false. Inspect only tools/list
// replies before decoding so missing hints can never qualify for Ask.
type catalogTransport struct {
	mcp.Transport
	hints *catalogHints
}

func (t catalogTransport) Connect(ctx context.Context) (mcp.Connection, error) {
	conn, err := t.Transport.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &catalogConnection{Connection: conn, hints: t.hints}, nil
}

type catalogConnection struct {
	mcp.Connection
	hints *catalogHints
}

// service.snapshot serializes list requests, including paginated lists.
type catalogHints struct {
	sync.Mutex
	id   jsonrpc.ID
	page map[string]string
}

func (c *catalogConnection) Write(ctx context.Context, msg jsonrpc.Message) error {
	if req, ok := msg.(*jsonrpc.Request); ok && req.Method == "tools/list" {
		c.hints.Lock()
		c.hints.id, c.hints.page = req.ID, nil
		c.hints.Unlock()
	}
	return c.Connection.Write(ctx, msg)
}

func (c *catalogConnection) Read(ctx context.Context) (jsonrpc.Message, error) {
	msg, err := c.Connection.Read(ctx)
	if reply, ok := msg.(*jsonrpc.Response); ok {
		c.hints.Lock()
		if reply.ID == c.hints.id {
			c.hints.page = classifyPage(reply.Result)
			c.hints.id = jsonrpc.ID{}
		}
		c.hints.Unlock()
	}
	return msg, err
}

func connectProvider(ctx context.Context, client *mcp.Client, cmd *exec.Cmd, hints *catalogHints) (*mcp.ClientSession, error) {
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, downstream
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		in.Close()
		return nil, downstream
	}
	if err = cmd.Start(); err != nil {
		in.Close()
		out.Close()
		return nil, downstream
	}
	w := &childInput{WriteCloser: in, cmd: cmd}
	var transport mcp.Transport = &mcp.IOTransport{Reader: boundedInput(out, maxOutput+65536), Writer: w}
	if hints != nil {
		transport = catalogTransport{transport, hints}
	}
	session, err := client.Connect(ctx, transport, nil)
	if err != nil {
		out.Close()
		w.Close()
		return nil, downstream
	}
	return session, nil
}

func localTransport() *mcp.IOTransport {
	return &mcp.IOTransport{Reader: boundedInput(os.Stdin, 512<<10), Writer: os.Stdout}
}
