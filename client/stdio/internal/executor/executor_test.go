package executor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	minsherrors "minsh/client/stdio/internal/errors"
	"minsh/client/stdio/internal/models"
)

// childModeEnv marks the re-executed test binary as a process child.
const childModeEnv = "MINSH_TEST_CHILD"

func TestMain(m *testing.M) {
	if os.Getenv(childModeEnv) != "" {
		os.Exit(runChild(os.Args[1:]))
	}
	os.Exit(m.Run())
}

// runChild implements the child behaviors the tests need. The test binary is
// re-executed with MINSH_TEST_CHILD set and a mode as first argument, which
// avoids compiling a separate helper binary.
func runChild(args []string) int {
	if len(args) == 0 {
		return 2
	}
	mode, rest := args[0], args[1:]
	switch mode {
	case "print":
		for _, a := range rest {
			fmt.Println(a)
		}
		return 0
	case "exit":
		code, _ := strconv.Atoi(rest[0])
		return code
	case "streams":
		fmt.Println("stdout")
		fmt.Fprintln(os.Stderr, "stderr")
		return 0
	case "raw":
		os.Stdout.WriteString(rest[0])
		os.Stderr.WriteString(rest[1])
		return 0
	case "echo-stdin":
		buf, _ := io.ReadAll(os.Stdin)
		os.Stdout.Write(buf)
		return 0
	case "sleep":
		secs, _ := strconv.Atoi(rest[0])
		time.Sleep(time.Duration(secs) * time.Second)
		return 0
	case "sleep-write":
		// rest: <started-file> <secs> <alive-file>
		secs, _ := strconv.Atoi(rest[1])
		if err := os.WriteFile(rest[0], []byte("started"), 0o644); err != nil {
			return 3
		}
		time.Sleep(time.Duration(secs) * time.Second)
		if err := os.WriteFile(rest[2], []byte("alive"), 0o644); err != nil {
			return 4
		}
		return 0
	case "spawn-writer":
		cmd := exec.Command(os.Args[0], append([]string{"sleep-write"}, rest...)...)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Start(); err != nil {
			return 3
		}
		return 0
	default:
		return 2
	}
}

func childArgs(t *testing.T, mode string, args ...string) []string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	out := append([]string{exe, mode}, args...)
	return out
}

func childEnv() map[string]string {
	return map[string]string{childModeEnv: "1"}
}

func defaultRequest(argv []string, cwd string) *models.RunRequest {
	return &models.RunRequest{
		Argv:        argv,
		Cwd:         cwd,
		Env:         childEnv(),
		Timeout:     30,
		StdoutLimit: 1024 * 1024,
		StderrLimit: 1024 * 1024,
	}
}

func TestProcessSuccessAndNonzeroExitAreExitOutcomes(t *testing.T) {
	cwd := t.TempDir()
	var mu sync.Mutex
	audits := make([]*models.AuditRecord, 0, 2)
	sink := func(r *models.AuditRecord) {
		mu.Lock()
		audits = append(audits, r)
		mu.Unlock()
	}

	result, err := Run(context.Background(), defaultRequest(childArgs(t, "print", "ok"), cwd), sink)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if result.Outcome != models.OutcomeExit || result.ExitCode == nil || *result.ExitCode != 0 {
		t.Fatalf("outcome = %q, exit = %v", result.Outcome, result.ExitCode)
	}
	if result.Stdout != "ok\n" {
		t.Errorf("stdout = %q", result.Stdout)
	}
	if len(audits) != 1 || audits[0].Outcome != models.OutcomeExit || audits[0].ExitCode == nil || *audits[0].ExitCode != 0 {
		t.Fatalf("audits = %+v", audits)
	}

	failed, err := Run(context.Background(), defaultRequest(childArgs(t, "exit", "7"), cwd), nil)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if failed.Outcome != models.OutcomeExit || failed.ExitCode == nil || *failed.ExitCode != 7 {
		t.Fatalf("outcome = %q, exit = %v", failed.Outcome, failed.ExitCode)
	}
}

