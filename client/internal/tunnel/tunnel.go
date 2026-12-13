// Package tunnel implements the transport-independent V2 session engine.
package tunnel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"sync"
	"time"

	"minsh/client/internal/localservice"
	"minsh/client/internal/registry"
	"minsh/client/internal/v2"
)

type Conn interface {
	Read(context.Context) ([]byte, error)
	Write(context.Context, []byte) error
	Ping(context.Context) error
	Close() error
}

type Dialer interface {
	Dial(context.Context) (Conn, error)
}

type AuthError struct {
	Status int
	Err    error
}

func (e *AuthError) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("tunnel authentication failed (HTTP %d): %v", e.Status, e.Err)
	}
	return fmt.Sprintf("tunnel authentication failed (HTTP %d)", e.Status)
}
func (e *AuthError) Unwrap() error { return e.Err }

type HTTPStatusError interface{ StatusCode() int }

func ClassifyDialError(err error) error {
	if err == nil {
		return nil
	}
	var status HTTPStatusError
	if errors.As(err, &status) {
		code := status.StatusCode()
		if code == http.StatusUnauthorized || code == http.StatusForbidden || code == http.StatusNotFound {
			return &AuthError{Status: code, Err: err}
		}
	}
	return err
}

type Backoff struct {
	Attempt int
	Max     time.Duration
	Jitter  func(time.Duration) time.Duration
}

func (b Backoff) Delay() time.Duration {
	d := 500 * time.Millisecond
	for i := 0; i < b.Attempt && d < 30*time.Second; i++ {
		d *= 2
	}
	if d > 30*time.Second {
		d = 30 * time.Second
	}
	if b.Jitter != nil {
		return b.Jitter(d)
	}
	return d
}
func Jitter(d time.Duration) time.Duration { return d + time.Duration(rand.Int63n(int64(d/4)+1)) }

type Config struct {
	Hello             v2.Hello
	MaxBundleMessages int
	MaxBundleBytes    int
	ControlQueueDepth int
	DataQueueDepth    int
	Keepalive         func(context.Context) error
	KeepaliveInterval time.Duration
	Output            io.Writer
	Metrics           *RuntimeMetrics
}

type outbound struct {
	frame    []byte
	data     bool
	messages int
	sent     chan error
}

type Engine struct {
	Registry *registry.Registry
	Config   Config
	control  chan outbound
	data     chan outbound
	stopOnce sync.Once
	metrics  *RuntimeMetrics
	output   io.Writer
	outputMu sync.Mutex
}

// Keepalive exposes the transport heartbeat without coupling the engine to a
// concrete transport. Adapters may call it from their own timer.
func (e *Engine) Keepalive(ctx context.Context, conn Conn) error {
	if e.Config.Keepalive != nil {
		return e.Config.Keepalive(ctx)
	}
	return conn.Ping(ctx)
}

// RunForever reconnects generations until shutdown or a terminal auth error.
// rebuild is called before each attempt so callers can install fresh bridges.
func (e *Engine) RunForever(ctx context.Context, dialer Dialer, rebuild func() error) error {
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			if errors.Is(err, context.Canceled) {
				e.operator("Shutdown requested; closing runtime.")
			}
			return err
		}
		if rebuild != nil {
			if err := rebuild(); err != nil {
				e.operator("Local service setup failed (%T); stopping.", err)
				return err
			}
		}
		conn, err := dialer.Dial(ctx)
		if err != nil {
			err = ClassifyDialError(err)
			var auth *AuthError
			if errors.As(err, &auth) {
				e.operator("MINSH tunnel authentication failed (HTTP %d); run login first.", auth.Status)
				return err
			}
		} else {
			err = e.Run(ctx, conn)
			if err == nil {
				return nil
			}
		}
		if ctx.Err() != nil {
			if errors.Is(ctx.Err(), context.Canceled) {
				e.operator("Shutdown requested; closing runtime.")
			}
			return ctx.Err()
		}
		d := (Backoff{Attempt: attempt}).Delay()
		var closed *WebSocketCloseError
		if errors.As(err, &closed) {
			e.operator("MINSH V2 connection closed by peer (code %d); retrying in about %.1fs.", closed.Code, d.Seconds())
		} else {
			e.operator("MINSH V2 connection unavailable (%T); retrying in about %.1fs.", err, d.Seconds())
		}
		timer := time.NewTimer(Jitter(d))
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			if errors.Is(ctx.Err(), context.Canceled) {
				e.operator("Shutdown requested; closing runtime.")
			}
			return ctx.Err()
		}
	}
}

