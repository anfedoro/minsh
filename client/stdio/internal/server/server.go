// Package server implements the MCP protocol boundary of MINSH.
//
// It exposes the stable Machine Shell v0 tool surface with deterministic
// structured results and safe transport handling.
package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"minsh/client/stdio/internal/config"
	minsherrors "minsh/client/stdio/internal/errors"
	"minsh/client/stdio/internal/executor"
	"minsh/client/stdio/internal/filesystem"
	"minsh/client/stdio/internal/models"
	"minsh/client/stdio/internal/telemetry"
)

// Tool schema bytes selected per tool name (generated in schemas.go).
var toolInputSchemas = map[string]json.RawMessage{
	"pdf.info":       withTelemetryInput(pdfInfoInputSchema),
	"pdf.read_pages": withTelemetryInput(pdfPagesInputSchema),
	"image.read":     withTelemetryInput(imageInputSchema),
	"fs.read":        withTelemetryInput(fsreadInputSchema),
	"fs.list":        withTelemetryInput(fslistInputSchema),
	"search.text":    withTelemetryInput(searchtextInputSchema),
	"fs.write":       withTelemetryInput(fswriteInputSchema),
	"fs.apply_edit":  withTelemetryInput(fsapplyeditInputSchema),
	"proc.run":       withTelemetryInput(procrunInputSchema),
}

var toolOutputSchemas = map[string]json.RawMessage{
	"pdf.info":       withTelemetryOutput(pdfInfoOutputSchema, false),
	"pdf.read_pages": withTelemetryOutput(pdfPagesOutputSchema, false),
	"image.read":     withTelemetryOutput(imageOutputSchema, false),
	"fs.read":        withTelemetryOutput(fsreadOutputSchema, false),
	"fs.list":        withTelemetryOutput(fslistOutputSchema, false),
	"search.text":    withTelemetryOutput(searchtextOutputSchema, false),
	"fs.write":       withTelemetryOutput(fswriteOutputSchema, false),
	"fs.apply_edit":  withTelemetryOutput(fsapplyeditOutputSchema, false),
	"proc.run":       withTelemetryOutput(procrunOutputSchema, true),
}

// Server is the MINSH MCP server boundary over the domain services.
type Server struct {
	mcpServer      *mcp.Server
	fixedProject   *filesystem.Service
	accessRoot     *filesystem.Service
	temporary      *filesystem.Service
	temporaryAlias string
	cfg            config.MinshConfig
	log            *slog.Logger
	capabilities   json.RawMessage
	telemetrySink  telemetry.Sink
	approvalMu     sync.Mutex
	approvals      map[string]pendingApproval
}

