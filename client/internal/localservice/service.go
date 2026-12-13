package localservice

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"minsh/client/internal/procutil"
)

const MaxServiceQueueDepth = 4096

type State string

const (
	StateStopped  State = "stopped"
	StateStarting State = "starting"
	StateReady    State = "transport_ready"
	StateFailed   State = "failed"
)

var ErrQueueFull = errors.New("local service queue is full")

type Endpoint struct {
	LocalID     string `json:"local_id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Transport   string `json:"transport"`
}

type MessageHandler func(serviceID string, payload []byte)
type FailureHandler func(serviceID string, reason string)
type OutputHandler func(message string)
type Event struct {
	LocalID    string
	Generation uint64
	Payload    []byte
}
type EventSink func(Event)

var startProcess = procutil.StartContext

type Config struct {
	LocalID        string
	Name           string
	Description    string
	Command        []string
	Env            map[string]string
	Dir            string
	QueueDepth     int
	Grace          time.Duration
	StartupTimeout time.Duration
	OnMessage      MessageHandler
	OnFailure      FailureHandler
	OnEvent        EventSink
	Output         OutputHandler
}

type Service struct {
	cfg        Config
	lifecycle  sync.Mutex
	mu         sync.RWMutex
	state      State
	reason     string
	generation *serviceGeneration
	nextGen    uint64
	eventSink  EventSink
}

type serviceGeneration struct {
	id              uint64
	eventSink       EventSink
	process         *procutil.Process
	queue           chan []byte
	stop            chan struct{}
	done            chan struct{}
	workers         sync.WaitGroup
	stopOnce        sync.Once
	processStopOnce sync.Once
	processStopErr  error
}

func New(cfg Config) (*Service, error) {
	if len(cfg.Command) == 0 {
		return nil, errors.New("local service command must not be empty")
	}
	depth := cfg.QueueDepth
	if depth <= 0 {
		depth = 64
	}
	if depth > MaxServiceQueueDepth {
		return nil, fmt.Errorf("queue depth exceeds %d", MaxServiceQueueDepth)
	}
	return &Service{cfg: cfg, state: StateStopped, eventSink: cfg.OnEvent}, nil
}

func (s *Service) SetEventSink(sink EventSink) { s.mu.Lock(); s.eventSink = sink; s.mu.Unlock() }

func (s *Service) Endpoint() Endpoint {
	return Endpoint{LocalID: s.cfg.LocalID, Name: s.cfg.Name, Description: s.cfg.Description, Transport: "stdio"}
}

func (s *Service) State() (State, string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.state, s.reason
}

func (s *Service) Start() error {
	s.lifecycle.Lock()
	defer s.lifecycle.Unlock()

	s.mu.Lock()
	if s.state == StateReady || s.state == StateStarting {
		s.mu.Unlock()
		return nil
	}
	s.state, s.reason = StateStarting, ""
	g := &serviceGeneration{queue: make(chan []byte, s.queueDepth()), stop: make(chan struct{}), done: make(chan struct{}), eventSink: s.eventSink}
	s.nextGen++
	g.id = s.nextGen
	s.generation = g
	s.mu.Unlock()
	startCtx := context.Background()
	var cancel context.CancelFunc
	if s.cfg.StartupTimeout > 0 {
		startCtx, cancel = context.WithTimeout(startCtx, s.cfg.StartupTimeout)
		defer cancel()
	}
	p, err := startProcess(startCtx, s.cfg.Command, procutil.Options{Env: s.cfg.Env, Dir: s.cfg.Dir, Grace: s.cfg.Grace})
	if ctxErr := startCtx.Err(); ctxErr != nil {
		err = ctxErr
	}
	if err != nil {
		if p != nil {
			_ = p.Stop()
		}
		reason := "START_FAILED"
		if errors.Is(err, context.DeadlineExceeded) {
			reason = "STARTUP_TIMEOUT"
		}
		s.fail(g, reason)
		drainQueue(g.queue)
		s.mu.Lock()
		if s.generation == g {
			s.generation = nil
		}
		s.mu.Unlock()
		s.emit("Local service %q failed: %s", s.cfg.LocalID, reason)
		return err
	}
	g.process = p
	s.mu.Lock()
	s.state = StateReady
	s.mu.Unlock()
	s.emit("Local service %q started.", s.cfg.LocalID)
	g.workers.Add(1)
	go s.writeLoop(g, p.Stdin())
	g.workers.Add(2)
	go s.readLoop(g, p.Stdout())
	go s.drainStderr(g, p.Stderr())
	g.workers.Add(1)
	go s.waitLoop(g)
	return nil
}

func (s *Service) queueDepth() int {
	depth := s.cfg.QueueDepth
	if depth <= 0 {
		return 64
	}
	return depth
}

func (s *Service) Submit(payload []byte) error {
	if !isJSONObject(payload) {
		return errors.New("payload must be a JSON object")
	}
	s.mu.Lock()
	ready := s.state == StateReady
	g := s.generation
	if !ready {
		s.mu.Unlock()
		return errors.New("local service is unavailable")
	}
	copyPayload := append([]byte(nil), bytes.TrimSpace(payload)...)
	select {
	case g.queue <- copyPayload:
		s.mu.Unlock()
		return nil
	case <-g.stop:
		s.mu.Unlock()
		return errors.New("local service is stopping")
	default:
		s.mu.Unlock()
		return ErrQueueFull
	}
}

func (s *Service) SubmitJSON(value any) error {
	payload, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return s.Submit(payload)
}

func (s *Service) writeLoop(g *serviceGeneration, writer io.WriteCloser) {
	defer g.workers.Done()
	defer writer.Close()
	for {
		select {
		case payload := <-g.queue:
			if _, err := writer.Write(append(payload, '\n')); err != nil {
				s.fail(g, "STDIO_WRITE_FAILED")
				return
			}
		case <-g.stop:
			return
		}
	}
}

func (s *Service) readLoop(g *serviceGeneration, reader io.ReadCloser) {
	defer g.workers.Done()
	defer reader.Close()
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 4096), 16*1024*1024)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		if !isJSONObject(line) {
			s.fail(g, "MALFORMED_STDOUT")
			return
		}
		if s.cfg.OnMessage != nil {
			s.cfg.OnMessage(s.cfg.LocalID, append([]byte(nil), line...))
		}
		sink := g.eventSink
		if sink != nil {
			sink(Event{LocalID: s.cfg.LocalID, Generation: g.id, Payload: append([]byte(nil), line...)})
		}
	}
	if err := scanner.Err(); err != nil && !isClosed(g.stop) {
		s.fail(g, "STDOUT_READ_FAILED")
		return
	}
	if !isClosed(g.stop) {
		s.fail(g, "STDIO_EOF")
	}
}

func (s *Service) drainStderr(g *serviceGeneration, reader io.ReadCloser) {
	defer g.workers.Done()
	defer reader.Close()
	_, _ = io.Copy(io.Discard, reader)
}

func (s *Service) waitLoop(g *serviceGeneration) {
	if err := g.process.Wait(); err != nil {
		s.fail(g, "PROCESS_EXITED")
	}
	close(g.done)
	g.workers.Done()
}

func (s *Service) fail(g *serviceGeneration, reason string) {
	s.mu.Lock()
	if s.generation != g || s.state == StateFailed || s.state == StateStopped {
		s.mu.Unlock()
		return
	}
	s.state, s.reason = StateFailed, reason
	s.requestStopLocked(g)
	s.mu.Unlock()
	if s.cfg.OnFailure != nil {
		s.cfg.OnFailure(s.cfg.LocalID, reason)
	}
	s.emit("Local service %q failed: %s", s.cfg.LocalID, reason)
}

func (s *Service) emit(format string, args ...any) {
	if s.cfg.Output != nil {
		s.cfg.Output(fmt.Sprintf(format, args...))
	}
}

func (s *Service) Stop() error {
	s.lifecycle.Lock()
	defer s.lifecycle.Unlock()

	s.mu.Lock()
	if s.state == StateStopped {
		s.mu.Unlock()
		return nil
	}
	s.state = StateStopped
	g := s.generation
	if g != nil {
		s.requestStopLocked(g)
	}
	s.mu.Unlock()
	if g == nil {
		return nil
	}
	err := g.stopProcess()
	drainQueue(g.queue)
	g.workers.Wait()
	drainQueue(g.queue)
	s.mu.Lock()
	if s.generation == g {
		s.generation = nil
	}
	s.mu.Unlock()
	return err
}

func (s *Service) requestStopLocked(g *serviceGeneration) {
	g.stopOnce.Do(func() { close(g.stop) })
	go func() { _ = g.stopProcess() }()
}

func (g *serviceGeneration) stopProcess() error {
	if g.process == nil {
		return nil
	}
	g.processStopOnce.Do(func() { g.processStopErr = g.process.Stop() })
	return g.processStopErr
}

func drainQueue(queue chan []byte) {
	for {
		select {
		case <-queue:
		default:
			return
		}
	}
}

func isJSONObject(payload []byte) bool {
	payload = bytes.TrimSpace(payload)
	return len(payload) > 0 && payload[0] == '{' && json.Valid(payload)
}

func isClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}
