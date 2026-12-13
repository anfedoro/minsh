package tunnel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"minsh/client/internal/localservice"
	"minsh/client/internal/registry"
	"minsh/client/internal/v2"
)

type statusErr int

func (e statusErr) Error() string   { return "status" }
func (e statusErr) StatusCode() int { return int(e) }

func TestClassifyDialErrorOnlyAuthStatusesAreTerminal(t *testing.T) {
	for _, tc := range []struct {
		status int
		auth   bool
	}{{401, true}, {403, true}, {404, true}, {500, false}} {
		err := ClassifyDialError(statusErr(tc.status))
		var auth *AuthError
		if errors.As(err, &auth) != tc.auth {
			t.Fatalf("status %d classified as %T", tc.status, err)
		}
	}
}

func TestRuntimeMetricsRemainBoundedAndExposeCounters(t *testing.T) {
	metrics := NewRuntimeMetrics()
	metrics.recordBundleReceived(3)
	metrics.recordMessageWritten()
	metrics.recordMessageRead()
	metrics.recordBundleSent(2)
	metrics.setActiveLocalBridges(4)
	metrics.setOutboundQueueDepth(5)
	for i := 0; i < metricsBundleSampleLimit+10; i++ {
		metrics.recordBundleSent(1)
	}

	snapshot := metrics.Snapshot()
	if snapshot.MCPMessagesReceived != 3 || snapshot.MCPMessagesWritten != 1 || snapshot.MCPMessagesRead != 1 || snapshot.MCPMessagesSent != metricsBundleSampleLimit+12 {
		t.Fatalf("unexpected metrics counters: %+v", snapshot)
	}
	if snapshot.WebSocketBundlesReceived != 1 || snapshot.WebSocketBundlesSent != metricsBundleSampleLimit+11 {
		t.Fatalf("unexpected bundle counters: %+v", snapshot)
	}
	if snapshot.ActiveLocalBridges != 4 || snapshot.OutboundQueueDepth != 5 || len(snapshot.MessagesPerBundle) != metricsBundleSampleLimit {
		t.Fatalf("unexpected bounded gauges/sample length: %+v", snapshot)
	}
}

func TestRunForeverReportsTerminalAuthWithoutLeakingDetails(t *testing.T) {
	var output bytes.Buffer
	e := New(nil, Config{Output: &output})
	err := e.RunForever(context.Background(), dialerFunc(func(context.Context) (Conn, error) {
		return nil, statusErr(401)
	}), nil)
	var auth *AuthError
	if err == nil || !errors.As(err, &auth) {
		t.Fatalf("RunForever() error=%v, want AuthError", err)
	}
	if got := output.String(); got != "MINSH tunnel authentication failed (HTTP 401); run login first.\n" {
		t.Fatalf("operator output=%q", got)
	}
}

type dialerFunc func(context.Context) (Conn, error)

func (f dialerFunc) Dial(ctx context.Context) (Conn, error) { return f(ctx) }

func TestBackoffCapsAndAddsBoundedJitter(t *testing.T) {
	if got := (Backoff{Attempt: 20}).Delay(); got != 30*time.Second {
		t.Fatalf("delay=%v", got)
	}
	if got := (Backoff{Attempt: 1, Jitter: func(d time.Duration) time.Duration { return d + time.Second }}).Delay(); got != 2*time.Second {
		t.Fatalf("jitter=%v", got)
	}
}

var _ Conn = (*fakeConn)(nil)

type fakeConn struct {
	mu            sync.Mutex
	reads         int
	writes        [][]byte
	receiveLimits *v2.ReceiveLimits
}