// New creates the MCP server for the given configuration and builds the
// session capability snapshot after configuration resolution.
func New(cfg config.MinshConfig, project string) (*Server, error) {
	if cfg.Workspace == "" {
		return nil, errors.New("missing configured workspace access root")
	}
	resolved := cfg.Resolved()
	if err := resolved.Policy.Validate(); err != nil {
		return nil, err
	}
	area, err := filesystem.New(resolved.Workspace, filesystem.Options{
		MaxReadBytes:     resolved.MaxReadBytes,
		MaxListEntries:   resolved.MaxListEntries,
		MaxSearchResults: resolved.MaxSearchResults,
		Limits:           resolved.FilesystemLimits,
	})
	if err != nil {
		return nil, err
	}
	// Diagnostics go to stderr only; stdout carries MCP protocol data only.
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	mcpServer := mcp.NewServer(
		&mcp.Implementation{
			Name:        "minsh",
			Version:     "0.1.0",
			Description: "Machine Intelligence Shell operating environment interface.",
		},
		&mcp.ServerOptions{
			Logger: log,
			Capabilities: &mcp.ServerCapabilities{
				Resources: &mcp.ResourceCapabilities{Subscribe: false, ListChanged: false},
				Tools:     &mcp.ToolCapabilities{ListChanged: false},
			},
		},
	)
	s := &Server{mcpServer: mcpServer, cfg: resolved, log: log}
	if project == "" {
		s.accessRoot = area
	} else {
		s.fixedProject, err = area.OpenProject(project)
		area.Close()
		if err != nil {
			return nil, err
		}
	}
	s.telemetrySink, err = telemetry.Open(resolved.TelemetryLog)
	if err != nil {
		_ = s.Close()
		return nil, err
	}
	if resolved.TemporaryAccess {
		s.temporaryAlias = filesystem.SystemTemporaryDirectory()
		if err := filesystem.ValidateTemporaryDirectory(s.temporaryAlias); err != nil {
			_ = s.Close()
			return nil, err
		}
		s.temporary, err = filesystem.New(s.temporaryAlias, filesystem.Options{
			MaxReadBytes: resolved.MaxReadBytes, MaxListEntries: resolved.MaxListEntries,
			MaxSearchResults: resolved.MaxSearchResults, Limits: resolved.FilesystemLimits, AbsoluteResults: true,
		})
		if err != nil {
			_ = s.Close()
			return nil, err
		}
		if err := filesystem.ValidateTemporaryDirectory(s.temporary.Root()); err != nil {
			_ = s.Close()
			return nil, err
		}
	}
	s.capabilities, err = buildCapabilities(resolved, s.fixedProject, s.temporary)
	if err != nil {
		_ = s.Close()
		return nil, err
	}
	s.registerTools()
	s.registerResources()
	return s, nil
}

// Run serves MCP over stdio until the context is canceled or the transport
// closes. stdin EOF ends the session after in-flight handlers have flushed
// their responses (see stdio.go for the EOF drain delay).
func (s *Server) Run(ctx context.Context) error {
	return s.run(ctx, stdioTransportFor())
}

// run serves MCP over an arbitrary transport (stdio in production, in-memory
// pipes in tests).
func (s *Server) run(ctx context.Context, t mcp.Transport) error {
	defer s.Close()
	return s.mcpServer.Run(ctx, t)
}

// Close releases both allowed filesystem roots and the optional telemetry sink.
func (s *Server) Close() error {
	if s.temporary != nil {
		_ = s.temporary.Close()
	}
	if s.telemetrySink != nil {
		_ = s.telemetrySink.Close()
	}
	if s.fixedProject != nil {
		return s.fixedProject.Close()
	}
	return s.accessRoot.Close()
}

func (s *Server) filesystemForPath(project *filesystem.Service, path string) (*filesystem.Service, string) {
	if s.temporary != nil {
		for _, root := range []string{s.temporaryAlias, s.temporary.Root()} {
			if relative, ok := filesystem.RelativeToRoot(root, path); ok {
				return s.temporary, relative
			}
		}
	}
	return project, path
}

// registerTools adds the tools enabled by the operator policy.
func (s *Server) registerTools() {
	for _, name := range toolOrder {
		if s.cfg.Policy.DecisionFor(name) == config.Deny {
			continue
		}
		ann := toolAnnotations[name]
		destructive, openWorld := ann.Destructive, ann.OpenWorld
		inputSchema := toolInputSchemas[name]
		if s.accessRoot != nil {
			inputSchema = withRequiredProject(inputSchema)
		}
		tool := &mcp.Tool{
			Name:        name,
			Description: toolDescriptions[name],
			Annotations: &mcp.ToolAnnotations{
				ReadOnlyHint:    ann.ReadOnly,
				IdempotentHint:  ann.Idempotent,
				DestructiveHint: &destructive,
				OpenWorldHint:   &openWorld,
			},
			InputSchema:  inputSchema,
			OutputSchema: toolOutputSchemas[name],
		}
		s.mcpServer.AddTool(tool, s.toolHandler(name))
	}
}

