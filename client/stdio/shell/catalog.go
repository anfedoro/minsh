package shell

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/sync/semaphore"
	"minsh/client/internal/config"
	"minsh/client/internal/model"
	"minsh/client/internal/supervisor"
)

type catalog struct {
	tools        map[string]*mcp.Tool
	instructions string
	revision     [32]byte
	session      *mcp.ClientSession
	preview      *observedCatalog
}

type observedCatalog struct {
	tools    map[string]string // escaped name to short display description
	unlisted []string          // console only, never part of the executable catalog
	risks    map[string]string
	provider string
	revision [32]byte
	failed   bool
}

type service struct {
	publication sync.Mutex
	generation  atomic.Uint64
	observed    atomic.Pointer[observedCatalog]
	last        [32]byte
	policy      *supervisor.Endpoint
	inUse       *semaphore.Weighted
	epoch       atomic.Uint64
	mu          sync.Mutex
	mount       model.Mount
	session     *mcp.ClientSession
	hints       *catalogHints
	provider    string
}

// A writer takes every permit. Once queued it cannot be starved by new calls.
const allCalls = 1 << 30

func newService(m model.Mount, policy *supervisor.Endpoint) *service {
	return &service{mount: m, policy: policy, inUse: semaphore.NewWeighted(allCalls)}
}

func classifyPage(raw []byte) map[string]string {
	var page struct {
		Tools []struct {
			Name        string
			Annotations map[string]json.RawMessage
		}
	}
	if json.Unmarshal(raw, &page) != nil {
		return nil
	}
	out := make(map[string]string, len(page.Tools))
	for _, tool := range page.Tools {
		a := tool.Annotations
		out[tool.Name] = "unknown"
		read, destructive, open := string(a["readOnlyHint"]), string(a["destructiveHint"]), string(a["openWorldHint"])
		switch {
		case destructive == "true" && read == "false":
			out[tool.Name] = "harmful"
		case open != "false":
			continue
		case read == "true" && (destructive == "" || destructive == "false"):
			out[tool.Name] = "safe"
		case read == "false" && destructive == "false":
			out[tool.Name] = "unsafe"
		}
	}
	return out
}

