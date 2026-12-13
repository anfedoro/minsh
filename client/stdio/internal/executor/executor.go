// Package executor implements the cross-platform direct-argv process
// execution domain service.
//
// Processes are launched without a shell: argv is passed directly to the
// kernel, and user input never becomes a command string. The child runs in
// its own process group (POSIX) or new process group (Windows) so timeouts
// and cancellations can terminate the whole process tree. stdout and stderr
// are captured with byte limits; bytes are decoded with Python's
// errors="replace" semantics.
//
// When no stdin payload is requested the child's stdin is the null device.
// (The Python implementation leaves the fd inherited; on the MCP stdio
// boundary inheriting the protocol pipe is unsafe, so this deliberate
// difference is documented in MIGRATION.md.)
package executor

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	minsherrors "minsh/client/stdio/internal/errors"
	"minsh/client/stdio/internal/models"
)

const (
	// streamReadChunk mirrors the 64 KiB read chunks of the Python implementation.
	streamReadChunk = 64 * 1024

	// terminateGrace is the SIGTERM grace period before escalation to SIGKILL.
	terminateGrace = 500 * time.Millisecond

	// streamDrainBudget bounds how long termination and stdin failure wait
	// for output streams and the child to finish before returning.
	streamDrainBudget = 5 * time.Second
)

// boundedStream captures a stream with Python _read_stream semantics: at most
// limit bytes are retained (the first limit bytes), the total is counted in
// full, and truncated means total > limit.
type boundedStream struct {
	limit int64

	mu       sync.Mutex
	retained []byte
	total    int64
	done     chan struct{}
}

func newBoundedStream(limit int64) *boundedStream {
	return &boundedStream{limit: limit, done: make(chan struct{})}
}

func (s *boundedStream) read(r io.Reader) {
	defer close(s.done)
	buf := make([]byte, streamReadChunk)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			s.mu.Lock()
			s.total += int64(n)
			if room := s.limit - int64(len(s.retained)); room > 0 {
				if int64(n) > room {
					n = int(room)
				}
				s.retained = append(s.retained, buf[:n]...)
			}
			s.mu.Unlock()
		}
		if err != nil {
			return
		}
	}
}

// snapshot returns the captured bytes, the total byte count, and whether the
// stream exceeded its limit.
func (s *boundedStream) snapshot() (data []byte, total int64, truncated bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	data = make([]byte, len(s.retained))
	copy(data, s.retained)
	return data, s.total, s.total > s.limit
}

func (s *boundedStream) wait() { <-s.done }

func (s *boundedStream) waitBudget(d time.Duration) bool {
	select {
	case <-s.done:
		return true
	case <-time.After(d):
		return false
	}
}