func (s *Server) registerResources() {
	s.mcpServer.AddResource(&mcp.Resource{
		Name: "capabilities", URI: capabilitiesURI, MIMEType: "application/json",
		Description: "Deterministic capabilities snapshot for this MINSH server session.",
		Size:        int64(len(s.capabilities)),
	}, func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		if req.Params.URI != capabilitiesURI {
			return nil, mcp.ResourceNotFoundError(req.Params.URI)
		}
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: capabilitiesURI, MIMEType: "application/json", Text: string(s.capabilities)}}}, nil
	})
}

// toolHandler adapts one registered tool to the low-level SDK handler.
func (s *Server) toolHandler(name string) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args, err := decodeArguments(req.Params.Arguments)
		if err != nil {
			return nil, err
		}
		ctx, input, err := s.authorize(ctx, req, name, args)
		if err != nil {
			return toolError(name, err), nil
		}
		if input != nil {
			return input, nil
		}
		out, ierr := s.invoke(ctx, name, args)
		if ierr != nil {
			return toolError(name, ierr), nil
		}
		res, rerr := renderCallResult(out)
		if rerr != nil {
			return toolError(name, rerr), nil
		}
		return res, nil
	}
}

// invoke dispatches one validated tool call to the domain service.
func (s *Server) invoke(ctx context.Context, name string, args map[string]any) (res any, err error) {
	decision := s.cfg.Policy.DecisionFor(name)
	if decision == config.Deny || (decision == config.Ask && ctx.Value(approvalKey{}) != name) {
		return nil, minsherrors.InvalidInputf("operation %s is not authorized by server policy", name)
	}
	if toolAnnotations[name].ReadOnly {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(s.cfg.DefaultTimeout*float64(time.Second)))
		defer cancel()
	}
	requested, parseErr := argBool(args, "telemetry", false)
	if parseErr != nil {
		return nil, parseErr
	}
	var collector *telemetry.Collector
	if requested || s.telemetrySink != nil {
		collector = telemetry.New(name, requested)
		ctx = telemetry.WithCollector(ctx, collector)
	}
	res, err = func() (result any, resultErr error) {
		defer func() {
			if r := recover(); r != nil {
				s.log.Error("tool handler panicked", "tool", name, "panic", r)
				result = nil
				resultErr = errors.New("tool handler panicked")
			}
		}()
		project := s.fixedProject
		if s.accessRoot != nil {
			path, err := argString(args, "project")
			if err != nil {
				return nil, err
			}
			project, err = s.accessRoot.OpenProject(path)
			if err != nil {
				return nil, minsherrors.InvalidInputf("project must identify an existing directory below the configured access root")
			}
			defer project.Close()
		} else if _, supplied := args["project"]; supplied {
			return nil, minsherrors.InvalidInputf("project is fixed at startup; omit the project argument")
		}
		switch name {
		case "pdf.info":
			return s.handlePDFInfo(ctx, project, args)
		case "pdf.read_pages":
			return s.handlePDFPages(ctx, project, args)
		case "image.read":
			return s.handleImage(ctx, project, args)
		case "fs.read":
			return s.handleRead(ctx, project, args)
		case "fs.list":
			return s.handleList(ctx, project, args)
		case "search.text":
			return s.handleSearch(ctx, project, args)
		case "fs.write":
			return s.handleWrite(ctx, project, args)
		case "fs.apply_edit":
			return s.handleApplyEdit(ctx, project, args)
		case "proc.run":
			return s.handleRun(ctx, project, args)
		}
		return nil, minsherrors.InvalidInputf("unknown tool %q", name)
	}()
	outcome, errorKind := "success", ""
	if err != nil {
		outcome, errorKind = "error", classifyError(err)
	}
	if result, ok := res.(*models.ProcessResult); ok {
		if result != nil && collector != nil {
			collector.SetProcessBytes(result.StdoutBytes, result.StderrBytes, result.StdoutTruncated || result.StderrTruncated)
		}
		if err == nil && result != nil {
			outcome = result.Outcome
		}
	}
	switch result := res.(type) {
	case *models.ReadResult:
		if collector != nil && result != nil {
			collector.SetTruncated(result.Truncated)
		}
	case *models.ListResult:
		if collector != nil && result != nil {
			collector.SetTruncated(result.Truncated)
		}
	case *models.SearchResult:
		if collector != nil && result != nil {
			collector.SetTruncated(result.Truncated)
		}
	}
	if requested && err == nil {
		attachTelemetry(res, collector.SnapshotResult())
	}
	if s.telemetrySink != nil {
		if emitErr := s.telemetrySink.Emit(collector.Event(outcome, errorKind)); emitErr != nil {
			s.log.Error("telemetry sink write failed", "tool", name)
		}
	}
	return res, err
}

