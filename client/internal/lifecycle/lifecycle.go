// Package lifecycle provides the persistent lifecycle boundary for the client.
package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"minsh/client/internal/fssecure"
)

var (
	ErrAlreadyRunning  = errors.New("client is already running")
	ErrStartInProgress = errors.New("client start is already in progress")
	ErrUnsupported     = errors.New("operation is unsupported on this platform")
)

type Paths struct{ StateDir, PIDFile, LockFile, LogFile, ShutdownFile string }

func NewPaths(stateDir string) Paths {
	return Paths{StateDir: stateDir, PIDFile: filepath.Join(stateDir, "client.pid"), LockFile: filepath.Join(stateDir, "client.pid.starting"), LogFile: filepath.Join(stateDir, "client.stderr.log"), ShutdownFile: filepath.Join(stateDir, "client.shutdown")}
}

func environment(overrides map[string]string) []string {
	if overrides == nil {
		return os.Environ()
	}
	values := append([]string(nil), os.Environ()...)
	for key, value := range overrides {
		prefix := key + "="
		replaced := false
		for i, item := range values {
			if strings.HasPrefix(item, prefix) {
				values[i] = prefix + value
				replaced = true
				break
			}
		}
		if !replaced {
			values = append(values, prefix+value)
		}
	}
	return values
}

type Status struct {
	PID     int
	Running bool
	Stale   bool
}

type Config struct {
	Command        []string
	Paths          Paths
	Env            map[string]string
	Dir            string
	StartupTimeout time.Duration
	StopTimeout    time.Duration
}

type Manager struct {
	cfg Config
	mu  sync.Mutex
}

// RunDetached runs the supplied runtime until it exits or a shutdown marker
// is observed. The marker and the parent context cancel the same runtime
// context so the runtime can complete its graceful cleanup.
func RunDetached(ctx context.Context, manager *Manager, runtime func(context.Context, io.Writer) error, output io.Writer) error {
	if manager == nil {
		return errors.New("detached lifecycle manager is required")
	}
	if runtime == nil {
		return errors.New("detached runtime callback is required")
	}
	if output == nil {
		output = os.Stderr
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		if err := manager.WaitForShutdown(runCtx, 50*time.Millisecond); err == nil {
			cancel()
		}
	}()
	err := runtime(runCtx, output)
	cancel()
	<-shutdownDone
	return err
}

// RunForeground runs the supplied runtime with its diagnostic stream directed
// to stderr by default. The callback owns protocol/output details.
func RunForeground(ctx context.Context, runtime func(context.Context, io.Writer) error, output io.Writer) error {
	if runtime == nil {
		return errors.New("foreground runtime callback is required")
	}
	if output == nil {
		output = os.Stderr
	}
	return runtime(ctx, output)
}

func New(cfg Config) (*Manager, error) {
	if len(cfg.Command) == 0 || cfg.Command[0] == "" {
		return nil, errors.New("lifecycle command must not be empty")
	}
	if cfg.Paths.StateDir == "" {
		return nil, errors.New("lifecycle state directory must not be empty")
	}
	if err := validatePaths(cfg.Paths); err != nil {
		return nil, fmt.Errorf("unsafe lifecycle path: %w", err)
	}
	if cfg.StartupTimeout <= 0 {
		cfg.StartupTimeout = 500 * time.Millisecond
	}
	if cfg.StopTimeout <= 0 {
		cfg.StopTimeout = 5 * time.Second
	}
	return &Manager{cfg: cfg}, nil
}

func (m *Manager) Inspect(ctx context.Context) (Status, error) {
	if err := ctx.Err(); err != nil {
		return Status{}, err
	}
	if err := validatePaths(m.cfg.Paths); err != nil {
		return Status{}, err
	}
	if _, err := os.Stat(m.cfg.Paths.LockFile); err == nil {
		return Status{}, ErrStartInProgress
	} else if !errors.Is(err, os.ErrNotExist) {
		return Status{}, err
	}
	return inspectPID(m.cfg.Paths)
}