func New(r *registry.Registry, cfg Config) *Engine {
	if cfg.MaxBundleMessages <= 0 {
		cfg.MaxBundleMessages = 32
	}
	if cfg.MaxBundleBytes <= 0 {
		cfg.MaxBundleBytes = 262144
	}
	if cfg.ControlQueueDepth <= 0 {
		cfg.ControlQueueDepth = 32
	}
	if cfg.DataQueueDepth <= 0 {
		cfg.DataQueueDepth = 256
	}
	metrics := cfg.Metrics
	if metrics == nil {
		metrics = NewRuntimeMetrics()
	}
	return &Engine{Registry: r, Config: cfg, control: make(chan outbound, cfg.ControlQueueDepth), data: make(chan outbound, cfg.DataQueueDepth), metrics: metrics, output: cfg.Output}
}

// Metrics returns a consistent bounded snapshot for local verification.
func (e *Engine) Metrics() MetricsSnapshot { return e.metrics.Snapshot() }

func (e *Engine) operator(format string, args ...any) {
	if e.output == nil {
		return
	}
	e.outputMu.Lock()
	defer e.outputMu.Unlock()
	_, _ = fmt.Fprintf(e.output, format+"\n", args...)
}

func (e *Engine) EnqueueControl(frame []byte) error { return e.enqueue(e.control, frame, false) }
func (e *Engine) EnqueueData(channel string, payload json.RawMessage) error {
	return e.enqueueData(channel, payload, e.Config.MaxBundleMessages, e.Config.MaxBundleBytes)
}

func (e *Engine) enqueueData(channel string, payload json.RawMessage, maxMessages, maxBytes int) error {
	b, err := v2.NewBundleBuilder(fmt.Sprintf("out-%d", time.Now().UnixNano()), maxMessages, maxBytes)
	if err != nil {
		return err
	}
	if err = b.Append(channel, payload); errors.Is(err, v2.Error(v2.MessageTooLarge)) {
		replacement := oversizedResponse(payload)
		if replacement == nil {
			return err
		}
		err = b.Append(channel, replacement)
	}
	if err != nil {
		return err
	}
	return e.enqueueItem(e.data, outbound{frame: b.Bytes(), data: true, messages: 1})
}
func (e *Engine) enqueue(q chan outbound, frame []byte, data bool) error {
	return e.enqueueItem(q, outbound{frame: frame, data: data})
}
func (e *Engine) enqueueItem(q chan outbound, item outbound) error {
	select {
	case q <- outbound{frame: append([]byte(nil), item.frame...), data: item.data, messages: item.messages, sent: item.sent}:
		if q == e.data {
			e.metrics.setOutboundQueueDepth(len(e.data))
		}
		return nil
	default:
		return v2.Error(v2.QueueFull)
	}
}

func (e *Engine) writer(ctx context.Context, conn Conn, done chan<- error) {
	controlBurst := 0
	for {
		var item outbound
		// Drain queued control frames before considering data, but cap a
		// consecutive control burst so data remains bounded under load.
		if controlBurst < cap(e.control) {
			select {
			case item = <-e.control:
				controlBurst++
				goto write
			default:
			}
		}
		controlBurst = 0
		select {
		case item = <-e.control:
			controlBurst = 1
		case <-ctx.Done():
			done <- ctx.Err()
			return
		case item = <-e.data:
			controlBurst = 0
		}
	write:
		if err := conn.Write(ctx, item.frame); err != nil {
			done <- err
			return
		}
		if item.data && item.messages > 0 {
			e.metrics.recordBundleSent(item.messages)
			e.metrics.setOutboundQueueDepth(len(e.data))
		}
		if item.sent != nil {
			item.sent <- nil
			close(item.sent)
		}
	}
}

func marshal(value any) ([]byte, error) { return json.Marshal(value) }

