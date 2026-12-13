package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"minsh/client/stdio/internal/config"
	minsherrors "minsh/client/stdio/internal/errors"
)

type approvalKey struct{}

type pendingApproval struct {
	session *mcp.ServerSession
	digest  [32]byte
	expires time.Time
}

// authorize binds approval to one exact operation, session, and short-lived
// server-issued challenge. The SDK adapts input requests to legacy elicitation
// for older clients; newer clients use the multi round-trip protocol.
func (s *Server) authorize(ctx context.Context, req *mcp.CallToolRequest, name string, args map[string]any) (context.Context, *mcp.CallToolResult, error) {
	switch s.cfg.Policy.DecisionFor(name) {
	case config.Allow:
		return ctx, nil, nil
	case config.Deny:
		return ctx, nil, minsherrors.InvalidInputf("operation %s is denied by server policy", name)
	}
	capabilities := req.ClientCapabilities()
	if capabilities == nil || capabilities.Elicitation == nil ||
		(capabilities.Elicitation.Form == nil && capabilities.Elicitation.URL != nil) {
		return ctx, nil, minsherrors.InvalidInputf("operation %s requires a client with form elicitation support", name)
	}
	arguments, err := json.MarshalIndent(args, "", "  ")
	if err != nil || len(arguments) > 8192 {
		return ctx, nil, minsherrors.InvalidInputf("operation %s arguments exceed the approval preview limit", name)
	}
	digest := sha256.Sum256(append([]byte(name+"\x00"), arguments...))
	now := time.Now()
	s.approvalMu.Lock()
	defer s.approvalMu.Unlock()
	if state := req.Params.RequestState; state != "" {
		pending, ok := s.approvals[state]
		delete(s.approvals, state)
		result, typed := req.Params.InputResponses["approval"].(*mcp.ElicitResult)
		if !ok || pending.session != req.Session || pending.digest != digest || !now.Before(pending.expires) ||
			!typed || result == nil || result.Action != "accept" || result.Content["approved"] != true {
			return ctx, nil, minsherrors.InvalidInputf("operation %s was not approved", name)
		}
		if err := ctx.Err(); err != nil {
			return ctx, nil, err
		}
		return context.WithValue(ctx, approvalKey{}, name), nil, nil
	}
	if len(req.Params.InputResponses) != 0 {
		return ctx, nil, minsherrors.InvalidInputf("operation %s has no matching approval request", name)
	}
	for state, pending := range s.approvals {
		if !now.Before(pending.expires) {
			delete(s.approvals, state)
		}
	}
	if len(s.approvals) >= 128 {
		return ctx, nil, minsherrors.InvalidInputf("too many pending approval requests")
	}
	if s.approvals == nil {
		s.approvals = make(map[string]pendingApproval)
	}
	state := rand.Text()
	s.approvals[state] = pendingApproval{session: req.Session, digest: digest, expires: now.Add(2 * time.Minute)}
	return ctx, &mcp.CallToolResult{
		RequestState: state,
		InputRequests: mcp.InputRequestMap{"approval": &mcp.ElicitParams{
			Mode:    "form",
			Message: "Approve this single " + name + " operation?\nArguments:\n" + string(arguments),
			RequestedSchema: map[string]any{
				"type": "object", "required": []string{"approved"},
				"properties": map[string]any{"approved": map[string]any{
					"type": "boolean", "title": "Approve this operation", "default": false,
				}},
			},
		}},
	}, nil
}
