package shell

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"minsh/client/internal/config"
	"minsh/client/internal/fssecure"
	"minsh/client/internal/model"
	"minsh/client/internal/paths"
	"minsh/client/internal/supervisor"
	"minsh/client/internal/version"
	"minsh/client/stdio/internal/filesystem"
)

type Engine struct {
	host, description string
	assigned          bool
	endpoint          string
	volumes           map[string]*volume
	automatic         []*volume
	policyFile        string
	revision          [32]byte
	cursorKey         [32]byte
	jobs              *jobs
	slots             chan struct{}
	searchWorkers     chan struct{}
}

// ValidateConfig checks shell policy without opening providers or the job store.
func ValidateConfig(cfg model.Config, p paths.Paths) error {
	if !component(cfg.Device.Name) {
		return errors.New("device name must be a single path component")
	}
	if len(cfg.Services) != 0 {
		return errors.New("convert services to mounts with explicit allow_tools")
	}
	return config.ValidateMounts(cfg.Mounts, p.ConfigPath, p.StateDir)
}

func Open(p paths.Paths, scope string) (*Engine, error) {
	raw, err := config.PrivateSnapshot(p.ConfigPath)
	if err != nil {
		return nil, err
	}
	cfg, err := config.Decode(p.ConfigPath, raw)
	if err != nil {
		return nil, err
	}
	if err = ValidateConfig(cfg, p); err != nil {
		return nil, err
	}
	e := &Engine{endpoint: cfg.Mux.Endpoint, host: cfg.Device.Name + ".host", description: cfg.Device.Description, policyFile: p.ConfigPath, revision: sha256.Sum256(raw), volumes: map[string]*volume{}, slots: make(chan struct{}, 16)}
	e.searchWorkers = make(chan struct{}, min(runtime.GOMAXPROCS(0), filesystem.SearchWidth)-1)
	rand.Read(e.cursorKey[:])
	for _, m := range cfg.Mounts {
		v := &volume{Mount: m}
		if m.Type == "filesystem" {
			v.fs, err = filesystem.New(m.Path, filesystem.Options{NoLinks: true, MaxReadBytes: maxText, MaxListEntries: 4096})
			if err != nil {
				e.Close()
				return nil, unavailable
			}
		} else {
			v.svc = newService(m, nil)
			if m.Discovery == "auto" {
				e.automatic = append(e.automatic, v)
			}
		}
		e.volumes[m.Node()] = v
	}
	if cfg.Supervisor.Enabled {
		if e.volumes["supervisor.mcp"] != nil {
			e.Close()
			return nil, errors.New("reserved supervisor mount")
		}
		ep := supervisor.NewWithProfiles(cfg.Supervisor.PolicyFile, cfg.Supervisor.PolicyProfiles)
		if err := ep.Start(); err != nil {
			e.Close()
			return nil, errors.New("supervisor policy unavailable")
		}
		e.volumes["supervisor.mcp"] = &volume{Mount: model.Mount{Type: "mcp", Name: "supervisor", Description: "Read-only Supervisor policy"}, svc: newService(model.Mount{}, ep)}
	}
	if err = fssecure.PreparePrivateDir(p.StateDir); err != nil {
		e.Close()
		return nil, err
	}
	e.jobs, err = openJobs(filepath.Join(p.StateDir, "jobs", scope), e.revision)
	if err != nil {
		e.Close()
		return nil, err
	}
	return e, nil
}

func (e *Engine) Close() {
	if e.jobs != nil {
		e.jobs.close()
	}
	for _, v := range e.volumes {
		if v.fs != nil {
			v.fs.Close()
		}
		if v.svc != nil {
			v.svc.close()
		}
	}
}
func (e *Engine) MatchesEndpoint(endpoint string) bool { return e.endpoint == endpoint && e.current() }

func (e *Engine) current() bool {
	b, err := config.PrivateSnapshot(e.policyFile)
	return err == nil && sha256.Sum256(b) == e.revision
}

type operation = func(context.Context) (*result, error)