func (s *Server) handleImage(ctx context.Context, project *filesystem.Service, args map[string]any) (any, error) {
	path, err := argString(args, "path")
	if err != nil {
		return nil, err
	}
	format, err := argStringDefault(args, "format", "original")
	if err != nil {
		return nil, err
	}
	side, err := argInt(args, "max_side", 0)
	if err != nil {
		return nil, err
	}
	if _, present := args["max_side"]; present && side <= 0 {
		return nil, minsherrors.InvalidInputf("max_side must be positive")
	}
	fs, path := s.filesystemForPath(project, path)
	return fs.ReadImage(ctx, path, format, side)
}

func (s *Server) handleRead(ctx context.Context, project *filesystem.Service, args map[string]any) (any, error) {
	path, err := argString(args, "path")
	if err != nil {
		return nil, err
	}
	offsetLines, err := argInt(args, "offset_lines", 0)
	if err != nil {
		return nil, err
	}
	limitLines, err := argOptionalInt(args, "limit_lines")
	if err != nil {
		return nil, err
	}
	maxBytes, err := argInt(args, "max_bytes", 64*1024)
	if err != nil {
		return nil, err
	}
	if int64(maxBytes) > s.cfg.MaxReadBytes {
		maxBytes = int(s.cfg.MaxReadBytes)
	}
	offset, err := argInt(args, "offset_bytes", 0)
	if err != nil {
		return nil, err
	}
	fs, path := s.filesystemForPath(project, path)
	return fs.ReadWithContext(ctx, &models.ReadRequest{
		OffsetBytes: offset,
		Path:        path,
		OffsetLines: offsetLines,
		LimitLines:  limitLines,
		MaxBytes:    int64(maxBytes),
	})
}

func (s *Server) handleList(ctx context.Context, project *filesystem.Service, args map[string]any) (any, error) {
	path, err := argStringDefault(args, "path", ".")
	if err != nil {
		return nil, err
	}
	showHidden, err := argBool(args, "show_hidden", false)
	if err != nil {
		return nil, err
	}
	limit, err := argInt(args, "limit", 1000)
	if err != nil {
		return nil, err
	}
	if int64(limit) > int64(s.cfg.MaxListEntries) {
		limit = s.cfg.MaxListEntries
	}
	offset, err := argInt(args, "offset", 0)
	if err != nil {
		return nil, err
	}
	fs, path := s.filesystemForPath(project, path)
	return fs.ListWithContext(ctx, &models.ListRequest{
		Offset:     offset,
		Path:       path,
		ShowHidden: showHidden,
		Limit:      limit,
	})
}