// Run performs one generation. Reconnect orchestration belongs to the caller/dialer.
func (e *Engine) Run(ctx context.Context, conn Conn) error {
	if e.Registry == nil {
		return errors.New("tunnel registry is nil")
	}
	defer conn.Close()
	e.discardQueued()
	defer e.discardQueued()
	if err := e.Registry.Start(); err != nil {
		return err
	}
	e.metrics.setActiveLocalBridges(e.readyEndpointCount())
	defer e.Registry.Stop()
	defer e.metrics.setActiveLocalBridges(0)
	writerDone := make(chan error, 1)
	writerCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go e.writer(writerCtx, conn, writerDone)
	send := func(value any) error {
		raw, err := marshal(value)
		if err != nil {
			return err
		}
		sent := make(chan error, 1)
		select {
		case e.control <- outbound{frame: raw, sent: sent}:
		case <-ctx.Done():
			return ctx.Err()
		}
		select {
		case err := <-sent:
			return err
		case err := <-writerDone:
			return err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	hello := e.Config.Hello
	if hello.V == 0 {
		hello.V = v2.Version
	}
	if hello.Type == "" {
		hello.Type = "hello"
	}
	if hello.ReceiveLimits.MaxBundleMessages == 0 {
		hello.ReceiveLimits.MaxBundleMessages = e.Config.MaxBundleMessages
	}
	if hello.ReceiveLimits.MaxBundleBytes == 0 {
		hello.ReceiveLimits.MaxBundleBytes = e.Config.MaxBundleBytes
	}
	maxMessages, maxBytes := e.Config.MaxBundleMessages, e.Config.MaxBundleBytes
	if err := send(hello); err != nil {
		return err
	}
	read := func() ([]byte, error) {
		select {
		case err := <-writerDone:
			return nil, err
		default:
			return conn.Read(ctx)
		}
	}
	raw, err := read()
	if err != nil {
		return err
	}
	ack, err := v2.ValidateHelloAck(raw)
	if err != nil {
		return err
	}
	if ack.ProtocolVersion != v2.Version {
		return v2.Error(v2.UnsupportedProtocol)
	}
	if ack.ReceiveLimits != nil {
		if ack.ReceiveLimits.MaxBundleMessages < maxMessages {
			maxMessages = ack.ReceiveLimits.MaxBundleMessages
		}
		if ack.ReceiveLimits.MaxBundleBytes < maxBytes {
			maxBytes = ack.ReceiveLimits.MaxBundleBytes
		}
	}
	if err := send(e.Registry.Inventory()); err != nil {
		return err
	}
	raw, err = read()
	if err != nil {
		return err
	}
	inv, err := v2.ValidateInventoryAck(raw)
	if err != nil {
		return err
	}
	if err := e.Registry.InstallMappings(inv.Services); err != nil {
		return err
	}
	if err := e.publishStatuses(send); err != nil {
		return err
	}
	e.operator("Connected to MINSH V2; inventory published (%d service(s)).", len(e.Registry.Inventory().Services))
	generation := e.Registry.Generation().ID
	outputDone := make(chan struct{})
	outputErr := make(chan error, 1)
	defer close(outputDone)
	go func() {
		for {
			select {
			case event := <-e.Registry.Events():
				if event.Generation != generation {
					continue
				}
				channel, ok := e.Registry.ChannelByLocalID(event.LocalID)
				if ok {
					var err error
					if event.Reason == "QUEUE_FULL" {
						err = e.reportOutputError(generation, channel, v2.Error(v2.QueueFull))
					} else if err = e.enqueueData(channel, event.Payload, maxMessages, maxBytes); err != nil {
						err = e.reportOutputError(generation, channel, err)
					}
					if err != nil {
						outputErr <- err
						return
					}
					e.metrics.recordMessageRead()
				}
			case <-outputDone:
				return
			case <-ctx.Done():
				return
			}
		}
	}()
	for {
		select {
		case err := <-writerDone:
			return err
		case err := <-outputErr:
			return err
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		raw, err = conn.Read(ctx)
		if err != nil {
			return err
		}
		if bundle, berr := v2.ValidateBundle(raw, maxMessages, maxBytes, e.knownChannels()); berr == nil {
			e.metrics.recordBundleReceived(len(bundle.Messages))
			for _, msg := range bundle.Messages {
				if err := e.dispatch(msg); err != nil {
					return err
				}
			}
			continue
		} else if _, perr := v2.ValidateServiceStatus(raw); perr == nil {
			continue
		} else if _, cerr := v2.ValidateChannelError(raw); cerr == nil {
			continue
		} else {
			_ = send(v2.ProtocolError(berr.Error()))
			return berr
		}
	}
}

func (e *Engine) reportOutputError(generation uint64, channel string, err error) error {
	current := e.Registry.Generation()
	if current == nil || current.ID != generation {
		return nil
	}
	code := v2.ServiceUnavailable
	if errors.Is(err, localservice.ErrQueueFull) || errors.Is(err, v2.Error(v2.QueueFull)) {
		code = v2.QueueFull
	} else if errors.Is(err, v2.Error(v2.BundleTooLarge)) || errors.Is(err, v2.Error(v2.MessageTooLarge)) {
		code = v2.MessageTooLarge
	}
	// This is a single bounded best-effort enqueue. It never waits and never
	// routes its own failure back through the output event loop.
	if enqueueErr := e.EnqueueControl(must(v2.NewChannelError(channel, code, err.Error()))); enqueueErr != nil {
		return fmt.Errorf("output error could not be reported: %w", enqueueErr)
	}
	return nil
}

func (e *Engine) discardQueued() {
	for {
		select {
		case <-e.control:
		default:
			goto data
		}
	}
data:
	for {
		select {
		case <-e.data:
		default:
			e.metrics.setOutboundQueueDepth(0)
			return
		}
	}
}

func (e *Engine) knownChannels() map[string]bool {
	result := map[string]bool{}
	if e.Registry.Generation() != nil {
		for _, id := range e.Registry.Inventory().Services {
			if ch, ok := e.Registry.ChannelByLocalID(id.LocalID); ok {
				result[ch] = true
			}
		}
	}
	return result
}

func (e *Engine) readyEndpointCount() int {
	count := 0
	for _, item := range e.Registry.Inventory().Services {
		endpoint, ok := e.Registry.EndpointByLocal(item.LocalID)
		if !ok {
			continue
		}
		stateful, ok := endpoint.(registry.StatefulEndpoint)
		if !ok {
			count++
			continue
		}
		if state, _ := stateful.State(); state == localservice.StateReady {
			count++
		}
	}
	return count
}
func (e *Engine) dispatch(msg v2.MessageEnvelope) error {
	ep, ok := e.Registry.EndpointByChannel(msg.Channel)
	if !ok {
		return e.EnqueueControl(must(v2.NewChannelError(msg.Channel, v2.ServiceUnavailable, "service is unavailable")))
	}
	if len(msg.Payload) > e.Config.MaxBundleBytes {
		return e.EnqueueControl(must(v2.NewChannelError(msg.Channel, v2.MessageTooLarge, "message is too large")))
	}
	if err := ep.Submit(msg.Payload); err != nil {
		code := v2.ServiceUnavailable
		if errors.Is(err, localservice.ErrQueueFull) || errors.Is(err, v2.Error(v2.QueueFull)) {
			code = v2.QueueFull
		}
		return e.EnqueueControl(must(v2.NewChannelError(msg.Channel, code, err.Error())))
	}
	e.metrics.recordMessageWritten()
	return nil
}
func (e *Engine) publishStatuses(send func(any) error) error {
	for _, item := range e.Registry.Inventory().Services {
		ch, ok := e.Registry.ChannelByLocalID(item.LocalID)
		if !ok {
			continue
		}
		ep, _ := e.Registry.EndpointByLocal(item.LocalID)
		state, reason := localservice.StateReady, ""
		if se, ok := ep.(registry.StatefulEndpoint); ok {
			state, reason = se.State()
		}
		var p *string
		if reason != "" {
			p = &reason
		}
		if err := send(v2.ServiceStatus{V: v2.Version, Type: "service_status", Channel: ch, Status: string(state), Reason: p}); err != nil {
			return err
		}
	}
	return nil
}
func must(v any) []byte { b, _ := json.Marshal(v); return b }