func (e *Engine) prepare(ctx context.Context, who string, c command) (operation, error) {
	if len(c.paths) > 0 {
		if c.op == "grep" {
			if len(c.parts) == 0 || c.parts[0] != e.host {
				return nil, unavailable
			}
			o, err := settings(c)
			if err != nil {
				return nil, err
			}
			if o.cursor != "" {
				return nil, errors.New("resume grep with one explicit path")
			}
			return func(ctx context.Context) (*result, error) { return e.search(ctx, who, c, o) }, nil
		}
		return func(ctx context.Context) (*result, error) { return e.readPaths(ctx, who, c) }, nil
	}
	if c.op == "echo" {
		return func(context.Context) (*result, error) { return text(c.target, nil), nil }, nil
	}
	if c.op == "help" {
		return func(context.Context) (*result, error) { return text(topics[c.target], nil), nil }, nil
	}
	if len(c.parts) == 0 || c.target == "/AGENTS.md" {
		if c.background || len(c.filters) != 0 || len(c.args) != 0 || c.input != nil || !(c.target == "/" && (c.op == "ls" || c.op == "tree") || c.target == "/AGENTS.md" && c.op == "cat") {
			return nil, syntax
		}
	} else if c.parts[0] != e.host {
		return nil, unavailable
	}
	if len(c.parts) >= 2 && c.parts[1] == "proc" {
		if c.background {
			return nil, syntax
		}
		if len(c.parts) >= 3 && !e.jobVisible(ctx, who, c.parts[2], map[*service]*catalog{}) {
			return nil, unavailable
		}
	}
	if c.op == "tree" && c.target == "/" {
		c.op = "ls"
	}
	if len(c.parts) > 2 {
		if v := e.volumes[c.parts[1]]; v != nil && v.fs != nil && !v.exact(ctx, relative(c.parts)) {
			return nil, unavailable
		}
	}
	if c.reader != nil {
		return e.prepareReader(c)
	}
	if c.op == "tool" {
		if len(c.parts) != 4 || c.parts[2] != "bin" {
			return nil, errors.New("invalid tool path. Use /NAME.host/SERVICE.mcp/bin/TOOL. Run help tool")
		}
		v := e.volumes[c.parts[1]]
		// A filesystem path never becomes callable, even under a directory named *.mcp/bin.
		if v == nil || v.Type != "mcp" || v.svc == nil {
			return nil, unavailable
		}
		mode := v.toolMode(c.parts[3])
		if mode == "deny" {
			return nil, unavailable
		}
		return v.prepareTool(ctx, c, e.current, mode)
	}
	o, err := settings(c)
	if err != nil {
		return nil, err
	}
	if c.each != nil {
		if len(c.parts) < 2 || o.cursor != "" || o.kind != "" && o.kind != "file" {
			return nil, syntax
		}
		v := e.volumes[c.parts[1]]
		if v == nil || v.fs == nil || !v.can("read", relative(c.parts)) || c.each[0] == "grep" && !v.can("search", relative(c.parts)) {
			return nil, unavailable
		}
		o.kind = "file"
	}
	if (c.op == "grep" || c.op == "find") && o.cursor != "" {
		if len(c.filters) != 0 {
			return nil, errors.New("resumed search pages cannot feed filters. Run the search without a pipeline")
		}
		if c.background {
			page := searchPage{engine: e, who: who, cmd: c, opt: o}
			if err := page.restore(); err != nil {
				return nil, err
			}
		}
	}
	if len(c.parts) == 1 && c.op == "cat" && c.target != "/AGENTS.md" {
		return nil, unavailable
	}
	if len(c.parts) > 1 {
		v := e.volumes[c.parts[1]]
		if v != nil && v.fs != nil {
			rel := relative(c.parts)
			if v.Excluded(rel) || c.op == "cat" && !v.can(mediaKind(rel), rel) || c.op == "grep" && (!v.can("search", rel) || !v.can("read", rel)) || c.op != "cat" && c.op != "grep" && !v.can("list", rel) {
				return nil, unavailable
			}
			if c.op == "cat" && len(c.filters) > 0 && c.filters[0].args[0] != "jq" &&
				(mediaKind(rel) == "image" || o.format == "image" || len(o.pages) > 1) {
				return nil, fmt.Errorf("filter 1: %w", incompatible)
			}
			if c.background {
				info, err := v.fs.Metadata(rel)
				if err != nil {
					return nil, unavailable
				}
				switch {
				case info.IsDir():
					if c.op == "cat" || !v.can("list", rel) {
						return nil, unavailable
					}
				case info.Mode().IsRegular():
					if c.op != "cat" && !(c.op == "grep" && mediaKind(rel) == "read") {
						return nil, unavailable
					}
				default:
					return nil, unavailable
				}
			}
		} else {
			if c.op == "cat" && (len(c.args) != 0 || len(c.input) != 0) {
				return nil, syntax
			}
			if err := checkVirtualTarget(ctx, c, v); err != nil {
				return nil, err
			}
		}
	}
	return func(ctx context.Context) (*result, error) {
		switch c.op {
		case "cat":
			return e.read(ctx, who, c, o)
		case "kill":
			return e.jobs.kill(who, c.parts)
		default:
			r, err := e.walk(ctx, who, c, o)
			if err != nil || c.each == nil {
				return r, err
			}
			return e.eachFile(ctx, c, r)
		}
	}, nil
}