func (s *Server) handleSearch(ctx context.Context, project *filesystem.Service, args map[string]any) (any, error) {
	pattern, err := argString(args, "pattern")
	if err != nil {
		return nil, err
	}
	root, err := argStringDefault(args, "root", ".")
	if err != nil {
		return nil, err
	}
	include, err := argStringArray(args, "include", false)
	if err != nil {
		return nil, err
	}
	exclude, err := argStringArray(args, "exclude", false)
	if err != nil {
		return nil, err
	}
	caseSensitive, err := argBool(args, "case_sensitive", true)
	if err != nil {
		return nil, err
	}
	contextLines, err := argInt(args, "context", 0)
	if err != nil {
		return nil, err
	}
	maxResults, err := argInt(args, "max_results", 100)
	if err != nil {
		return nil, err
	}
	if int64(maxResults) > int64(s.cfg.MaxSearchResults) {
		maxResults = s.cfg.MaxSearchResults
	}
	offset, err := argInt(args, "offset", 0)
	if err != nil {
		return nil, err
	}
	fs, root := s.filesystemForPath(project, root)
	return fs.SearchWithContext(ctx, &models.SearchRequest{
		Offset:        offset,
		Pattern:       pattern,
		Root:          root,
		Include:       include,
		Exclude:       exclude,
		CaseSensitive: caseSensitive,
		Context:       contextLines,
		MaxResults:    maxResults,
	})
}

func (s *Server) handleWrite(ctx context.Context, project *filesystem.Service, args map[string]any) (any, error) {
	path, err := argString(args, "path")
	if err != nil {
		return nil, err
	}
	content, err := argString(args, "content")
	if err != nil {
		return nil, err
	}
	expectedSHA, err := argOptionalString(args, "expected_sha256")
	if err != nil {
		return nil, err
	}
	createParents, err := argBool(args, "create_parents", false)
	if err != nil {
		return nil, err
	}
	fs, path := s.filesystemForPath(project, path)
	return fs.Write(&models.WriteRequest{
		Path:           path,
		Content:        content,
		ExpectedSHA256: expectedSHA,
		CreateParents:  createParents,
	})
}

func (s *Server) handleApplyEdit(ctx context.Context, project *filesystem.Service, args map[string]any) (any, error) {
	path, err := argString(args, "path")
	if err != nil {
		return nil, err
	}
	expectedSHA, err := argString(args, "expected_sha256")
	if err != nil {
		return nil, err
	}
	oldText, err := argString(args, "old_text")
	if err != nil {
		return nil, err
	}
	newText, err := argString(args, "new_text")
	if err != nil {
		return nil, err
	}
	replaceAll, err := argBool(args, "replace_all", false)
	if err != nil {
		return nil, err
	}
	fs, path := s.filesystemForPath(project, path)
	return fs.ApplyEdit(&models.ApplyEditRequest{
		Path:           path,
		ExpectedSHA256: expectedSHA,
		OldText:        oldText,
		NewText:        newText,
		ReplaceAll:     replaceAll,
	})
}

func (s *Server) handleRun(ctx context.Context, project *filesystem.Service, args map[string]any) (any, error) {
	argv, err := argStringArray(args, "argv", true)
	if err != nil {
		return nil, err
	}
	cwd, err := argStringDefault(args, "cwd", ".")
	if err != nil {
		return nil, err
	}
	env, err := argStringObject(args, "env")
	if err != nil {
		return nil, err
	}
	stdin, err := argOptionalString(args, "stdin")
	if err != nil {
		return nil, err
	}
	timeout, err := argFloat(args, "timeout")
	if err != nil {
		return nil, err
	}
	actualTimeout := s.cfg.DefaultTimeout
	if timeout != nil {
		actualTimeout = *timeout
	}
	stdoutLimit, err := argInt(args, "stdout_limit", 1024*1024)
	if err != nil {
		return nil, err
	}
	stderrLimit, err := argInt(args, "stderr_limit", 1024*1024)
	if err != nil {
		return nil, err
	}
	if int64(stdoutLimit) > s.cfg.MaxProcessOutputBytes {
		stdoutLimit = int(s.cfg.MaxProcessOutputBytes)
	}
	if int64(stderrLimit) > s.cfg.MaxProcessOutputBytes {
		stderrLimit = int(s.cfg.MaxProcessOutputBytes)
	}
	fs, cwd := s.filesystemForPath(project, cwd)
	absCwd, _, err := fs.ResolveDirectory(cwd)
	if err != nil {
		return nil, err
	}
	return executor.Run(ctx, &models.RunRequest{
		Argv:        argv,
		Cwd:         filepath.ToSlash(absCwd),
		Env:         env,
		Stdin:       stdin,
		Timeout:     actualTimeout,
		StdoutLimit: int64(stdoutLimit),
		StderrLimit: int64(stderrLimit),
	}, nil)
}