func (m *Manager) StartDetached(ctx context.Context) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if err := validatePaths(m.cfg.Paths); err != nil {
		return 0, err
	}
	if err := os.MkdirAll(m.cfg.Paths.StateDir, 0o700); err != nil {
		return 0, fmt.Errorf("create lifecycle state directory: %w", err)
	}
	lock, err := openStartupLock(m.cfg.Paths.LockFile)
	if errors.Is(err, os.ErrExist) {
		return 0, ErrStartInProgress
	}
	if err != nil {
		return 0, fmt.Errorf("create startup lock: %w", err)
	}
	defer func() { _ = lock.Close(); _ = removeIfPresent(m.cfg.Paths.LockFile) }()
	status, err := inspectPID(m.cfg.Paths)
	if err != nil {
		return 0, err
	}
	if status.Running {
		return 0, fmt.Errorf("%w: %d", ErrAlreadyRunning, status.PID)
	}
	if status.Stale {
		_ = removeIfPresent(m.cfg.Paths.PIDFile)
	}
	if err := removeIfPresent(m.cfg.Paths.ShutdownFile); err != nil {
		return 0, err
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	process, err := spawnDetached(m.cfg, m.cfg.Paths.LogFile)
	if err != nil {
		return 0, fmt.Errorf("start detached client: %w", err)
	}
	if err := writeAtomic(m.cfg.Paths.PIDFile, []byte(strconv.Itoa(process.Pid)+"\n"), 0o600); err != nil {
		_ = forceTerminate(process.Pid)
		_ = waitGone(ctx, process.Pid, m.cfg.StopTimeout)
		return 0, err
	}
	if err := waitStartup(process, m.cfg.StartupTimeout); err != nil {
		_ = removeIfPresent(m.cfg.Paths.PIDFile)
		_ = forceTerminate(process.Pid)
		_ = waitGone(ctx, process.Pid, m.cfg.StopTimeout)
		return 0, err
	}
	return process.Pid, nil
}

func (m *Manager) RequestShutdown(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validatePaths(m.cfg.Paths); err != nil {
		return err
	}
	if err := os.MkdirAll(m.cfg.Paths.StateDir, 0o700); err != nil {
		return err
	}
	return writeAtomic(m.cfg.Paths.ShutdownFile, []byte("shutdown\n"), 0o600)
}

func (m *Manager) Stop(ctx context.Context) (Status, error) {
	status, err := m.Inspect(ctx)
	if err != nil {
		return Status{}, err
	}
	if status.PID == 0 || !status.Running {
		if status.Stale {
			_ = removeIfPresent(m.cfg.Paths.PIDFile)
		}
		_ = removeIfPresent(m.cfg.Paths.ShutdownFile)
		return status, nil
	}
	if err := m.RequestShutdown(ctx); err != nil {
		return status, err
	}
	if err := waitGone(ctx, status.PID, m.cfg.StopTimeout); err == nil {
		_ = removeIfPresent(m.cfg.Paths.PIDFile)
		_ = removeIfPresent(m.cfg.Paths.ShutdownFile)
		return Status{PID: status.PID}, nil
	}
	if err := forceTerminate(status.PID); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return status, err
	}
	if err := waitGone(ctx, status.PID, time.Second); err != nil {
		return status, fmt.Errorf("client process %d did not stop: %w", status.PID, err)
	}
	_ = removeIfPresent(m.cfg.Paths.PIDFile)
	_ = removeIfPresent(m.cfg.Paths.ShutdownFile)
	return Status{PID: status.PID}, nil
}

func (m *Manager) WaitForShutdown(ctx context.Context, interval time.Duration) error {
	if err := validatePaths(m.cfg.Paths); err != nil {
		return err
	}
	if interval <= 0 {
		interval = 50 * time.Millisecond
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if _, err := os.Stat(m.cfg.Paths.ShutdownFile); err == nil {
			return nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
}

func inspectPID(p Paths) (Status, error) {
	if err := validatePaths(p); err != nil {
		return Status{}, err
	}
	b, err := os.ReadFile(p.PIDFile)
	if errors.Is(err, os.ErrNotExist) {
		return Status{}, nil
	}
	if err != nil {
		return Status{}, err
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 0 {
		return Status{Stale: true}, nil
	}
	running, err := processRunning(pid)
	if err != nil {
		return Status{}, err
	}
	return Status{PID: pid, Running: running, Stale: !running}, nil
}

func removeIfPresent(path string) error {
	if err := fssecure.RejectSymlinkPath(path); err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func writeAtomic(path string, data []byte, mode os.FileMode) error {
	if err := fssecure.RejectSymlinkPath(path); err != nil {
		return err
	}
	return fssecure.WritePrivateFile(path, data)
}

func validatePaths(p Paths) error {
	for _, path := range []string{p.StateDir, p.PIDFile, p.LockFile, p.LogFile, p.ShutdownFile} {
		if path == "" {
			return errors.New("lifecycle path must not be empty")
		}
		if err := fssecure.RejectSymlinkPath(path); err != nil {
			return err
		}
	}
	return nil
}
