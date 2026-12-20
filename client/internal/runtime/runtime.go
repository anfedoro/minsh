// Package runtime assembles the configured client without owning a concrete
// wire transport.
package runtime

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"sync"
	"time"

	"minsh/client/internal/config"
	"minsh/client/internal/credentials"
	"minsh/client/internal/enrollment"
	"minsh/client/internal/identity"
	"minsh/client/internal/localservice"
	"minsh/client/internal/model"
	"minsh/client/internal/paths"
	"minsh/client/internal/registry"
	"minsh/client/internal/supervisor"
	"minsh/client/internal/tunnel"
	"minsh/client/internal/v2"
	"minsh/client/internal/version"
)

var ErrWebSocketUnavailable = errors.New("WebSocket transport is unavailable: build an adapter implementing tunnel.Dialer")

type Options struct {
	ConfigPath    string
	StateDir      string
	Dialer        tunnel.Dialer
	DialerFactory func(credentials.CredentialRecord, *identity.Record) (tunnel.Dialer, error)
	Output        io.Writer
}

type Client struct {
	Config  model.Config
	Paths   paths.Paths
	IDs     *identity.Store
	Creds   *credentials.CredentialStore
	Options Options
	Metrics *tunnel.RuntimeMetrics
}

func New(opts Options) (*Client, error) {
	p := newPaths(opts)
	c, err := config.LoadPrivate(p.ConfigPath)
	if err == nil && c.Mux.Endpoint == "" {
		return nil, errors.New("remote mode requires server.endpoint")
	}
	if err != nil {
		return nil, fmt.Errorf("load client configuration: %w", err)
	}
	return &Client{Config: c, Paths: p, IDs: identity.NewStore(p.IdentityPath), Creds: credentials.NewCredentialStore(p.CredentialsPath), Options: opts, Metrics: tunnel.NewRuntimeMetrics()}, nil
}

// NewControl creates a client for lifecycle control operations that do not
// require the application configuration.
func NewControl(opts Options) *Client {
	return &Client{Paths: newPaths(opts), Options: opts}
}

func newPaths(opts Options) paths.Paths {
	p := paths.New(opts.StateDir)
	if opts.ConfigPath != "" {
		p.ConfigPath = opts.ConfigPath
	}
	return p
}

// Preflight performs all local consistency checks before a dialer is touched.
func (c *Client) Preflight() (*identity.Record, *credentials.CredentialRecord, error) {
	active, err := c.IDs.Read()
	if err != nil {
		return nil, nil, err
	}
	creds, err := c.Creds.Read()
	if err != nil {
		return nil, nil, err
	}
	pending, err := c.IDs.ReadPending(c.Config.Mux.Endpoint)
	if err != nil {
		return nil, nil, err
	}
	if pending != nil {
		return nil, nil, errors.New("a pending new-device enrollment exists; complete it explicitly before starting")
	}
	if active != nil && active.MuxEndpoint != c.Config.Mux.Endpoint {
		return nil, nil, errors.New("stored device identity belongs to another MINSH endpoint")
	}
	if creds != nil {
		if err := creds.Validate(); err != nil {
			return nil, nil, fmt.Errorf("stored credentials are invalid: %w", err)
		}
		if creds.MuxEndpoint != c.Config.Mux.Endpoint {
			return nil, nil, errors.New("stored credentials belong to another MINSH endpoint")
		}
	}
	if creds == nil || active == nil || active.ConnectorID == nil {
		return nil, nil, errors.New("active device credentials are missing; run login first")
	}
	if *active.ConnectorID != creds.ConnectorID || (active.RealmID != nil && creds.RealmID != nil && *active.RealmID != *creds.RealmID) {
		return nil, nil, errors.New("stored device identity and runtime credentials are inconsistent")
	}
	return active, creds, nil
}

func (c *Client) endpoints() ([]registry.Endpoint, error) {
	return c.endpointsWithOutput(nil)
}

