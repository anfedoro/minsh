package runtime

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"minsh/client/internal/service"
	"minsh/client/internal/tunnel"
	"minsh/client/stdio/shell"
)

// ErrTunnelCredentialsRejected is terminal for the current enrollment.
var ErrTunnelCredentialsRejected = errors.New("tunnel credentials rejected; check the endpoint and run login")

// Version 2 requires an explicit grant context even for Full access.
const permissionVersion = 2

type shellRequest struct {
	Type, ID, Caller, Command, Tag string
	Elicitation, Accepted          bool
	Challenge                      string
	Rules                          map[string]string
	Permissions                    int
	Timeout                        int `json:"timeout_seconds"`
}

func (m shellRequest) valid() bool {
	if m.Permissions != permissionVersion || m.ID == "" || m.Caller == "" {
		return false
	}
	return m.Type == "request" && m.Rules == nil || m.Type == "scoped_request" && m.Rules != nil
}

// The engine outlives individual connections. A reconnect always gets a fresh
// connection context, while accepted nohup jobs run under their own context.
func (c *Client) runShell(ctx context.Context, d tunnel.Dialer, deviceID string, out io.Writer) error {
	scope := fmt.Sprintf("%x", sha256.Sum256([]byte(c.Config.Mux.Endpoint+"\x00"+deviceID)))
	engine, err := shell.Open(c.Paths, scope)
	if err != nil {
		return err
	}
	defer func() {
		if engine != nil {
			engine.Close()
		}
	}()
	if !engine.MatchesEndpoint(c.Config.Mux.Endpoint) {
		return errors.New("configuration changed before connecting")
	}
	report := service.NewReporter(c.Paths.StateDir, c.Paths.ConfigPath, c.Config.Device.Name, c.Config.Mux.Endpoint)
	defer report.Close()
	pause := time.Second
	for ctx.Err() == nil {
		if engine == nil || !engine.MatchesEndpoint(c.Config.Mux.Endpoint) {
			if engine != nil {
				engine.Close()
				engine = nil
			}
			engine, err = shell.Open(c.Paths, scope)
			if err != nil {
				report.Disconnected(true)
				fmt.Fprintln(out, "MINSH configuration unavailable; waiting for a valid policy")
				select {
				case <-ctx.Done():
					return nil
				case <-time.After(2 * time.Second):
					continue
				}
			}
			if !engine.MatchesEndpoint(c.Config.Mux.Endpoint) {
				return errors.New("endpoint changed; restart and verify enrollment")
			}
			pause = time.Second
		}
		dial, stop := context.WithTimeout(ctx, 15*time.Second)
		conn, err := d.Dial(dial)
		stop()
		if err == nil {
			started := time.Now()
			err = c.connected(ctx, conn, engine, out, report)
			if time.Since(started) > 30*time.Second {
				pause = time.Second
			}
		}
		err = tunnel.ClassifyDialError(err)
		var auth *tunnel.AuthError
		var closeErr *tunnel.WebSocketCloseError
		if errors.As(err, &closeErr) && closeErr.Code == 4001 {
			fmt.Fprintln(out, "MINSH connection replaced by another client")
			return nil
		}
		if errors.As(err, &auth) || errors.As(err, &closeErr) && (closeErr.Code == 4003 || closeErr.Code == 4401) {
			return ErrTunnelCredentialsRejected
		}
		if ctx.Err() != nil {
			break
		}
		report.Disconnected(false)
		fmt.Fprintln(out, "MINSH disconnected; retrying")
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(pause):
		}
		pause = min(30*time.Second, pause*2)
	}
	return nil
}