// Check the node kind and visibility before acknowledging a background job.
// The provider still resolves the path again when the operation runs.
func checkVirtualTarget(ctx context.Context, c command, v *volume) error {
	p := c.parts
	if p[1] == "proc" {
		return nil // Checked separately against the caller's job scope.
	}
	file := false
	switch {
	case p[1] == "AGENTS.md" && len(p) == 2:
		file = true
	case v == nil || v.svc == nil:
		return unavailable
	case len(p) == 2 || len(p) == 3 && p[2] == "bin":
	case len(p) == 3 && p[2] == "AGENTS.md":
		file = true
	case len(p) == 4 && p[2] == "bin" && v.tool(p[3]):
		file = true
		if c.background {
			cat, err := v.snapshot(ctx)
			if err != nil {
				return err
			}
			if cat.tools[p[3]] == nil {
				return unavailable
			}
		}
	default:
		return unavailable
	}
	if c.op != "grep" && file != (c.op == "cat") {
		return unavailable
	}
	return nil
}

func (e *Engine) Execute(ctx context.Context, who, line string) *result {
	// Keep the service directory and its instructions out of unscoped views.
	if len(e.automatic) > 0 {
		view := *e
		view.volumes = maps.Clone(e.volumes)
		for _, v := range e.automatic {
			delete(view.volumes, v.Node())
		}
		return view.runCommands(ctx, who, line)
	}
	return e.runCommands(ctx, who, line)
}