// Run executes one direct-argv process and returns bounded stdout/stderr.
// No shell or persistent session is created. The timeout covers process
// launch, the initial stdin write, execution, and stream drain. Cancelling
// ctx terminates the child process tree before Run returns the context
// error.
func Run(ctx context.Context, req *models.RunRequest, auditSink func(*models.AuditRecord)) (*models.ProcessResult, error) {
	if len(req.Argv) == 0 {
		return nil, minsherrors.InvalidInputf("argv must not be empty")
	}
	if req.Timeout <= 0 {
		return nil, minsherrors.InvalidInputf("timeout must be positive")
	}
	if req.StdoutLimit < 0 || req.StderrLimit < 0 {
		return nil, minsherrors.InvalidInputf("output limits must not be negative")
	}

	startedAt := time.Now()
	runCtx, cancel := context.WithTimeout(ctx, timeoutDuration(req.Timeout))
	defer cancel()

	cmd, stdinPipe, outPipe, errPipe, err := newCommand(req)
	if err != nil {
		return nil, minsherrors.ProcessExecutionf("Process launch failed: %v", err)
	}
	if err := cmd.Start(); err != nil {
		// Start closes the pipe fds it created on failure.
		return nil, minsherrors.ProcessExecutionf("Process launch failed: %v", err)
	}
	job := newProcessJob(cmd.Process.Pid)
	defer closeProcessJob(job)

	stdout := newBoundedStream(req.StdoutLimit)
	stderr := newBoundedStream(req.StderrLimit)
	go stdout.read(outPipe)
	go stderr.read(errPipe)

	// Raw Wait reaps the child without closing the pipe read ends that the
	// stream readers still need; the state travels through the channel so no
	// shared field is written concurrently.
	exited := make(chan processExit, 1)
	go func() {
		state, waitErr := cmd.Process.Wait()
		exited <- processExit{state: state, err: waitErr}
		close(exited)
	}()

	var stdinDone <-chan error
	if req.Stdin != nil {
		ch := make(chan error, 1)
		go func() { ch <- writeInitialStdin(stdinPipe, *req.Stdin) }()
		stdinDone = ch
	} else {
		closePipe(stdinPipe)
	}

	var exitCode *int
loop:
	for {
		if stdinDone != nil {
			select {
			case pe := <-exited:
				exitCode = processExitCode(pe)
				break loop
			case <-runCtx.Done():
				return finishTerminated(ctx, cmd, job, exited, stdout, stderr, stdinPipe, outPipe, errPipe, req, startedAt, auditSink)
			case err := <-stdinDone:
				if err != nil {
					// A non-pipe stdin write failure propagates like Python;
					// the child keeps running and is not terminated.
					return nil, finishStdinFailure(stdout, stderr, outPipe, errPipe, err)
				}
				stdinDone = nil
			}
		} else {
			select {
			case pe := <-exited:
				exitCode = processExitCode(pe)
				break loop
			case <-runCtx.Done():
				return finishTerminated(ctx, cmd, job, exited, stdout, stderr, stdinPipe, outPipe, errPipe, req, startedAt, auditSink)
			}
		}
	}

	// Descendants may retain the pipes after the direct child exits. Keep
	// the original deadline active until both streams have reached EOF.
	for _, stream := range []*boundedStream{stdout, stderr} {
		select {
		case <-stream.done:
		case <-runCtx.Done():
			return finishTerminated(ctx, cmd, job, exited, stdout, stderr, stdinPipe, outPipe, errPipe, req, startedAt, auditSink)
		}
	}
	closePipe(outPipe)
	closePipe(errPipe)

	result := buildResult(exitCode, models.OutcomeExit, startedAt, stdout, stderr)
	if auditSink != nil {
		auditSink(AuditRecord(req, result, startedAt))
	}
	return result, nil
}

// finishTerminated handles the timeout and cancellation paths: terminate the
// child tree, drain the streams within a budget, and return either the
// context error (cancellation) or a timeout result.
func finishTerminated(
	ctx context.Context,
	cmd *exec.Cmd,
	job *processJob,
	exited chan processExit,
	stdout, stderr *boundedStream,
	stdinPipe, outPipe, errPipe io.Closer,
	req *models.RunRequest,
	startedAt time.Time,
	auditSink func(*models.AuditRecord),
) (*models.ProcessResult, error) {
	cancelled := ctx.Err() != nil
	killErr := terminateProcessTree(cmd, job, exited)
	// Closing stdin unblocks a write that is blocked on a full pipe.
	closePipe(stdinPipe)
	stdout.waitBudget(streamDrainBudget)
	stderr.waitBudget(streamDrainBudget)
	closePipe(outPipe)
	closePipe(errPipe)
	if cancelled {
		// Python re-raises CancelledError, discarding any termination error.
		return nil, ctx.Err()
	}
	if killErr != nil {
		return nil, killErr
	}
	result := buildResult(nil, models.OutcomeTimeout, startedAt, stdout, stderr)
	if auditSink != nil {
		auditSink(AuditRecord(req, result, startedAt))
	}
	return result, nil
}

// finishStdinFailure mirrors Python: a non-pipe stdin write error propagates
// after the stream-drain finally block; the child is not terminated.
func finishStdinFailure(stdout, stderr *boundedStream, outPipe, errPipe io.Closer, cause error) error {
	stdout.waitBudget(streamDrainBudget)
	stderr.waitBudget(streamDrainBudget)
	closePipe(outPipe)
	closePipe(errPipe)
	return cause
}

// buildResult assembles the bounded result. Invalid UTF-8 bytes become U+FFFD,
// matching Python data.decode("utf-8", errors="replace").
func buildResult(exitCode *int, outcome string, startedAt time.Time, stdout, stderr *boundedStream) *models.ProcessResult {
	outData, outTotal, outTrunc := stdout.snapshot()
	errData, errTotal, errTrunc := stderr.snapshot()
	return &models.ProcessResult{
		Stdout:          decodeUTF8Replace(outData),
		Stderr:          decodeUTF8Replace(errData),
		ExitCode:        exitCode,
		Outcome:         outcome,
		DurationMs:      time.Since(startedAt).Seconds() * 1000,
		StdoutBytes:     outTotal,
		StderrBytes:     errTotal,
		StdoutTruncated: outTrunc,
		StderrTruncated: errTrunc,
	}
}

