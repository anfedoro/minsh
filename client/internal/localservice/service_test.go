package localservice

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"minsh/client/internal/procutil"
)

func TestHelperProcess(t *testing.T) {
	if os.Getenv("LOCALSERVICE_HELPER") != "1" {
		return
	}
	mode := os.Getenv("LOCALSERVICE_MODE")
	if path := os.Getenv("LOCALSERVICE_PID_FILE"); path != "" {
		_ = os.WriteFile(path, []byte(strconv.Itoa(os.Getpid())), 0600)
	}
	if mode == "malformed" {
		fmt.Fprintln(os.Stdout, "not-json")
		_ = os.Stdout.Sync()
		select {}
	}
	if mode == "scalar" || mode == "array" {
		if mode == "scalar" {
			fmt.Fprintln(os.Stdout, "1")
		} else {
			fmt.Fprintln(os.Stdout, "[]")
		}
		_ = os.Stdout.Sync()
		select {}
	}
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		line := scanner.Bytes()
		var request map[string]any
		if json.Unmarshal(line, &request) != nil {
			continue
		}
		if mode == "stderr" {
			fmt.Fprintln(os.Stderr, "diagnostic only")
		}
		if mode == "reverse" {
			id, _ := request["id"].(float64)
			go func() {
				time.Sleep(time.Duration(200-int(id)*50) * time.Millisecond)
				fmt.Fprintf(os.Stdout, "{\"id\":%d}\n", int(id))
				_ = os.Stdout.Sync()
			}()
			continue
		}
		fmt.Fprintf(os.Stdout, "{\"id\":%v}\n", request["id"])
		_ = os.Stdout.Sync()
	}
	return
}

func helperCommand(mode, pidFile string) []string {
	return []string{os.Args[0], "-test.run=TestHelperProcess", "--"}
}

func helperConfig(t *testing.T, mode string, handler MessageHandler) Config {
	t.Helper()
	return Config{LocalID: "svc", Command: helperCommand(mode, ""), Env: map[string]string{"LOCALSERVICE_HELPER": "1", "LOCALSERVICE_MODE": mode}, QueueDepth: 8, Grace: 200 * time.Millisecond, OnMessage: handler}
}