func TestNormalExitDoesNotTerminateFinishedProcess(t *testing.T) {
	cwd := t.TempDir()
	orig := terminateProcessTree
	var called int32
	terminateProcessTree = func(cmd *exec.Cmd, job *processJob, exited chan processExit) error {
		atomic.StoreInt32(&called, 1)
		return nil
	}
	defer func() { terminateProcessTree = orig }()

	result, err := Run(context.Background(), defaultRequest(childArgs(t, "print", "done"), cwd), nil)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if result.Outcome != models.OutcomeExit {
		t.Fatalf("outcome = %q", result.Outcome)
	}
	if atomic.LoadInt32(&called) == 1 {
		t.Error("normal completion must not terminate a finished process")
	}
}

func TestProcessSeparatesStreamsAndBoundsOutput(t *testing.T) {
	cwd := t.TempDir()
	req := defaultRequest(childArgs(t, "streams"), cwd)
	req.StdoutLimit = 4
	req.StderrLimit = 3
	result, err := Run(context.Background(), req, nil)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if result.Stdout != "stdo" {
		t.Errorf("stdout = %q", result.Stdout)
	}
	if result.Stderr != "std" {
		t.Errorf("stderr = %q", result.Stderr)
	}
	if !result.StdoutTruncated || !result.StderrTruncated {
		t.Errorf("truncated = %v/%v", result.StdoutTruncated, result.StderrTruncated)
	}
	if result.StdoutBytes <= int64(len(result.Stdout)) {
		t.Errorf("stdout_bytes = %d", result.StdoutBytes)
	}
	if result.StderrBytes <= int64(len(result.Stderr)) {
		t.Errorf("stderr_bytes = %d", result.StderrBytes)
	}
}

func TestOutputLimitBoundaries(t *testing.T) {
	cwd := t.TempDir()
	cases := []struct {
		limit     int64
		expected  string
		truncated bool
	}{
		{0, "", true},
		{4, "abcd", true},
		{5, "abcde", false},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("limit%d", tc.limit), func(t *testing.T) {
			req := defaultRequest(childArgs(t, "raw", "abcde", "12345"), cwd)
			req.StdoutLimit = tc.limit
			req.StderrLimit = tc.limit
			result, err := Run(context.Background(), req, nil)
			if err != nil {
				t.Fatalf("run: %v", err)
			}
			if result.Stdout != tc.expected {
				t.Errorf("stdout = %q", result.Stdout)
			}
			if result.Stderr != "12345"[:tc.limit] {
				t.Errorf("stderr = %q", result.Stderr)
			}
			if result.StdoutTruncated != tc.truncated || result.StderrTruncated != tc.truncated {
				t.Errorf("truncated = %v/%v", result.StdoutTruncated, result.StderrTruncated)
			}
			if result.StdoutBytes != 5 || result.StderrBytes != 5 {
				t.Errorf("bytes = %d/%d", result.StdoutBytes, result.StderrBytes)
			}
		})
	}
}

func TestProcessWritesInitialStdin(t *testing.T) {
	cwd := t.TempDir()
	req := defaultRequest(childArgs(t, "echo-stdin"), cwd)
	stdin := "input"
	req.Stdin = &stdin
	result, err := Run(context.Background(), req, nil)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if result.Stdout != "input" {
		t.Errorf("stdout = %q", result.Stdout)
	}
}

func TestProcessTimeoutTerminatesChild(t *testing.T) {
	cwd := t.TempDir()
	req := defaultRequest(childArgs(t, "sleep", "60"), cwd)
	req.Timeout = 0.05
	result, err := Run(context.Background(), req, nil)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if result.Outcome != models.OutcomeTimeout {
		t.Fatalf("outcome = %q", result.Outcome)
	}
	if result.ExitCode != nil {
		t.Fatalf("exit_code = %v", *result.ExitCode)
	}
	if result.DurationMs > 4000 {
		t.Errorf("duration = %f ms", result.DurationMs)
	}
}

func TestTimeoutCoversBlockedInitialStdin(t *testing.T) {
	cwd := t.TempDir()
	req := defaultRequest(childArgs(t, "sleep", "60"), cwd)
	big := strings.Repeat("x", 32*1024*1024)
	req.Stdin = &big
	req.Timeout = 0.1
	started := time.Now()
	result, err := Run(context.Background(), req, nil)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if result.Outcome != models.OutcomeTimeout {
		t.Fatalf("outcome = %q", result.Outcome)
	}
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Errorf("elapsed = %v", elapsed)
	}
}

