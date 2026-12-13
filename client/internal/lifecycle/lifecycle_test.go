package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"
)

func TestRequestShutdownIsAtomicAndContextAware(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX lifecycle test")
	}
	dir := t.TempDir()
	m, err := New(Config{Command: []string{"true"}, Paths: NewPaths(filepath.Join(dir, "state"))})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.RequestShutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(m.cfg.Paths.ShutdownFile)
	if err != nil || string(b) != "shutdown\n" {
		t.Fatalf("shutdown marker = %q, %v", b, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := m.RequestShutdown(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
}

func TestRunDetachedCancelsRuntimeOnShutdownMarker(t *testing.T) {
	dir := t.TempDir()
	paths := NewPaths(filepath.Join(dir, "state"))
	m, err := New(Config{Command: []string{"test"}, Paths: paths})
	if err != nil {
		t.Fatal(err)
	}
	runtimeStarted := make(chan struct{})
	runtimeCanceled := make(chan struct{})
	runtime := func(ctx context.Context, _ io.Writer) error {
		close(runtimeStarted)
		<-ctx.Done()
		close(runtimeCanceled)
		return ctx.Err()
	}
	done := make(chan error, 1)
	go func() { done <- RunDetached(context.Background(), m, runtime, io.Discard) }()
	<-runtimeStarted
	if err := m.RequestShutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-runtimeCanceled:
	case <-time.After(time.Second):
		t.Fatal("runtime was not canceled by shutdown marker")
	}
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("RunDetached error = %v, want context cancellation", err)
	}
}

func TestNewRejectsSymlinkedLifecyclePaths(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlink regression")
	}
	root := t.TempDir()
	state := filepath.Join(root, "state")
	target := filepath.Join(root, "target")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, state); err != nil {
		t.Fatal(err)
	}
	if _, err := New(Config{Command: []string{"true"}, Paths: NewPaths(state)}); err == nil {
		t.Fatal("symlinked state directory was accepted")
	}

	paths := NewPaths(filepath.Join(root, "safe-state"))
	if err := os.Mkdir(paths.StateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, paths.PIDFile); err != nil {
		t.Fatal(err)
	}
	if _, err := New(Config{Command: []string{"true"}, Paths: paths}); err == nil {
		t.Fatal("symlinked PID file was accepted")
	}
}

func TestInspectTreatsInvalidPIDAsStale(t *testing.T) {
	dir := t.TempDir()
	p := NewPaths(filepath.Join(dir, "state"))
	if err := os.MkdirAll(p.StateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.PIDFile, []byte("not-a-pid\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := New(Config{Command: []string{"true"}, Paths: p})
	if err != nil {
		t.Fatal(err)
	}
	status, err := m.Inspect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !status.Stale || status.Running {
		t.Fatalf("unexpected status: %+v", status)
	}
}

func TestStartDetachedFailureCleansUpDescendantProcessGroup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX lifecycle test")
	}
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh is required")
	}
	dir := t.TempDir()
	paths := NewPaths(filepath.Join(dir, "state"))
	if err := os.MkdirAll(paths.StateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	childPIDFile := filepath.Join(dir, "child.pid")
	command := fmt.Sprintf("sleep 30 & echo $! > %q; exit 0", childPIDFile)
	m, err := New(Config{
		Command:        []string{"sh", "-c", command},
		Paths:          paths,
		StartupTimeout: 300 * time.Millisecond,
		StopTimeout:    2 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.StartDetached(context.Background()); err == nil {
		t.Fatal("expected startup failure")
	}
	data, err := os.ReadFile(childPIDFile)
	if err != nil {
		t.Fatal(err)
	}
	childPID, err := strconv.Atoi(string(data[:len(data)-1]))
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		running, checkErr := processRunning(childPID)
		if checkErr == nil && !running {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	running, checkErr := processRunning(childPID)
	t.Fatalf("descendant process %d survived startup failure cleanup (running=%v, err=%v)", childPID, running, checkErr)
}