// AuditRecord builds the internal typed audit event. It is never exposed
// through the MCP transport.
func AuditRecord(req *models.RunRequest, result *models.ProcessResult, startedAt time.Time) *models.AuditRecord {
	return &models.AuditRecord{
		Timestamp: startedAt, Outcome: result.Outcome, ExitCode: result.ExitCode,
		DurationMs: result.DurationMs, TimedOut: result.Outcome == models.OutcomeTimeout,
	}
}

// newCommand builds the direct-argv command. The child inherits the parent
// environment plus per-request overrides.
func newCommand(req *models.RunRequest) (*exec.Cmd, io.WriteCloser, io.ReadCloser, io.ReadCloser, error) {
	cmd := exec.Command(req.Argv[0], req.Argv[1:]...)
	cmd.Dir = req.Cwd
	cmd.Env = os.Environ()
	for k, v := range req.Env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	stdinPipe, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil, nil, nil, err
	}
	outPipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, nil, nil, err
	}
	errPipe, err := cmd.StderrPipe()
	if err != nil {
		return nil, nil, nil, nil, err
	}
	setProcessGroup(cmd)
	return cmd, stdinPipe, outPipe, errPipe, nil
}

// processExit is the reap result of the child.
type processExit struct {
	state *os.ProcessState
	err   error
}

// processExitCode returns the exit code of a reaped child, or nil when the
// child was signalled or reaping failed.
func processExitCode(pe processExit) *int {
	if pe.state == nil || !pe.state.Exited() {
		return nil
	}
	code := pe.state.ExitCode()
	return &code
}

// terminateProcessTree is the platform termination implementation (see
// process_unix.go / process_windows.go). It is a variable seam so tests can
// assert that normal completion never terminates the child.
var terminateProcessTree = terminateProcessTreeImpl

// writeInitialStdin writes one initial stdin payload and closes the pipe.
// Broken pipe and connection reset (child exited early) are tolerated,
// mirroring Python's suppression of BrokenPipeError/ConnectionResetError.
func writeInitialStdin(w io.WriteCloser, payload string) error {
	defer closePipe(w)
	data := []byte(payload)
	off := 0
	for off < len(data) {
		n, err := w.Write(data[off:])
		off += n
		if err != nil {
			if isPipeWriteError(err) {
				return nil
			}
			return err
		}
	}
	return nil
}

func isPipeWriteError(err error) bool {
	var pe *os.PathError
	if errors.As(err, &pe) {
		return pe.Err == syscall.EPIPE || pe.Err == syscall.ECONNRESET
	}
	return errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ECONNRESET)
}

func closePipe(c io.Closer) {
	if c != nil {
		_ = c.Close()
	}
}

// timeoutDuration converts fractional seconds to a duration, clamping values
// that would overflow time.Duration.
func timeoutDuration(seconds float64) time.Duration {
	const maxSeconds = 9.0e9 // ~285 years, safely below the duration maximum
	if seconds >= maxSeconds {
		return time.Duration(1<<63 - 1)
	}
	return time.Duration(seconds * float64(time.Second))
}

// decodeUTF8Replace decodes bytes as UTF-8 with Python's errors="replace"
// semantics: each invalid start byte, and each byte of an overlong, surrogate
// or out-of-range sequence, becomes U+FFFD; a continuation byte that does not
// continue a valid start byte is re-examined on its own; an incomplete
// sequence at the end becomes a single U+FFFD.
func decodeUTF8Replace(data []byte) string {
	var out []rune
	for i := 0; i < len(data); {
		b := data[i]
		switch {
		case b < 0x80:
			out = append(out, rune(b))
			i++
		case b < 0xC2:
			// 0x80-0xBF: invalid start byte; 0xC0-0xC1: overlong starts, never valid.
			out = append(out, utf8.RuneError)
			i++
		case b <= 0xF4:
			r, n := utf8.DecodeRune(data[i:])
			if r == utf8.RuneError && n == 1 {
				if i+utf8.RuneLen(rune(b)) > len(data) {
					// Incomplete sequence at end of input.
					out = append(out, utf8.RuneError)
					i = len(data)
				} else {
					// Invalid continuation byte: replace the start byte only and
					// re-examine the following byte. Out-of-range and surrogate
					// sequences fall in here byte by byte, matching Python.
					out = append(out, utf8.RuneError)
					i++
				}
				break
			}
			out = append(out, r)
			i += n
		default:
			// 0xF5-0xFF: invalid start bytes.
			out = append(out, utf8.RuneError)
			i++
		}
	}
	return string(out)
}