func TestServiceReverseCompletionAndSingleWriter(t *testing.T) {
	var mu sync.Mutex
	var got []int
	done := make(chan struct{}, 10)
	s, err := New(helperConfig(t, "reverse", func(_ string, payload []byte) {
		var v struct {
			ID int `json:"id"`
		}
		_ = json.Unmarshal(payload, &v)
		mu.Lock()
		got = append(got, v.ID)
		mu.Unlock()
		done <- struct{}{}
	}))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	defer s.Stop()
	for i := 1; i <= 3; i++ {
		if err := s.SubmitJSON(map[string]int{"id": i}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 3; i++ {
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for response")
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join([]string{strconv.Itoa(got[0]), strconv.Itoa(got[1]), strconv.Itoa(got[2])}, ",") != "3,2,1" {
		t.Fatalf("completion order=%v", got)
	}
}

func TestServiceStartupTimeoutCleansLateProcessAndAllowsRestart(t *testing.T) {
	originalStarter := startProcess
	var calls atomic.Int32
	var observedGrace time.Duration
	startProcess = func(ctx context.Context, command []string, options procutil.Options) (*procutil.Process, error) {
		observedGrace = options.Grace
		if calls.Add(1) == 1 {
			process, err := procutil.Start(command, options)
			if err != nil {
				return nil, err
			}
			<-ctx.Done()
			return process, nil
		}
		return procutil.StartContext(ctx, command, options)
	}
	t.Cleanup(func() { startProcess = originalStarter })

	pidFile := filepath.Join(t.TempDir(), "startup-timeout.pid")
	cfg := helperConfig(t, "stderr", nil)
	cfg.Env["LOCALSERVICE_PID_FILE"] = pidFile
	cfg.StartupTimeout = 25 * time.Millisecond
	cfg.Grace = 350 * time.Millisecond
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Start(); err == nil {
		t.Fatal("startup timeout unexpectedly succeeded")
	} else if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("startup error=%v, want context deadline exceeded", err)
	}
	if state, reason := s.State(); state != StateFailed || reason != "STARTUP_TIMEOUT" {
		t.Fatalf("state=%s reason=%s, want failed/STARTUP_TIMEOUT", state, reason)
	}
	s.mu.RLock()
	generation := s.generation
	s.mu.RUnlock()
	if generation != nil || observedGrace != cfg.Grace {
		t.Fatalf("generation=%v grace=%s, want nil/%s", generation, observedGrace, cfg.Grace)
	}
	deadline := time.Now().Add(time.Second)
	for {
		data, readErr := os.ReadFile(pidFile)
		if readErr == nil {
			pid, parseErr := strconv.Atoi(string(data))
			if parseErr != nil {
				t.Fatal(parseErr)
			}
			assertProcessGone(t, pid)
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("child pid file was not created: %v", readErr)
		}
		time.Sleep(time.Millisecond)
	}
	if err := s.Start(); err != nil {
		t.Fatalf("restart after timeout: %v", err)
	}
	defer s.Stop()
	if state, _ := s.State(); state != StateReady {
		t.Fatalf("restart state=%s, want %s", state, StateReady)
	}
}

func TestServiceBecomesReadyBeforeStartupTimeout(t *testing.T) {
	cfg := helperConfig(t, "stderr", nil)
	cfg.StartupTimeout = time.Second
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	defer s.Stop()
	if state, _ := s.State(); state != StateReady {
		t.Fatalf("state=%s, want %s", state, StateReady)
	}
}

func TestServiceSingleWriterPreservesSubmissionOrder(t *testing.T) {
	var mu sync.Mutex
	var got []int
	done := make(chan struct{}, 3)
	s, err := New(helperConfig(t, "order", func(_ string, payload []byte) {
		var v struct {
			ID int `json:"id"`
		}
		_ = json.Unmarshal(payload, &v)
		mu.Lock()
		got = append(got, v.ID)
		mu.Unlock()
		done <- struct{}{}
	}))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	defer s.Stop()
	for i := 1; i <= 3; i++ {
		if err := s.SubmitJSON(map[string]int{"id": i}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 3; i++ {
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for ordered response")
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join([]string{strconv.Itoa(got[0]), strconv.Itoa(got[1]), strconv.Itoa(got[2])}, ",") != "1,2,3" {
		t.Fatalf("wire order=%v", got)
	}
}

func TestServiceMalformedStdoutAndStderrIsolation(t *testing.T) {
	failed := make(chan string, 1)
	cfg := helperConfig(t, "malformed", nil)
	cfg.OnFailure = func(_ string, reason string) { failed <- reason }
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	select {
	case reason := <-failed:
		if reason != "MALFORMED_STDOUT" {
			t.Fatalf("reason=%s", reason)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("missing malformed stdout failure")
	}
	_ = s.Stop()

	received := make(chan struct{}, 1)
	cfg = helperConfig(t, "stderr", func(string, []byte) { received <- struct{}{} })
	s, err = New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	defer s.Stop()
	if err := s.SubmitJSON(map[string]int{"id": 1}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-received:
	case <-time.After(2 * time.Second):
		t.Fatal("stderr affected stdout response")
	}
}

func TestServiceQueueFullAndShutdownCleansChild(t *testing.T) {
	queued, err := New(Config{Command: []string{"unused"}, QueueDepth: 1})
	if err != nil {
		t.Fatal(err)
	}
	queued.mu.Lock()
	queued.state = StateReady
	queued.generation = &serviceGeneration{queue: make(chan []byte, 1), stop: make(chan struct{})}
	queued.mu.Unlock()
	if err := queued.Submit([]byte(`{"id":1}`)); err != nil {
		t.Fatal(err)
	}
	if err := queued.Submit([]byte(`{"id":2}`)); err != ErrQueueFull {
		t.Fatalf("queue error=%v", err)
	}

	pidFile := filepath.Join(t.TempDir(), "child.pid")
	cfg := helperConfig(t, "stderr", nil)
	cfg.QueueDepth = 1
	cfg.Env["LOCALSERVICE_PID_FILE"] = pidFile
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	// The helper emits no response dependency; repeated submissions still prove
	// the public non-blocking bound even when the writer is busy.
	for i := 0; i < 100; i++ {
		_ = s.SubmitJSON(map[string]int{"id": i})
	}
	if err := s.Stop(); err != nil {
		t.Fatal(err)
	}
	if state, _ := s.State(); state != StateStopped {
		t.Fatalf("state=%s", state)
	}
	if data, err := os.ReadFile(pidFile); err == nil {
		pid, parseErr := strconv.Atoi(string(data))
		if parseErr != nil {
			t.Fatal(parseErr)
		}
		assertProcessGone(t, pid)
	}
}

func TestServiceSubmitStopDoesNotAcceptAfterStop(t *testing.T) {
	s, err := New(Config{Command: []string{"unused"}, QueueDepth: 64})
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.state = StateReady
	s.generation = &serviceGeneration{queue: make(chan []byte, 64), stop: make(chan struct{})}
	s.mu.Unlock()

	const submitters = 8
	start := make(chan struct{})
	stopSubmitting := make(chan struct{})
	var workers sync.WaitGroup
	var stopReturned atomic.Bool
	var acceptedAfterStop atomic.Int64
	for i := 0; i < submitters; i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			<-start
			for {
				select {
				case <-stopSubmitting:
					return
				default:
				}
				if err := s.Submit([]byte(`{"id":1}`)); err == nil {
					if stopReturned.Load() {
						acceptedAfterStop.Add(1)
					}
				}
			}
		}()
	}
	close(start)
	time.Sleep(time.Millisecond)
	if err := s.Stop(); err != nil {
		t.Fatal(err)
	}
	stopReturned.Store(true)
	close(stopSubmitting)
	workers.Wait()
	if accepted := acceptedAfterStop.Load(); accepted != 0 {
		t.Fatalf("accepted %d payloads after stop", accepted)
	}
}

func TestServiceRejectsNonObjectPayloads(t *testing.T) {
	s, err := New(helperConfig(t, "order", nil))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	defer s.Stop()
	for _, payload := range []string{"1", "[]", "null", `"text"`} {
		if err := s.Submit([]byte(payload)); err == nil {
			t.Fatalf("payload %s was accepted", payload)
		}
	}
}

func TestServiceRejectsNonObjectStdoutFrames(t *testing.T) {
	for _, mode := range []string{"scalar", "array"} {
		t.Run(mode, func(t *testing.T) {
			failed := make(chan string, 1)
			cfg := helperConfig(t, mode, nil)
			cfg.OnFailure = func(_ string, reason string) { failed <- reason }
			s, err := New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Start(); err != nil {
				t.Fatal(err)
			}
			defer s.Stop()
			select {
			case reason := <-failed:
				if reason != "MALFORMED_STDOUT" {
					t.Fatalf("reason=%s", reason)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("missing non-object stdout failure")
			}
		})
	}
}

func TestServiceStopDiscardsGenerationQueueBeforeRestart(t *testing.T) {
	s, err := New(helperConfig(t, "stderr", nil))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	s.mu.RLock()
	old := s.generation
	s.mu.RUnlock()
	old.queue <- []byte(`{"id":99}`)
	if err := s.Stop(); err != nil {
		t.Fatal(err)
	}
	if len(old.queue) != 0 {
		t.Fatalf("old generation queue retained %d payloads", len(old.queue))
	}
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	defer s.Stop()
	s.mu.RLock()
	newGeneration := s.generation
	s.mu.RUnlock()
	if old == newGeneration {
		t.Fatal("restart reused the stopped generation")
	}
	if len(newGeneration.queue) != 0 {
		t.Fatalf("new generation replayed %d stale payloads", len(newGeneration.queue))
	}
}

func TestServiceConcurrentStartStopIsSerialized(t *testing.T) {
	s, err := New(helperConfig(t, "stderr", nil))
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			_ = s.Start()
		}()
		go func() {
			defer wg.Done()
			_ = s.Stop()
		}()
	}
	wg.Wait()
	if err := s.Stop(); err != nil {
		t.Fatal(err)
	}
	if state, _ := s.State(); state != StateStopped {
		t.Fatalf("state=%s", state)
	}
}