// decodeArguments normalizes the raw tools/call arguments, mirroring the
// Python server: absent or null arguments decode to an empty object, and a
// non-object arguments value is rejected as invalid JSON-RPC parameters.
func decodeArguments(raw json.RawMessage) (map[string]any, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return map[string]any{}, nil
	}
	if trimmed[0] != '{' {
		return nil, invalidParams()
	}
	args := map[string]any{}
	if err := json.Unmarshal(trimmed, &args); err != nil {
		return nil, invalidParams()
	}
	return args, nil
}

func invalidParams() error {
	return &jsonrpc.Error{
		Code:    jsonrpc.CodeInvalidParams,
		Message: "Invalid request parameters",
		Data:    json.RawMessage(`""`),
	}
}

// toolError renders a failed tool invocation as an MCP tool error result
// with the same "Error executing tool <name>: <message>" text as the Python
// server. Non-domain errors are sanitized so internal state never reaches
// the wire.
func toolError(name string, err error) *mcp.CallToolResult {
	var base *minsherrors.MinshError
	if !errors.As(err, &base) {
		err = minsherrors.InvalidInputf("internal error")
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: "Error executing tool " + name + ": " + err.Error()}},
		IsError: true,
	}
}

// renderCallResult renders a domain result into compact structured JSON and a
// deterministic pretty-printed text rendering.
func renderCallResult(result any) (*mcp.CallToolResult, error) {
	if img, ok := result.(*models.ImageResult); ok {
		return &mcp.CallToolResult{StructuredContent: img, Content: []mcp.Content{&mcp.ImageContent{Data: img.Data, MIMEType: img.MIMEType}}}, nil
	}
	if pages, ok := result.(*models.PDFPages); ok && pages.Format == "image" {
		content := make([]mcp.Content, 0, len(pages.Pages))
		for _, page := range pages.Pages {
			content = append(content, &mcp.ImageContent{MIMEType: "image/png", Data: page.PNG})
		}
		return &mcp.CallToolResult{StructuredContent: pages, Content: content}, nil
	}
	compact, pretty, err := renderResult(result)
	if err != nil {
		return nil, minsherrors.InvalidInputf("internal error")
	}
	return &mcp.CallToolResult{
		Content:           []mcp.Content{&mcp.TextContent{Text: string(pretty)}},
		StructuredContent: json.RawMessage(compact),
	}, nil
}

// ---------------------------------------------------------------------------
// Argument decoding helpers.
//
// The decoders implement the same lax numeric semantics as the Python
// reference (pydantic v2 lax mode): integer fields accept integer-valued
// JSON numbers, and unknown keys are ignored. Error texts are Go-specific
// but stable; they are tool errors, not protocol errors.
// ---------------------------------------------------------------------------

// jsonKind names the dynamic JSON kind of a decoded argument for error texts.
func jsonKind(v any) string {
	switch v := v.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case string:
		return "string"
	case float64:
		if v == math.Trunc(v) && v >= math.MinInt64 && v <= math.MaxInt64 {
			return "integer"
		}
		return "number"
	case []any:
		if isStringArray(v) {
			return "array of strings"
		}
		return "array"
	case map[string]any:
		if isStringObject(v) {
			return "object of strings"
		}
		return "object"
	default:
		return "value"
	}
}

func isStringArray(v []any) bool {
	for _, e := range v {
		if _, ok := e.(string); !ok {
			return false
		}
	}
	return true
}

func isStringObject(v map[string]any) bool {
	for _, e := range v {
		if _, ok := e.(string); !ok {
			return false
		}
	}
	return true
}