func (c *Client) endpointsWithOutput(output io.Writer) ([]registry.Endpoint, error) {
	items := make([]registry.Endpoint, 0, len(c.Config.Services)+1)
	for _, cfg := range c.Config.Services {
		e, err := localservice.New(localservice.Config{LocalID: cfg.LocalID, Name: cfg.Name, Description: cfg.Description, Command: cfg.Command, Env: cfg.Env, QueueDepth: c.Config.MaxServiceQueueDepth, StartupTimeout: time.Duration(c.Config.ServiceStartupTimeoutSeconds * float64(time.Second)), Output: outputMessage(output)})
		if err != nil {
			return nil, err
		}
		items = append(items, e)
	}
	if c.Config.Supervisor.Enabled {
		items = append(items, supervisor.NewWithProfiles(c.Config.Supervisor.PolicyFile, c.Config.Supervisor.PolicyProfiles))
	}
	return items, nil
}

func (c *Client) registry() (*registry.Registry, error) {
	return c.registryWithOutput(nil)
}

func (c *Client) registryWithOutput(output io.Writer) (*registry.Registry, error) {
	items, err := c.endpointsWithOutput(output)
	if err != nil {
		return nil, err
	}
	return registry.NewWithEventCapacity(items, c.Config.MaxOutboundQueueDepth)
}

func (c *Client) newEngine(current *registry.Registry) *tunnel.Engine {
	return c.newEngineWithOutput(current, c.Options.Output)
}

func (c *Client) newEngineWithOutput(current *registry.Registry, output io.Writer) *tunnel.Engine {
	hello := v2.Hello{Client: map[string]string{"name": "minsh-client", "version": version.Current()}, Device: map[string]string{"name": c.Config.Device.Name, "description": c.Config.Device.Description}, Platform: map[string]string{"os": runtime.GOOS, "arch": runtime.GOARCH}}
	metrics := c.Metrics
	if metrics == nil {
		metrics = tunnel.NewRuntimeMetrics()
		c.Metrics = metrics
	}
	return tunnel.New(current, tunnel.Config{Hello: hello, MaxBundleMessages: c.Config.MaxBundleMessages, MaxBundleBytes: c.Config.MaxBundleBytes, ControlQueueDepth: c.Config.MaxOutboundQueueDepth, DataQueueDepth: c.Config.MaxOutboundQueueDepth, Output: output, Metrics: metrics})
}

func (c *Client) dialer(creds credentials.CredentialRecord, id *identity.Record) (tunnel.Dialer, error) {
	if c.Options.Dialer != nil {
		return c.Options.Dialer, nil
	}
	if c.Options.DialerFactory != nil {
		return c.Options.DialerFactory(creds, id)
	}
	return NewWebSocketDialer(creds)
}

func (c *Client) Run(ctx context.Context, output io.Writer) error {
	id, creds, err := c.Preflight()
	if err != nil {
		return err
	}
	dialer, err := c.dialer(*creds, id)
	if err != nil {
		return err
	}
	if output == nil {
		output = c.Options.Output
		if output == nil {
			output = os.Stderr
		}
	}
	next, err := c.runShell(ctx, dialer, creds.ConnectorID, output)
	if next != nil {
		return next.Activate()
	}
	return err
}

type outputSink struct {
	mu sync.Mutex
	w  io.Writer
}

func newOutputSink(w io.Writer) *outputSink { return &outputSink{w: w} }

func (s *outputSink) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

func outputMessage(w io.Writer) localservice.OutputHandler {
	if w == nil {
		return nil
	}
	return func(message string) { _, _ = io.WriteString(w, message+"\n") }
}

func (c *Client) Login(ctx context.Context, newDevice bool) error {
	service := enrollment.NewService(c.Config, c.IDs, c.Creds, enrollment.NewClient(c.Config.Mux.Endpoint, nil))
	output := c.Options.Output
	if output == nil {
		output = os.Stdout
	}
	_, err := service.Enroll(ctx, enrollment.Options{NewDevice: newDevice, Output: output})
	return err
}

// NewWebSocketDialer creates the default transport from persisted credentials.
func NewWebSocketDialer(record credentials.CredentialRecord) (tunnel.Dialer, error) {
	if err := record.Validate(); err != nil {
		return nil, fmt.Errorf("invalid tunnel credentials: %w", err)
	}
	return tunnel.NewWebSocketDialer(record.MuxEndpoint, record.TunnelID, record.AccessToken), nil
}
