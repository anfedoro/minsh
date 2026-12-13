// Package supervisor implements the in-process Supervisor MCP endpoint.
package supervisor

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/BurntSushi/toml"
	"minsh/client/internal/localservice"
	versioninfo "minsh/client/internal/version"
)

const (
	PolicyLocalID   = "supervisor-policy"
	PolicyTool      = "supervisor_policy_get"
	PolicyListTool  = "supervisor_policy_list"
	StateTool       = "supervisor_state_get"
	StateUpdateTool = "supervisor_state_update"
)

const (
	SUPERVISOR_POLICY_LOCAL_ID   = PolicyLocalID
	SUPERVISOR_POLICY_TOOL       = PolicyTool
	SUPERVISOR_POLICY_LIST_TOOL  = PolicyListTool
	SUPERVISOR_STATE_TOOL        = StateTool
	SUPERVISOR_STATE_UPDATE_TOOL = StateUpdateTool
)

type EndpointMetadata struct{ LocalID, Name, Description, Transport string }
type EndpointState = localservice.State

const (
	StateStopped  = localservice.StateStopped
	StateStarting = localservice.StateStarting
	StateReady    = localservice.StateReady
	StateFailed   = localservice.StateFailed
)

const initializeInstructions = "Explicit approval is required for mutating execution, commit, push, and deploy, with clear approval boundaries. Material scope changes require renewed approval. Preserve pre-existing user changes. Agent claims are not authoritative evidence. Higher-priority instructions override. Invalid or unavailable policy means no mutating execution. Choose the task-appropriate policy profile when profile-specific orchestration is needed."

type Endpoint struct {
	policyFile string
	profiles   map[string]string
	stateStore StateStore
	mu         sync.RWMutex
	state      EndpointState
	failure    string
	outputs    chan []byte
	failures   chan string
	stop       chan struct{}
	once       sync.Once
	eventSink  localservice.EventSink
}

func New(policyFile string) *Endpoint {
	return &Endpoint{policyFile: policyFile, state: StateStopped, outputs: make(chan []byte, 64), failures: make(chan string, 8)}
}

func NewWithProfiles(policyFile string, profiles map[string]string) *Endpoint {
	copyProfiles := make(map[string]string, len(profiles))
	for name, path := range profiles {
		copyProfiles[name] = path
	}
	e := New(policyFile)
	e.profiles = copyProfiles
	return e
}

// NewSupervisorPolicyCapability is the descriptive constructor used by callers
// that mirror the Python capability name.
func NewSupervisorPolicyCapability(policyFile string) *Endpoint { return New(policyFile) }
func (e *Endpoint) Metadata() EndpointMetadata {
	return EndpointMetadata{PolicyLocalID, "Supervisor Policy", "Read-only policy for the AI Supervisor.", "stdio"}
}
func (e *Endpoint) Endpoint() localservice.Endpoint {
	m := e.Metadata()
	return localservice.Endpoint{LocalID: m.LocalID, Name: m.Name, Description: m.Description, Transport: m.Transport}
}
func (e *Endpoint) SetEventSink(sink localservice.EventSink) {
	e.mu.Lock()
	e.eventSink = sink
	e.mu.Unlock()
}
func (e *Endpoint) Outputs() <-chan []byte  { return e.outputs }
func (e *Endpoint) Failures() <-chan string { return e.failures }
func (e *Endpoint) State() (EndpointState, string) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.state, e.failure
}
func (e *Endpoint) Start() error {
	e.mu.Lock()
	e.state = StateStarting
	e.mu.Unlock()
	if err := e.ensurePolicy(); err != nil {
		e.mu.Lock()
		e.state = StateFailed
		e.failure = err.Error()
		e.mu.Unlock()
		select {
		case e.failures <- e.failure:
		default:
		}
		return err
	}
	e.mu.Lock()
	e.state = StateReady
	e.failure = ""
	e.mu.Unlock()
	return nil
}
func (e *Endpoint) Stop() error { e.mu.Lock(); e.state = StateStopped; e.mu.Unlock(); return nil }
func (e *Endpoint) Submit(payload []byte) error {
	e.mu.RLock()
	ready := e.state == StateReady
	e.mu.RUnlock()
	if !ready {
		return errors.New("local supervisor endpoint is unavailable")
	}
	var req map[string]any
	if err := json.Unmarshal(payload, &req); err != nil {
		return err
	}
	response := e.handle(req)
	if response == nil {
		return nil
	}
	b, _ := json.Marshal(response)
	e.mu.RLock()
	sink := e.eventSink
	e.mu.RUnlock()
	if sink != nil {
		sink(localservice.Event{LocalID: PolicyLocalID, Payload: append([]byte(nil), b...)})
	}
	select {
	case e.outputs <- b:
		return nil
	default:
		return errors.New("supervisor endpoint output queue is full")
	}
}