func argString(args map[string]any, key string) (string, error) {
	v, present := args[key]
	if !present {
		return "", minsherrors.InvalidInputf("required argument %q is missing", key)
	}
	s, ok := v.(string)
	if !ok {
		return "", minsherrors.InvalidInputf("argument %q: expected string, got %s", key, jsonKind(v))
	}
	return s, nil
}

func argStringDefault(args map[string]any, key, def string) (string, error) {
	v, present := args[key]
	if !present {
		return def, nil
	}
	s, ok := v.(string)
	if !ok {
		return "", minsherrors.InvalidInputf("argument %q: expected string, got %s", key, jsonKind(v))
	}
	return s, nil
}

func argOptionalString(args map[string]any, key string) (*string, error) {
	v, present := args[key]
	if !present || v == nil {
		return nil, nil
	}
	s, ok := v.(string)
	if !ok {
		return nil, minsherrors.InvalidInputf("argument %q: expected string, got %s", key, jsonKind(v))
	}
	return &s, nil
}

func argInt(args map[string]any, key string, def int) (int, error) {
	v, present := args[key]
	if !present {
		return def, nil
	}
	return decodeInt(v, key)
}

func decodeInt(v any, key string) (int, error) {
	f, ok := v.(float64)
	maxExclusive := math.Ldexp(1, strconv.IntSize-1)
	if !ok || f != math.Trunc(f) || f < -maxExclusive || f >= maxExclusive {
		return 0, minsherrors.InvalidInputf("argument %q: expected integer, got %s", key, jsonKind(v))
	}
	return int(f), nil
}

func argOptionalInt(args map[string]any, key string) (*int, error) {
	v, present := args[key]
	if !present || v == nil {
		return nil, nil
	}
	i, err := decodeInt(v, key)
	if err != nil {
		return nil, err
	}
	return &i, nil
}

func argBool(args map[string]any, key string, def bool) (bool, error) {
	v, present := args[key]
	if !present {
		return def, nil
	}
	b, ok := v.(bool)
	if !ok {
		return false, minsherrors.InvalidInputf("argument %q: expected boolean, got %s", key, jsonKind(v))
	}
	return b, nil
}

// argStringArray decodes a list-of-strings argument. Absent or null values
// decode to the empty list (Python: list[str] | None = None with `or []`),
// unless required, in which case an absent value is a missing-argument error.
func argStringArray(args map[string]any, key string, required bool) ([]string, error) {
	v, present := args[key]
	if !present {
		if required {
			return nil, minsherrors.InvalidInputf("required argument %q is missing", key)
		}
		return []string{}, nil
	}
	if v == nil {
		return []string{}, nil
	}
	arr, ok := v.([]any)
	if !ok || !isStringArray(arr) {
		return nil, minsherrors.InvalidInputf("argument %q: expected array of strings, got %s", key, jsonKind(v))
	}
	out := make([]string, len(arr))
	for i, e := range arr {
		out[i] = e.(string)
	}
	return out, nil
}

// argStringObject decodes a string-keyed map-of-strings argument. Absent or
// null values decode to nil (Python: dict[str, str] | None = None).
func argStringObject(args map[string]any, key string) (map[string]string, error) {
	v, present := args[key]
	if !present || v == nil {
		return nil, nil
	}
	obj, ok := v.(map[string]any)
	if !ok || !isStringObject(obj) {
		return nil, minsherrors.InvalidInputf("argument %q: expected object of strings, got %s", key, jsonKind(v))
	}
	out := make(map[string]string, len(obj))
	for k, val := range obj {
		out[k] = val.(string)
	}
	return out, nil
}

// argFloat decodes a nullable number argument (Python: float | None).
func argFloat(args map[string]any, key string) (*float64, error) {
	v, present := args[key]
	if !present || v == nil {
		return nil, nil
	}
	f, ok := v.(float64)
	if !ok {
		return nil, minsherrors.InvalidInputf("argument %q: expected number, got %s", key, jsonKind(v))
	}
	return &f, nil
}
