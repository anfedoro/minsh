package procutil

import (
	"context"
	"errors"
	"io"
	"os/exec"
	"sync"
	"time"
)

var ErrAlreadyStopped = errors.New("process already stopped")

// Options controls process ownership and termination. Environment is an
// explicit override set, never a complete inherited parent environment.
type Options struct {
	Env   map[string]string
	Dir   string
	Grace time.Duration
}

// StartContext bounds process startup and cleans up a process that finishes
// starting after the caller's context has expired.
func StartContext(ctx context.Context, command []string, options Options) (*Process, error) {
	result := make(chan struct {
		process *Process
		err     error
	}, 1)
	go func() {
		process, err := Start(command, options)
		result <- struct {
			process *Process
			err     error
		}{process: process, err: err}
	}()
	select {
	case outcome := <-result:
		return outcome.process, outcome.err
	case <-ctx.Done():
		go func() {
			outcome := <-result
			if outcome.process != nil {
				_ = outcome.process.Stop()
			}
		}()
		return nil, ctx.Err()
	}
}

type Process struct {
	cmd         *exec.Cmd
	stdin       io.WriteCloser
	stdout      io.ReadCloser
	stderr      io.ReadCloser
	grace       time.Duration
	done        chan struct{}
	waitErr     error
	cleanup     func()
	cleanupOnce sync.Once
	stopOnce    sync.Once
	stopErr     error
}

func Start(command []string, options Options) (*Process, error) {
	if len(command) == 0 || command[0] == "" {
		return nil, errors.New("process command must not be empty")
	}
	cmd := exec.Command(command[0], command[1:]...)
	cmd.Env = SafeEnvironment(options.Env)
	cmd.Dir = options.Dir
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, err
	}
	if err := configure(cmd); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		_ = stderr.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		_ = stderr.Close()
		return nil, err
	}
	cleanup, err := attachProcess(cmd)
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		_ = stdin.Close()
		_ = stdout.Close()
		_ = stderr.Close()
		return nil, err
	}
	grace := options.Grace
	if grace <= 0 {
		grace = 2 * time.Second
	}
	p := &Process{cmd: cmd, stdin: stdin, stdout: stdout, stderr: stderr, grace: grace, done: make(chan struct{}), cleanup: cleanup}
	go func() {
		p.waitErr = cmd.Wait()
		p.cleanupOwned()
		close(p.done)
	}()
	return p, nil
}

func (p *Process) Stdin() io.WriteCloser { return p.stdin }
func (p *Process) Stdout() io.ReadCloser { return p.stdout }
func (p *Process) Stderr() io.ReadCloser { return p.stderr }
func (p *Process) PID() int              { return p.cmd.Process.Pid }

func (p *Process) Wait() error { <-p.done; return p.waitErr }

func (p *Process) cleanupOwned() { p.cleanupOnce.Do(p.cleanup) }

// Stop closes stdin, requests group termination, waits for the bounded grace
// period, and then kills the owned process group if necessary.
func (p *Process) Stop() error {
	p.stopOnce.Do(func() {
		_ = p.stdin.Close()
		requestTermination(p.cmd.Process)
		timer := time.NewTimer(p.grace)
		defer timer.Stop()
		select {
		case <-p.done:
			// The requested termination is the successful outcome of Stop;
			// callers do not need to interpret SIGTERM as a service failure.
			p.stopErr = nil
		case <-timer.C:
			forceTermination(p.cmd.Process)
			p.cleanupOwned()
			_ = p.Wait()
			p.stopErr = nil
		}
	})
	return p.stopErr
}
