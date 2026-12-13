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

func connectProvider(ctx context.Context, client *mcp.Client, cmd *exec.Cmd) (*mcp.ClientSession, error) {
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
	session, err := client.Connect(ctx, &mcp.IOTransport{Reader: boundedInput(out, maxOutput+65536), Writer: w}, nil)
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