func (c *Client) connected(parent context.Context, conn tunnel.Conn, engine *shell.Engine, out io.Writer, report *service.Reporter) error {
	ctx, cancel := context.WithCancel(parent)
	var wg sync.WaitGroup
	defer func() { cancel(); conn.Close(); wg.Wait() }()
	send := func(msg any) error {
		body, err := json.Marshal(msg)
		if err != nil {
			return err
		}
		deadline, stop := context.WithTimeout(ctx, 15*time.Second)
		defer stop()
		return conn.Write(deadline, body)
	}
	version := engine.TreeVersion()
	if err := send(map[string]any{"v": 3, "type": "hello", "permissions": permissionVersion, "elicitation": true, "inventory": engine.Inventory(), "version": version, "device": map[string]string{"name": c.Config.Device.Name, "description": c.Config.Device.Description}}); err != nil {
		return err
	}
	timeout, stop := context.WithTimeout(ctx, 15*time.Second)
	b, err := conn.Read(timeout)
	stop()
	if err != nil {
		return err
	}
	var welcome struct {
		Type, Host  string
		Permissions int
	}
	if json.Unmarshal(b, &welcome) != nil || welcome.Type != "ready" || !engine.SetHost(welcome.Host) {
		return errors.New("invalid host assignment")
	}
	if welcome.Permissions != permissionVersion {
		fmt.Fprintln(out, "Incompatible permissions protocol. Update the MINSH server first.")
		return errors.New("incompatible permissions protocol")
	}
	report.Ready(welcome.Host)
	fmt.Fprintln(out, "Connected to MINSH; shell ready")
	// Coalesce change notifications. Never rely on delivery for authorization.
	var versionMu sync.Mutex
	notify := func() error {
		versionMu.Lock()
		defer versionMu.Unlock()
		if next := engine.TreeVersion(); next != version {
			if err := send(map[string]any{"type": "invalidate", "version": next, "inventory": engine.Inventory()}); err != nil {
				return err
			}
			version = next
		}
		return nil
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		refreshed := time.Now()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-tick.C:
				if now.Sub(refreshed) >= 30*time.Second {
					report.Refresh()
					refreshed = now
				}
				if !engine.MatchesEndpoint(c.Config.Mux.Endpoint) || notify() != nil {
					cancel()
					return
				}
			}
		}
	}()
	slots := make(chan struct{}, 16)
	// Each connection owns its waits. A decision only wakes the goroutine
	// holding the original validated arguments. It cannot supply a command.
	var waiting sync.Map
	for {
		b, err := conn.Read(ctx)
		if err != nil {
			return err
		}
		var msg shellRequest
		if len(b) > 512<<10 || json.Unmarshal(b, &msg) != nil {
			return errors.New("unexpected router frame")
		}
		if msg.Type == "decision" {
			if ch, ok := waiting.LoadAndDelete(msg.Challenge); ok {
				ch.(chan shellRequest) <- msg
			}
			continue
		}
		if !msg.valid() {
			return errors.New("unexpected router frame")
		}
		select {
		case slots <- struct{}{}:
		default:
			if err := send(map[string]any{"type": "busy", "id": msg.ID}); err != nil {
				return err
			}
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			if msg.Timeout < 1 || msg.Timeout > 120 {
				msg.Timeout = 120
			}
			request, stop := context.WithTimeout(ctx, time.Duration(msg.Timeout)*time.Second)
			defer stop()
			if msg.Elicitation {
				request = shell.WithConfirmation(request, func(wait context.Context, a shell.Approval) bool {
					challenge := rand.Text()
					answer := make(chan shellRequest, 1)
					waiting.Store(challenge, answer)
					defer waiting.Delete(challenge)
					if send(map[string]any{"type": "approval", "id": msg.ID, "challenge": challenge, "target": a.Target, "background": a.Background}) != nil {
						return false
					}
					select {
					case decision := <-answer:
						return decision.ID == msg.ID && decision.Caller == msg.Caller && decision.Permissions == permissionVersion && decision.Accepted
					case <-wait.Done():
						return false
					}
				})
			}
			var r *mcp.CallToolResult
			if msg.Type == "scoped_request" {
				r = engine.ExecuteScoped(request, msg.Caller, msg.Command, msg.Rules)
			} else {
				r = engine.Execute(request, msg.Caller, msg.Command)
			}
			reply := map[string]any{"type": "result", "id": msg.ID, "result": r}
			if name := engine.ServiceName(msg.Command); name != "" {
				reply["service"] = name
			}
			if tag := engine.MetadataTag(msg.Command, r); tag != "" {
				// Order conditional replies with invalidations. Until the server
				// receives the new version, return the full, freshly checked result.
				versionMu.Lock()
				defer versionMu.Unlock()
				if engine.TreeVersion() == version {
					reply["tag"] = tag
					if tag == msg.Tag {
						reply["type"] = "unchanged"
						delete(reply, "result")
					}
				}
			}
			if ctx.Err() == nil && send(reply) != nil {
				cancel()
			}
		}()
	}
}