func (f *fakeConn) Read(ctx context.Context) ([]byte, error) {
	f.mu.Lock()
	f.reads++
	n := f.reads
	f.mu.Unlock()
	if n == 1 {
		return json.Marshal(v2.HelloAck{V: 2, Type: "hello_ack", ProtocolVersion: 2, ReceiveLimits: f.receiveLimits})
	}
	if n == 2 {
		return json.Marshal(v2.InventoryAck{V: 2, Type: "service_inventory_ack", Services: []v2.ServiceChannelMapping{}})
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestRunKeepsConfiguredLimitsAcrossGenerations(t *testing.T) {
	r, err := registry.New([]registry.Endpoint{testEndpoint{}})
	if err != nil {
		t.Fatal(err)
	}
	e := New(r, Config{MaxBundleMessages: 8, MaxBundleBytes: 1024})
	c := &fakeConn{receiveLimits: &v2.ReceiveLimits{MaxBundleMessages: 1, MaxBundleBytes: 64}}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_ = e.Run(ctx, c)
	if e.Config.MaxBundleMessages != 8 || e.Config.MaxBundleBytes != 1024 {
		t.Fatalf("configured limits changed after run: messages=%d bytes=%d", e.Config.MaxBundleMessages, e.Config.MaxBundleBytes)
	}
}

func TestOutputQueueFullReportsChannelErrorBestEffort(t *testing.T) {
	r, err := registry.New([]registry.Endpoint{testEndpoint{}})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Start(); err != nil {
		t.Fatal(err)
	}
	defer r.Stop()
	e := New(r, Config{ControlQueueDepth: 1})
	gen := r.Generation().ID
	if err := e.reportOutputError(gen, "svc", v2.Error(v2.QueueFull)); err != nil {
		t.Fatal(err)
	}
	raw := <-e.control
	if _, err := v2.ValidateChannelError(raw.frame); err != nil {
		t.Fatalf("reported output error is invalid: %v", err)
	}
}

func TestOutputQueueFullPropagatesWhenControlQueueCannotReport(t *testing.T) {
	r, err := registry.New([]registry.Endpoint{testEndpoint{}})
	if err != nil {
		t.Fatal(err)
	}
	e := New(r, Config{ControlQueueDepth: 1})
	if err := e.EnqueueControl([]byte("already full")); err != nil {
		t.Fatal(err)
	}
	if err := e.reportOutputError(r.Generation().ID, "svc", v2.Error(v2.QueueFull)); err == nil {
		t.Fatal("expected terminal error when output error cannot enter control queue")
	}
}

func TestDispatchPropagatesControlQueueOverflow(t *testing.T) {
	r, err := registry.New([]registry.Endpoint{testEndpoint{}})
	if err != nil {
		t.Fatal(err)
	}
	e := New(r, Config{ControlQueueDepth: 1})
	if err := e.EnqueueControl([]byte("already full")); err != nil {
		t.Fatal(err)
	}
	err = e.dispatch(v2.MessageEnvelope{Channel: "unknown", Payload: json.RawMessage(`{"id":1}`)})
	if err == nil {
		t.Fatal("dispatch silently continued after control queue overflow")
	}
}
func (f *fakeConn) Write(_ context.Context, frame []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writes = append(f.writes, append([]byte(nil), frame...))
	return nil
}
func (*fakeConn) Ping(context.Context) error { return nil }
func (*fakeConn) Close() error               { return nil }

type testEndpoint struct{}

func (testEndpoint) Endpoint() localservice.Endpoint {
	return localservice.Endpoint{LocalID: "svc", Name: "svc"}
}
func (testEndpoint) Start() error        { return nil }
func (testEndpoint) Stop() error         { return nil }
func (testEndpoint) Submit([]byte) error { return nil }

func TestRunPerformsHelloInventoryAndUsesOneWriter(t *testing.T) {
	r, err := registry.New([]registry.Endpoint{testEndpoint{}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	c := &fakeConn{}
	var output bytes.Buffer
	err = New(r, Config{Hello: v2.Hello{Client: map[string]string{"name": "test"}}, Output: &output}).Run(ctx, c)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Run() error=%v", err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.writes) < 2 {
		t.Fatalf("writes=%d, want hello and inventory", len(c.writes))
	}
	var hello, inventory int
	for _, raw := range c.writes {
		var frame map[string]any
		_ = json.Unmarshal(raw, &frame)
		if frame["type"] == "hello" {
			hello++
		}
		if frame["type"] == "service_inventory" {
			inventory++
		}
	}
	if hello != 1 || inventory != 1 {
		t.Fatalf("handshake frames hello=%d inventory=%d", hello, inventory)
	}
	if got := output.String(); got != "Connected to MINSH V2; inventory published (1 service(s)).\n" {
		t.Fatalf("operator output=%q", got)
	}
}

type writerTestConn struct {
	writes chan []byte
}

func (c *writerTestConn) Read(context.Context) ([]byte, error) {
	return nil, errors.New("unexpected read")
}
func (c *writerTestConn) Write(_ context.Context, frame []byte) error {
	c.writes <- append([]byte(nil), frame...)
	return nil
}
func (*writerTestConn) Ping(context.Context) error { return nil }
func (*writerTestConn) Close() error               { return nil }

func TestWriterDrainsQueuedControlBeforeData(t *testing.T) {
	e := New(nil, Config{ControlQueueDepth: 2, DataQueueDepth: 2})
	if err := e.EnqueueControl([]byte("control")); err != nil {
		t.Fatal(err)
	}
	if err := e.enqueue(e.data, []byte("data"), true); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	conn := &writerTestConn{writes: make(chan []byte, 2)}
	done := make(chan error, 1)
	go e.writer(ctx, conn, done)

	if got := string(<-conn.writes); got != "control" {
		t.Fatalf("first frame=%q, want control", got)
	}
	if got := string(<-conn.writes); got != "data" {
		t.Fatalf("second frame=%q, want data", got)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("writer error=%v, want context canceled", err)
	}
}

func TestWriterWakesForControlAfterEmptyWait(t *testing.T) {
	e := New(nil, Config{ControlQueueDepth: 1, DataQueueDepth: 1})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	conn := &writerTestConn{writes: make(chan []byte, 1)}
	done := make(chan error, 1)
	go e.writer(ctx, conn, done)

	if err := e.EnqueueControl([]byte("control")); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-conn.writes:
		if string(got) != "control" {
			t.Fatalf("frame=%q, want control", got)
		}
	case <-time.After(time.Second):
		t.Fatal("writer did not send control frame after waiting on empty queues")
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("writer error=%v, want context canceled", err)
	}
}

func TestWriterRepeatedEmptyWaitControlWake(t *testing.T) {
	for i := 0; i < 100; i++ {
		e := New(nil, Config{ControlQueueDepth: 1, DataQueueDepth: 1})
		ctx, cancel := context.WithCancel(context.Background())
		conn := &writerTestConn{writes: make(chan []byte, 1)}
		done := make(chan error, 1)
		go e.writer(ctx, conn, done)

		if err := e.EnqueueControl([]byte("control")); err != nil {
			t.Fatalf("iteration %d: enqueue control: %v", i, err)
		}
		select {
		case got := <-conn.writes:
			if string(got) != "control" {
				t.Fatalf("iteration %d: frame=%q, want control", i, got)
			}
		case <-time.After(time.Second):
			cancel()
			t.Fatalf("iteration %d: writer did not wake for control", i)
		}
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("iteration %d: writer error=%v, want context canceled", i, err)
		}
	}
}