func (e *Engine) runCommands(ctx context.Context, who, line string) *result {
	if who == "" || !e.current() {
		return failure(changed)
	}
	select {
	case e.slots <- struct{}{}:
		defer func() { <-e.slots }()
	default:
		return failure(limit)
	}
	pipelines, err := lex(line)
	if err != nil {
		return failure(err)
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	commands := make([]command, len(pipelines))
	for i, stages := range pipelines {
		commands[i], err = parseStages(stages)
		if err != nil {
			return failure(err)
		}
	}
	if len(commands) == 1 {
		r := e.execute(ctx, who, commands[0])
		if pipelines[0].asJSON {
			return publicResult(r, true)
		}
		return r
	}
	// A stateless approval retry must never replay earlier operations.
	ctx = WithConfirmation(ctx, nil)
	var combined result
	var items []any
	for i, c := range commands {
		if ctx.Err() != nil || !e.current() {
			return failure(changed)
		}
		r := e.execute(ctx, who, c)
		if r.IsError {
			combined.IsError = true
			combined.Content = append(combined.Content, &mcp.TextContent{Text: fmt.Sprintf("Command %d failed. Sequence stopped.", i+1)})
		}
		combined.Content = append(combined.Content, publicResult(r, pipelines[i].asJSON).Content...)
		if !combined.IsError {
			items = append(items, publicResult(r, true).StructuredContent)
		}
		if !bounded(&combined) {
			return failure(limit)
		}
		if combined.IsError {
			return &combined
		}
	}
	combined.StructuredContent = object{"results": items}
	if !bounded(&combined) {
		return failure(limit)
	}
	return &combined
}

func (e *Engine) execute(ctx context.Context, who string, c command) *result {
	op, err := e.prepare(ctx, who, c)
	if err != nil {
		return failure(err)
	}
	run := func(ctx context.Context) (*result, error) {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if !e.current() {
			return nil, changed
		}
		r, err := op(ctx)
		if err != nil {
			return nil, err
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if !e.current() {
			return nil, changed
		}
		if c.pipeJSON {
			r = publicResult(r, true)
		}
		return pipeline(r, c.filters)
	}
	if c.background {
		if ctx.Err() != nil {
			return failure(ctx.Err())
		}
		if !e.current() {
			return failure(changed)
		}
		r, err := e.jobs.start(who, e.host, c, run)
		if err != nil {
			return failure(err)
		}
		return r
	}
	r, err := run(ctx)
	if err != nil {
		return failure(err)
	}
	if !e.current() {
		return failure(changed)
	}
	return r
}

func (e *Engine) Stdio(ctx context.Context) error {
	pending := &localApprovals{items: make(map[string]localApproval)}
	server := mcp.NewServer(&mcp.Implementation{Name: "minsh", Version: version.Current()}, &mcp.ServerOptions{Instructions: Instructions})
	server.AddTool(&mcp.Tool{Name: "minsh", Description: topics["intro"], InputSchema: object{"type": "object", "properties": object{"command": object{"type": "string", "maxLength": 65536}}, "required": []string{"command"}, "additionalProperties": false}},
		func(ctx context.Context, req *mcp.CallToolRequest) (*result, error) {
			args, err := jsonObject(string(req.Params.Arguments))
			line, ok := args["command"].(string)
			if err != nil || !ok || len(args) != 1 {
				return failure(syntax), nil
			}
			return pending.call(ctx, e, req, line), nil
		})
	return server.Run(ctx, localTransport())
}

// SetHost installs the stable server-assigned alias before accepting requests.
func (e *Engine) SetHost(name string) bool {
	if !component(name) || !strings.HasSuffix(name, ".host") {
		return false
	}
	// Accepted jobs can still be using the original alias at reconnect.
	if e.assigned {
		return e.host == name
	}
	e.host = name
	e.assigned = true
	return true
}

// MetadataTag is deliberately opt-in. The host checks both permissions and
// current catalog content on every conditional request, even on a cache hit.
func (e *Engine) MetadataTag(line string, r *result) string {
	if r == nil || r.IsError || !e.current() {
		return ""
	}
	c, err := parse(line)
	if err != nil || len(c.paths) > 0 || c.background || len(c.filters) != 0 || len(c.parts) == 0 {
		return ""
	}
	metadata := len(c.parts) == 1 && c.op == "ls" || len(c.parts) == 2 && c.parts[1] == "AGENTS.md" && c.op == "cat"
	if len(c.parts) >= 2 {
		if v := e.volumes[c.parts[1]]; v != nil && v.svc != nil {
			metadata = c.op == "ls" || c.op == "cat" || c.op == "tool" && len(c.args) == 1 && c.args[0] == "--help"
		}
	}
	if !metadata {
		return ""
	}
	b, err := json.Marshal(r)
	if err != nil || len(b) > 131072 {
		return ""
	}
	h := hmac.New(sha256.New, e.cursorKey[:])
	// Even identical listings need a new validator after invalidation.
	h.Write([]byte(e.TreeVersion()))
	h.Write(b)
	return hex.EncodeToString(h.Sum(nil))
}

// TreeVersion is an opaque invalidation hint. The console receives a separate
// projection of the virtual names. Actual reads still recheck policy.
func (e *Engine) TreeVersion() string {
	h := hmac.New(sha256.New, e.cursorKey[:])
	h.Write(e.revision[:])
	if !e.current() {
		h.Write([]byte("inactive"))
	}
	for _, name := range slices.Sorted(maps.Keys(e.volumes)) {
		if svc := e.volumes[name].svc; svc != nil {
			json.NewEncoder(h).Encode(svc.generation.Load())
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}