func (e *Endpoint) handle(req map[string]any) map[string]any {
	if req == nil {
		return rpcError(nil, -32600, "Invalid Request")
	}
	id := req["id"]
	method, ok := req["method"].(string)
	if !ok || method == "" {
		return rpcError(id, -32600, "Invalid Request")
	}
	if method == "notifications/initialized" || id == nil {
		return nil
	}
	switch method {
	case "initialize":
		p := map[string]any{}
		if raw, present := req["params"]; present {
			x, valid := raw.(map[string]any)
			if !valid {
				return rpcError(id, -32602, "Invalid params")
			}
			p = x
		}
		version := "2025-11-25"
		if x, ok := p["protocolVersion"].(string); ok {
			version = x
		}
		return response(id, map[string]any{"protocolVersion": version, "capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]any{"name": "minsh-supervisor-policy", "version": versioninfo.Current()}, "instructions": initializeInstructions})
	case "ping":
		return response(id, map[string]any{})
	case "tools/list":
		return response(id, map[string]any{"tools": toolDescriptors()})
	case "tools/call":
		p, ok := req["params"].(map[string]any)
		if !ok {
			return rpcError(id, -32602, "Invalid params")
		}
		return response(id, e.callTool(p))
	default:
		return map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": -32601, "message": "Method not found"}}
	}
}
func rpcError(id any, code int, message string) map[string]any {
	return map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": message}}
}
func (e *Endpoint) callTool(p map[string]any) map[string]any {
	name, _ := p["name"].(string)
	args := map[string]any{}
	if x, ok := p["arguments"].(map[string]any); ok {
		args = x
	}
	switch name {
	case PolicyTool:
		if err := allowed(args, "policy_type"); err != nil {
			return toolError("SUPERVISOR_POLICY_INVALID", err.Error())
		}
		policyType := ""
		if raw, present := args["policy_type"]; present {
			var ok bool
			policyType, ok = raw.(string)
			if !ok || policyType == "" {
				return toolError("SUPERVISOR_POLICY_INVALID", "policy_type must be a configured profile name.")
			}
		}
		policyPath := e.policyFile
		if policyType != "" {
			if policyType != "default" {
				var ok bool
				policyPath, ok = e.profiles[policyType]
				if !ok || policyPath == "" {
					return toolError("SUPERVISOR_POLICY_INVALID", "The requested Supervisor Policy profile is unavailable.")
				}
			}
		}
		expectedType := policyType
		if policyType == "default" {
			expectedType = ""
		}
		v, err := e.readPolicy(policyPath, expectedType)
		if err != nil {
			return toolError("SUPERVISOR_POLICY_INVALID", "The local Supervisor Policy file is invalid.")
		}
		return toolResult(v)
	case PolicyListTool:
		if err := allowed(args); err != nil {
			return toolError("SUPERVISOR_POLICY_INVALID", err.Error())
		}
		profiles := []string{"default"}
		for name := range e.profiles {
			if name == "default" {
				continue
			}
			profiles = append(profiles, name)
		}
		sort.Strings(profiles[1:])
		return toolResult(map[string]any{"profiles": profiles, "defaultProfile": "default"})
	case StateTool:
		if err := allowed(args, "cwd", "view", "thread_ids", "limit", "cursor"); err != nil {
			return toolError("SUPERVISOR_STATE_INVALID", err.Error())
		}
		cwd, ok := args["cwd"].(string)
		if !ok || strings.TrimSpace(cwd) == "" {
			return toolError("SUPERVISOR_STATE_INVALID", "cwd must be a directory path.")
		}
		view := "summary"
		if raw, present := args["view"]; present {
			var valid bool
			view, valid = raw.(string)
			if !valid {
				return toolError("SUPERVISOR_STATE_INVALID", "view must be summary or detail.")
			}
		}
		limit := 50
		if raw, present := args["limit"]; present {
			n, valid := raw.(float64)
			if !valid || n < 1 || n > 100 || n != float64(int64(n)) {
				return toolError("SUPERVISOR_STATE_INVALID", "limit must be between 1 and 100.")
			}
			limit = int(n)
		}
		cursor := ""
		if raw, present := args["cursor"]; present && raw != nil {
			var valid bool
			cursor, valid = raw.(string)
			if !valid {
				return toolError("SUPERVISOR_STATE_INVALID", "cursor must be a string or null.")
			}
			if cursor == "" {
				return toolError("SUPERVISOR_STATE_INVALID_CURSOR", "cursor is invalid.")
			}
		}
		var ids []string
		if raw, present := args["thread_ids"]; present && raw != nil {
			x, valid := raw.([]any)
			if !valid {
				return toolError("SUPERVISOR_STATE_INVALID", "thread_ids must be a bounded list.")
			}
			for _, v := range x {
				s, valid := v.(string)
				if !valid {
					return toolError("SUPERVISOR_STATE_INVALID", "thread_ids must be a bounded list.")
				}
				ids = append(ids, s)
			}
		}
		v, err := e.stateStore.Projection(cwd, view, ids, limit, cursor)
		if err != nil {
			if se, ok := err.(*StateError); ok {
				return toolError(se.Code, se.Message)
			}
			return toolError("SUPERVISOR_STATE_INVALID", err.Error())
		}
		return toolResult(v)
	case StateUpdateTool:
		if err := allowed(args, "cwd", "expected_revision", "operation", "thread_id", "job_id", "metadata"); err != nil {
			return toolError("SUPERVISOR_STATE_INVALID", err.Error())
		}
		cwd, ok := args["cwd"].(string)
		if !ok || strings.TrimSpace(cwd) == "" {
			return toolError("SUPERVISOR_STATE_INVALID", "cwd must be a directory path.")
		}
		n, ok := args["expected_revision"].(float64)
		if !ok || n < 0 || n != float64(int64(n)) || n > float64(int(^uint(0)>>1)) {
			return toolError("SUPERVISOR_STATE_INVALID", "expected_revision must be a non-negative integer.")
		}
		expected := int(n)
		op, ok := args["operation"].(string)
		if !ok {
			return toolError("SUPERVISOR_STATE_INVALID", "Unsupported Supervisor State operation.")
		}
		if _, ok := map[string]bool{"upsert_thread": true, "upsert_job": true, "remove_job": true}[op]; !ok {
			return toolError("SUPERVISOR_STATE_INVALID", "Unsupported Supervisor State operation.")
		}
		tid, _ := args["thread_id"].(string)
		jid, _ := args["job_id"].(string)
		meta, metaOK := args["metadata"].(map[string]any)
		if _, present := args["metadata"]; present && !metaOK {
			return toolError("SUPERVISOR_STATE_INVALID", "metadata must be an object.")
		}
		v, err := e.stateStore.Update(cwd, expected, op, tid, jid, meta)
		if err != nil {
			if se, ok := err.(*StateError); ok {
				return toolError(se.Code, se.Message)
			}
			return toolError("SUPERVISOR_STATE_INVALID", err.Error())
		}
		out := map[string]any{"ok": true, "revision": v["revision"], "updatedAt": v["updatedAt"], "operation": op}
		if tid != "" {
			out["threadId"] = tid
		}
		if jid != "" {
			out["jobId"] = jid
		}
		return toolResult(out)
	default:
		return toolError("UNKNOWN_TOOL", "Unknown Supervisor Policy tool.")
	}
}

func (e *Endpoint) ensurePolicy() error {
	if e.policyFile == "" {
		return errors.New("policy file is empty")
	}
	if err := os.MkdirAll(filepath.Dir(e.policyFile), 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(e.policyFile, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.WriteString(defaultPolicyFile())
	return err
}
func (e *Endpoint) readPolicy(path, expectedType string) (map[string]any, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var p struct {
		Version string `toml:"version"`
		Type    string `toml:"policy_type"`
		Policy  string `toml:"policy"`
	}
	if _, err = toml.Decode(string(raw), &p); err != nil || !supportedVersion(p.Version) || strings.TrimSpace(p.Type) == "" || strings.TrimSpace(p.Policy) == "" || (expectedType != "" && p.Type != expectedType) {
		return nil, errors.New("invalid policy")
	}
	sum := sha256.Sum256(raw)
	return map[string]any{"version": p.Version, "policy_type": p.Type, "policy_hash": "sha256:" + hex.EncodeToString(sum[:]), "policy": p.Policy}, nil
}
func supportedVersion(v string) bool {
	p := strings.Split(v, ".")
	if len(p) != 2 {
		return false
	}
	a, e := strconv.Atoi(p[0])
	if e != nil {
		return false
	}
	b, e := strconv.Atoi(p[1])
	return e == nil && (a > 1 || (a == 1 && b >= 2))
}
func defaultPolicyFile() string {
	return `version = "1.3"
policy_type = "coding"

policy = """
# Coding Supervisor Policy

Keep implementation changes focused on the requested coding task and existing project architecture.
Preserve compatibility with existing public interfaces and behavior unless the task requires a change.
Keep tests deterministic and update focused coverage for changed coding behavior.
Run gofmt and the relevant focused Go tests before reporting implementation work.
"""
`
}
func response(id any, result map[string]any) map[string]any {
	return map[string]any{"jsonrpc": "2.0", "id": id, "result": result}
}
func toolResult(v map[string]any) map[string]any {
	b, _ := json.Marshal(v)
	return map[string]any{"content": []any{map[string]any{"type": "text", "text": string(b)}}, "structuredContent": v, "isError": false}
}
func toolError(c, m string) map[string]any {
	v := map[string]any{"error": c}
	b, _ := json.Marshal(v)
	return map[string]any{"content": []any{map[string]any{"type": "text", "text": string(b)}}, "structuredContent": v, "isError": true}
}
func allowed(args map[string]any, keys ...string) error {
	ok := map[string]bool{}
	for _, k := range keys {
		ok[k] = true
	}
	for k := range args {
		if !ok[k] {
			return fmt.Errorf("Unsupported Supervisor State argument.")
		}
	}
	return nil
}
func toolDescriptors() []any {
	return []any{
		map[string]any{"name": PolicyTool, "description": "Retrieve the current Supervisor Policy.", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{"policy_type": map[string]any{"type": "string"}}, "additionalProperties": false}, "annotations": map[string]any{"readOnlyHint": true, "destructiveHint": false, "idempotentHint": true, "openWorldHint": false}},
		map[string]any{"name": PolicyListTool, "description": "List available Supervisor Policy profiles.", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false}, "annotations": map[string]any{"readOnlyHint": true, "destructiveHint": false, "idempotentHint": true, "openWorldHint": false}},
		map[string]any{"name": StateTool, "description": "Read bounded persistent Supervisor State for a repository.", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{"cwd": map[string]any{"type": "string", "description": "Repository working directory."}, "view": map[string]any{"type": "string", "enum": []string{"summary", "detail"}}, "thread_ids": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "maxItems": 100}, "limit": map[string]any{"type": "integer", "minimum": 1, "maximum": 100}, "cursor": map[string]any{"type": "string", "maxLength": 128}}, "required": []string{"cwd"}, "additionalProperties": false}, "annotations": map[string]any{"readOnlyHint": true, "destructiveHint": false, "idempotentHint": true, "openWorldHint": false}},
		map[string]any{"name": StateUpdateTool, "description": "Update only the fixed .supervisor/state.json metadata file for the Git repository resolved from cwd. This is not a general filesystem tool.", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{"cwd": map[string]any{"type": "string", "description": "Repository working directory."}, "expected_revision": map[string]any{"type": "integer", "minimum": 0}, "operation": map[string]any{"type": "string", "enum": []string{"upsert_thread", "upsert_job", "remove_job"}}, "thread_id": map[string]any{"type": "string", "maxLength": 256}, "job_id": map[string]any{"type": "string", "maxLength": 256}, "metadata": map[string]any{"type": "object"}}, "required": []string{"cwd", "expected_revision", "operation"}, "additionalProperties": false}, "annotations": map[string]any{"readOnlyHint": false, "destructiveHint": false, "idempotentHint": false, "openWorldHint": false}},
	}
}

// PolicyCatalog exposes only the policy reader and its profiles. State tools
// require independent workspace permissions and are not part of this mount.
func PolicyCatalog() ([]any, string) {
	var visible []any
	for _, descriptor := range toolDescriptors() {
		tool := descriptor.(map[string]any)
		if tool["name"] == PolicyTool || tool["name"] == PolicyListTool {
			visible = append(visible, descriptor)
		}
	}
	return visible, initializeInstructions
}

func (e *Endpoint) CallPolicy(name string, args map[string]any) map[string]any {
	if name != PolicyTool && name != PolicyListTool {
		return toolError("UNAVAILABLE", "")
	}
	return e.callTool(map[string]any{"name": name, "arguments": args})
}