// Bind trust to this executable, invocation and advertised implementation.
// The console receives only a digest, never the command or its arguments.
func providerID(command []string, info *mcp.Implementation) string {
	f, err := os.Open(command[0])
	if err != nil {
		return ""
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || info == nil {
		return ""
	}
	h := sha256.New()
	if _, err = io.Copy(h, f); err != nil {
		return ""
	}
	if json.NewEncoder(h).Encode(command) != nil || json.NewEncoder(h).Encode(info) != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (s *service) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.policy != nil {
		s.policy.Stop()
	}
	s.disconnectLocked()
}

func (s *service) disconnectLocked() {
	if s.session == nil {
		return
	}
	s.session.Close()
	s.session = nil
	s.observed.Store(nil)
	s.generation.Add(1)
}

// Fetch a fresh snapshot for every discovery and invocation. A disconnected
// session may be reopened on the next request, never by replaying the call.
func (s *service) snapshot(ctx context.Context) (*catalog, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snapshotLocked(ctx, false)
}

// Drain this service only. The existing session remains the sole owner of
// stdio. Keep the candidate private until the server has committed its rules.
func (e *Engine) Rediscover(ctx context.Context, name string, decide func(map[string]any) bool) string {
	v := e.volumes[name]
	if v == nil || v.svc == nil || v.svc.policy != nil || !e.current() || decide == nil {
		return "unavailable"
	}
	s := v.svc
	drain, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if s.inUse.Acquire(drain, allCalls) != nil {
		return "busy"
	}
	defer s.inUse.Release(allCalls)
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx.Err() != nil {
		return "failed"
	}
	// Fence workers already scheduled with an old grant, even if the
	// connection drops after the server makes its decision.
	s.epoch.Add(1)
	generation := s.generation.Load()
	opened := s.session == nil
	committed := false
	defer func() {
		if !committed && opened && s.session != nil {
			s.session.Close()
			s.session = nil
		}
	}()
	cat, err := s.snapshotLocked(ctx, true)
	if err != nil || validateCatalog(v.Mount, cat) != nil || !e.current() || generation != s.generation.Load() {
		return "failed"
	}
	preview := e.inventory(name, cat.preview)
	if preview["truncated"] == true || ctx.Err() != nil || !decide(preview) {
		return "aborted"
	}
	s.publication.Lock()
	defer s.publication.Unlock()
	if ctx.Err() != nil || !e.current() || generation != s.generation.Load() {
		return "changed"
	}
	s.last = cat.revision
	s.observed.Store(cat.preview)
	s.generation.Add(1)
	committed = true
	return "ready"
}

func (s *service) snapshotLocked(ctx context.Context, stage bool) (result *catalog, err error) {
	if !stage && s.mount.Discovery == "auto" {
		// Publish failures under the same lock as successes.
		defer func() {
			if err != nil && err != changed {
				if seen := s.observed.Load(); seen == nil || !seen.failed {
					s.observed.Store(&observedCatalog{failed: true})
					s.generation.Add(1)
				}
			}
		}()
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if s.policy != nil {
		tools, doc := supervisor.PolicyCatalog()
		c := &catalog{tools: map[string]*mcp.Tool{}, instructions: doc}
		for _, t := range tools {
			b, _ := json.Marshal(t)
			var desc mcp.Tool
			if json.Unmarshal(b, &desc) != nil {
				return nil, downstream
			}
			c.tools[desc.Name] = &desc
		}
		return c, nil
	}
	if s.session == nil {
		args := s.mount.Command
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Env = []string{"PATH=/usr/bin:/bin", "LANG=C.UTF-8"}
		if h, err := os.UserHomeDir(); err == nil {
			cmd.Env = append(cmd.Env, "HOME="+h)
		}
		client := mcp.NewClient(&mcp.Implementation{Name: "minsh", Version: "1"}, &mcp.ClientOptions{
			ToolListChangedHandler: func(context.Context, *mcp.ToolListChangedRequest) {
				s.publication.Lock()
				defer s.publication.Unlock()
				s.observed.Store(nil)
				s.generation.Add(1)
			},
		})
		if s.mount.Discovery == "auto" {
			s.hints = &catalogHints{}
		}
		sess, err := connectProvider(ctx, client, cmd, s.hints)
		if err != nil {
			return nil, downstream
		}
		s.session = sess
		if s.hints != nil {
			s.provider = providerID(args, sess.InitializeResult().ServerInfo)
		}
	}
	generation := s.generation.Load()
	cat := &catalog{tools: map[string]*mcp.Tool{}, instructions: s.session.InitializeResult().Instructions, session: s.session}
	size := len(cat.instructions)
	risks := map[string]string{}
	var unlisted []string
	cursor := ""
	for page := 0; page < 64; page++ {
		list, err := s.session.ListTools(ctx, &mcp.ListToolsParams{Cursor: cursor})
		if err != nil || list == nil {
			if !stage || errors.Is(err, io.EOF) || errors.Is(err, mcp.ErrConnectionClosed) {
				s.disconnectLocked()
			}
			return nil, downstream
		}
		b, e := json.Marshal(list)
		size += len(b)
		if e != nil || size > maxText {
			return nil, limit
		}
		var hints map[string]string
		if s.hints != nil {
			s.hints.Lock()
			hints = s.hints.page
			s.hints.Unlock()
		}
		for _, tool := range list.Tools {
			if tool == nil {
				return nil, downstream
			}
			name := url.PathEscape(tool.Name)
			if name == "." || name == ".." {
				name = strings.ReplaceAll(name, ".", "%2E")
			}
			if s.mount.Discovery != "auto" && !slices.Contains(s.mount.AllowTools, tool.Name) {
				// Keep only displayable names. Unlisted schemas and descriptions
				// must not affect validation or become visible to an agent.
				if component(name) && config.ValidRule(s.mount.Node()+"/bin/"+name, "") {
					unlisted = append(unlisted, name)
				}
				continue
			}
			if !component(name) || cat.tools[name] != nil {
				return nil, downstream
			}
			if s.mount.Discovery == "auto" && (len(cat.tools) >= 512 || tool.Name == "*" ||
				!config.ValidRule(s.mount.Node()+"/bin/"+name, "")) {
				return nil, limit
			}
			cat.tools[name] = tool
			if s.hints != nil {
				risk := hints[tool.Name]
				if risk == "" {
					risk = "unknown"
				}
				risks[name] = risk
			}
		}
		cursor = list.NextCursor
		if cursor == "" {
			revision := []any{cat.tools, risks, s.provider}
			if len(unlisted) != 0 {
				slices.Sort(unlisted)
				unlisted = slices.Compact(unlisted)
				revision = append(revision, unlisted)
			}
			b, err := json.Marshal(revision)
			if err != nil {
				return nil, downstream
			}
			s.publication.Lock()
			defer s.publication.Unlock()
			if s.generation.Load() != generation {
				return nil, changed
			}
			cat.revision = sha256.Sum256(b)
			if seen := s.observed.Load(); stage || s.last != cat.revision || seen == nil || seen.failed {
				names := make(map[string]string, len(cat.tools))
				for name, tool := range cat.tools {
					desc := ""
					if s.mount.Discovery == "auto" {
						label := []rune(tool.Description)
						desc = string(label[:min(160, len(label))])
					}
					names[name] = desc
				}
				cat.preview = &observedCatalog{tools: names, unlisted: unlisted, risks: risks, provider: s.provider, revision: cat.revision}
				if stage {
					return cat, nil
				}
				s.observed.Store(cat.preview)
				s.last = cat.revision
				s.generation.Add(1)
			}
			return cat, nil
		}
	}
	return nil, limit
}

func help(t *mcp.Tool, target string) *result {
	in, _ := json.Marshal(t.InputSchema)
	var schema jsonschema.Schema
	_ = json.Unmarshal(in, &schema)
	var names []string
	for k := range schema.Properties {
		names = append(names, k)
	}
	slices.Sort(names)
	var out strings.Builder
	fmt.Fprintf(&out, "NAME\n  %s - %s\nUSAGE\n  %s [--field VALUE ... | JSON object]\n  echo 'JSON_OBJECT' | %s\nOPTIONS\n", t.Name, t.Description, target, target)
	for _, key := range names {
		field := schema.Properties[key]
		status := "optional"
		if slices.Contains(schema.Required, key) {
			status = "required"
		}
		typ := "JSON"
		if field != nil && field.Type != "" {
			typ = field.Type
		}
		details, _ := json.Marshal(field)
		fmt.Fprintf(&out, "  --%s  %s  %s  %s\n", key, typ, status, details)
	}
	out.WriteString(example(&schema, target))
	// Preserve constraints outside individual properties, including $defs.
	fmt.Fprintf(&out, "INPUT SCHEMA\n%s\nRETURNS\n", in)
	if t.OutputSchema == nil {
		out.WriteString("Return schema not specified")
	} else {
		data, _ := json.Marshal(t.OutputSchema)
		out.Write(data)
		out.WriteString(projectionExample(data))
	}
	return text(out.String(), nil)
}

// The schema validator operates on native Go numbers. Preserve integral JSON
// values exactly, and keep the original argument representation for transport.
func native(v any) (any, error) {
	switch x := v.(type) {
	case json.Number:
		if n, e := x.Int64(); e == nil {
			return n, nil
		}
		if !strings.ContainsAny(x.String(), ".Ee") {
			return nil, syntax
		}
		f, e := x.Float64()
		if e != nil {
			return nil, syntax
		}
		return f, nil
	case []any:
		a := make([]any, len(x))
		for i, y := range x {
			z, e := native(y)
			if e != nil {
				return nil, e
			}
			a[i] = z
		}
		return a, nil
	case object:
		a := object{}
		for k, y := range x {
			z, e := native(y)
			if e != nil {
				return nil, e
			}
			a[k] = z
		}
		return a, nil
	}
	return v, nil
}

var invalidSchema = errors.New("unsupported input schema")
var unknownArgument = errors.New("unknown tool argument. Run the same tool with --help and use its declared parameter names")

// CheckProvider opens a separate stdio session for discovery only.
func CheckProvider(ctx context.Context, mount model.Mount) (int, error) {
	if mount.Type != "mcp" || len(mount.Command) == 0 || mount.Discovery != "auto" && len(mount.AllowTools) == 0 {
		return 0, unavailable
	}
	srv := &service{mount: mount}
	defer srv.close()
	cat, err := srv.snapshot(ctx)
	if err != nil {
		return 0, err
	}
	if err := validateCatalog(mount, cat); err != nil {
		return 0, err
	}
	return len(cat.tools), nil
}

func validateCatalog(mount model.Mount, cat *catalog) error {
	expected := make(map[string]bool)
	for _, name := range mount.AllowTools {
		expected[name] = true
	}
	for _, tool := range cat.tools {
		if _, _, err := inputSchema(tool); err != nil {
			return err
		}
		delete(expected, tool.Name)
	}
	if len(expected) != 0 {
		return fmt.Errorf("catalog missing %d allowed tool(s)", len(expected))
	}
	return nil
}

func inputSchema(t *mcp.Tool) (*jsonschema.Schema, *jsonschema.Resolved, error) {
	b, err := json.Marshal(t.InputSchema)
	var schema jsonschema.Schema
	if err != nil || t.InputSchema == nil || json.Unmarshal(b, &schema) != nil {
		return nil, nil, invalidSchema
	}
	resolved, err := schema.Resolve(nil)
	if err != nil {
		return nil, nil, invalidSchema
	}
	return &schema, resolved, nil
}

// For simple named parameters, catch typos even when the provider omitted
// additionalProperties. Dictionaries and composed schemas use their own rules.
func namedParameters(s *jsonschema.Schema) bool {
	return len(s.Properties) > 0 && s.AdditionalProperties == nil &&
		s.PatternProperties == nil && s.PropertyNames == nil && s.UnevaluatedProperties == nil &&
		s.Ref == "" && s.DynamicRef == "" && s.AllOf == nil && s.OneOf == nil && s.AnyOf == nil &&
		s.If == nil && s.Not == nil && s.DependentSchemas == nil && s.DependentRequired == nil &&
		s.DependencySchemas == nil && s.DependencyStrings == nil && s.Enum == nil && s.Const == nil &&
		s.MinProperties == nil
}

func arguments(t *mcp.Tool, c command) (object, error) {
	schema, resolved, e := inputSchema(t)
	if e != nil {
		return nil, e
	}
	args := c.input
	if args == nil {
		args = object{}
		if len(c.args) == 1 && !strings.HasPrefix(c.args[0], "--") {
			args, e = jsonObject(c.args[0])
			if e != nil {
				return nil, e
			}
		} else {
			for a := c.args; len(a) > 0; {
				key, value, ok := strings.Cut(a[0], "=")
				if !strings.HasPrefix(key, "--") || len(key) <= 2 {
					return nil, syntax
				}
				key = key[2:]
				field := schema.Properties[key]
				if field == nil {
					return nil, unknownArgument
				}
				a = a[1:]
				if _, dup := args[key]; dup {
					return nil, errors.New("duplicate tool option. Supply each parameter once")
				}
				if !ok {
					if len(a) == 0 || strings.HasPrefix(a[0], "--") {
						return nil, optionError(key, field)
					}
					value = a[0]
					a = a[1:]
				}
				if field.Type == "" {
					return nil, errors.New("ambiguous option type. Check --help and supply one JSON object")
				}
				if field.Type == "string" {
					args[key] = value
				} else {
					args[key], e = jsonValue(value)
					if e != nil {
						return nil, optionError(key, field)
					}
				}
			}
		}
	}
	if namedParameters(schema) {
		for key := range args {
			if _, declared := schema.Properties[key]; !declared && !slices.Contains(schema.Required, key) {
				return nil, unknownArgument
			}
		}
	}
	clean, e := native(args)
	if e != nil || resolved.Validate(clean) != nil {
		for _, k := range schema.Required {
			if _, ok := args[k]; !ok && optionName.MatchString(k) {
				return nil, fmt.Errorf("missing required --%s. Check --help for its type", k)
			}
		}
		if obj, ok := clean.(object); ok {
			for _, k := range namesInOrder(obj) {
				if f := schema.Properties[k]; f != nil && f.Type != "" && f.Ref == "" {
					if single, err := f.Resolve(nil); err == nil && single.Validate(obj[k]) != nil {
						return nil, optionError(k, f)
					}
				}
			}
		}
		return nil, errors.New("arguments do not match the input schema. Check --help for required fields, types and allowed values")
	}
	return args, nil
}

// Never apply rules derived from one catalog to a later tools/list reply.
func (v *volume) snapshot(ctx context.Context) (*catalog, error) {
	cat, err := v.svc.snapshot(ctx)
	if err == nil && v.inherited != nil && cat.revision != v.inherited.revision {
		return nil, changed
	}
	return cat, err
}

func (v *volume) prepareTool(ctx context.Context, c command, current func() bool, mode string) (func(context.Context) (*result, error), error) {
	s := v.svc
	if err := s.inUse.Acquire(ctx, 1); err != nil {
		return nil, err
	}
	defer s.inUse.Release(1)
	if v.admission != nil && *v.admission != s.epoch.Load() {
		return nil, changed
	}
	cat, e := v.snapshot(ctx)
	if e != nil {
		return nil, e
	}
	name := c.parts[3]
	tool := cat.tools[name]
	if tool == nil {
		return nil, unavailable
	}
	if len(c.args) == 1 && c.args[0] == "--help" {
		return func(context.Context) (*result, error) { return help(tool, c.target), nil }, nil
	}
	args, e := arguments(tool, c)
	if e != nil {
		return nil, e
	}
	// Other calls can continue during the dialog. Revalidate before issuing
	// even a background job ID, and again when the operation actually runs.
	generation := s.generation.Load()
	if mode == "ask" {
		prompt := Approval{Target: c.target, Background: c.background, revision: cat.revision, generation: generation}
		if err := confirm(ctx, prompt); err != nil {
			return nil, err
		}
		fresh, err := s.snapshot(ctx)
		if err != nil || fresh.revision != cat.revision || s.generation.Load() != generation || !current() || ctx.Err() != nil {
			return nil, changed
		}
	} else if mode != "allow" {
		return nil, unavailable
	}
	return func(ctx context.Context) (*result, error) {
		if err := s.inUse.Acquire(ctx, 1); err != nil {
			return nil, err
		}
		defer s.inUse.Release(1)
		if v.admission != nil && *v.admission != s.epoch.Load() {
			return nil, changed
		}
		fresh, e := s.snapshot(ctx)
		if e != nil {
			return nil, e
		}
		if fresh.revision != cat.revision || mode == "ask" && s.generation.Load() != generation || !current() || ctx.Err() != nil {
			return nil, changed
		}
		if s.policy != nil {
			response := s.policy.CallPolicy(tool.Name, args)
			var r result
			b, err := json.Marshal(response)
			if err != nil || json.Unmarshal(b, &r) != nil || r.IsError {
				return nil, downstream
			}
			return &r, nil
		}
		r, e := fresh.session.CallTool(ctx, &mcp.CallToolParams{Name: tool.Name, Arguments: args})
		if e != nil || r == nil {
			// A late failure must not disconnect a replacement session.
			if errors.Is(e, io.EOF) || errors.Is(e, io.ErrUnexpectedEOF) ||
				errors.Is(e, mcp.ErrConnectionClosed) || errors.Is(e, downstream) || errors.Is(e, limit) {
				s.mu.Lock()
				if s.session == fresh.session {
					s.disconnectLocked()
				}
				s.mu.Unlock()
			}
			// A transport error cannot prove that the provider did nothing.
			return nil, unknownOutcome
		}
		if r.IsError {
			return failure(errors.New("downstream tool returned an error")), nil
		}
		return r, nil
	}, nil
}