func TestDeadlineCoversDescendantOutputAfterParentExit(t *testing.T) {
	for _, cancelContext := range []bool{false, true} {
		t.Run(fmt.Sprintf("cancel=%v", cancelContext), func(t *testing.T) {
			cwd := t.TempDir()
			startedFile, aliveFile := filepath.Join(cwd, "started"), filepath.Join(cwd, "alive")
			req := defaultRequest(childArgs(t, "spawn-writer", startedFile, "2", aliveFile), cwd)
			req.Env["GORACE"] = "atexit_sleep_ms=0"
			req.Timeout = 0.5
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if cancelContext {
				req.Timeout = 30
				timer := time.AfterFunc(500*time.Millisecond, cancel)
				defer timer.Stop()
			}
			started := time.Now()
			result, err := Run(ctx, req, nil)
			if cancelContext {
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("expected cancellation, got %v", err)
				}
			} else if err != nil || result.Outcome != models.OutcomeTimeout {
				t.Fatalf("expected timeout, got %+v, %v", result, err)
			}
			if time.Since(started) > 1800*time.Millisecond {
				t.Fatal("deadline did not cover descendant output")
			}
			if _, err := os.Stat(startedFile); err != nil {
				t.Fatalf("descendant did not start: %v", err)
			}
			time.Sleep(time.Until(started.Add(2500 * time.Millisecond)))
			if _, err := os.Stat(aliveFile); !os.IsNotExist(err) {
				t.Fatalf("descendant survived termination: %v", err)
			}
		})
	}
}

func TestContextCancellationTerminatesChild(t *testing.T) {
	cwd := t.TempDir()
	startedFile := filepath.Join(cwd, "started")
	aliveFile := filepath.Join(cwd, "alive")
	req := defaultRequest(childArgs(t, "sleep-write", startedFile, "60", aliveFile), cwd)

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, err := Run(ctx, req, nil)
		errCh <- err
	}()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(startedFile); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	err := <-errCh
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	time.Sleep(100 * time.Millisecond)
	if _, err := os.Stat(aliveFile); err == nil {
		t.Error("child kept running after cancellation")
	}
}

func TestLaunchAndCwdFailuresAreDomainErrors(t *testing.T) {
	cwd := t.TempDir()
	missing := filepath.Join(cwd, "missing-executable")
	_, err := Run(context.Background(), defaultRequest([]string{missing}, cwd), nil)
	var execErr *minsherrors.ProcessExecutionError
	if !errors.As(err, &execErr) {
		t.Fatalf("expected ProcessExecutionError, got %v", err)
	}
	if !strings.Contains(err.Error(), "Process launch failed:") {
		t.Errorf("message = %q", err.Error())
	}

	missingCwd := filepath.Join(cwd, "missing")
	_, err = Run(context.Background(), defaultRequest(childArgs(t, "print", "x"), missingCwd), nil)
	if !errors.As(err, &execErr) {
		t.Fatalf("expected ProcessExecutionError, got %v", err)
	}
}

func TestValidationRejectsInvalidRequests(t *testing.T) {
	cwd := t.TempDir()
	cases := []struct {
		name   string
		mutate func(req *models.RunRequest)
		want   string
	}{
		{"empty argv", func(req *models.RunRequest) { req.Argv = nil }, "argv must not be empty"},
		{"zero timeout", func(req *models.RunRequest) { req.Timeout = 0 }, "timeout must be positive"},
		{"negative timeout", func(req *models.RunRequest) { req.Timeout = -1 }, "timeout must be positive"},
		{"negative stdout limit", func(req *models.RunRequest) { req.StdoutLimit = -1 }, "output limits must not be negative"},
		{"negative stderr limit", func(req *models.RunRequest) { req.StderrLimit = -1 }, "output limits must not be negative"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := defaultRequest(childArgs(t, "print", "ok"), cwd)
			tc.mutate(req)
			_, err := Run(context.Background(), req, nil)
			var inputErr *minsherrors.InvalidInputError
			if !errors.As(err, &inputErr) {
				t.Fatalf("expected InvalidInputError, got %v", err)
			}
			if err.Error() != tc.want {
				t.Errorf("message = %q, want %q", err.Error(), tc.want)
			}
		})
	}
}
