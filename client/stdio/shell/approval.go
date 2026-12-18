package shell

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strconv"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const approvalTTL = 60 * time.Second

// Approval describes the validated operation, never its raw arguments.
type Approval struct {
	Target     string
	Background bool
	revision   [32]byte
	generation uint64
}

type confirmationKey struct{}
type confirmation func(context.Context, Approval) bool

// WithConfirmation attaches a trusted transport to one call. It cannot grant
// a missing permission or turn a Deny into an Ask.
func WithConfirmation(ctx context.Context, ask func(context.Context, Approval) bool) context.Context {
	return context.WithValue(ctx, confirmationKey{}, confirmation(ask))
}

var refused = errors.New("user confirmation required but not granted. Tool was not run")

func confirm(ctx context.Context, a Approval) error {
	ask, _ := ctx.Value(confirmationKey{}).(confirmation)
	if ask == nil || ctx.Err() != nil {
		return refused
	}
	wait, cancel := context.WithTimeout(ctx, approvalTTL)
	defer cancel()
	if !ask(wait, a) || wait.Err() != nil {
		return refused
	}
	return nil
}

func form(a Approval) *mcp.ElicitParams {
	action := "Run "
	if a.Background {
		action = "Start a background job for "
	}
	return &mcp.ElicitParams{Mode: "form", Message: action + strconv.QuoteToASCII(a.Target) + " once? Review the original request. Arguments are hidden.",
		RequestedSchema: object{"type": "object", "properties": object{"confirmed": object{"type": "boolean", "title": "Allow this call once"}}, "required": []string{"confirmed"}}}
}

func accepted(r *mcp.ElicitResult) bool {
	return r != nil && r.Action == "accept" && len(r.Content) == 1 && r.Content["confirmed"] == true
}

// Only the modern stateless protocol has a gap between the two requests.
// Keep the original operation's identity local, bounded and single-use.
type localApproval struct {
	prompt  Approval
	command [32]byte
	expires time.Time
}
type localApprovals struct {
	mu    sync.Mutex
	items map[string]localApproval
}

func (p *localApprovals) take(token string) (localApproval, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	a, ok := p.items[token]
	delete(p.items, token)
	return a, ok && time.Now().Before(a.expires)
}

func (p *localApprovals) issue(a localApproval) *result {
	p.mu.Lock()
	defer p.mu.Unlock()
	for k, v := range p.items {
		if !time.Now().Before(v.expires) {
			delete(p.items, k)
		}
	}
	if len(p.items) >= 16 {
		return failure(limit)
	}
	var nonce [32]byte
	rand.Read(nonce[:])
	token := hex.EncodeToString(nonce[:])
	p.items[token] = a
	return &result{InputRequests: mcp.InputRequestMap{"approval": form(a.prompt)}, RequestState: token}
}

// A local stdio retry runs validation again. The command digest binds the
// arguments, while the prompt binds the tool and catalog generation. Neither
// check alone can establish that this is the operation the user reviewed.
func (p *localApprovals) call(ctx context.Context, e *Engine, req *mcp.CallToolRequest, command string) *result {
	line, asJSON := outputMode(command)
	caps := req.ClientCapabilities()
	supports := caps != nil && caps.Elicitation != nil && (caps.Elicitation.Form != nil || caps.Elicitation.URL == nil)
	modern := req.ProtocolVersion() == "2026-07-28"
	var pending *localApproval
	if req.Params.RequestState != "" || req.Params.InputResponses != nil {
		a, ok := p.take(req.Params.RequestState)
		response, _ := req.Params.InputResponses["approval"].(*mcp.ElicitResult)
		if !modern || !supports || !ok || a.command != sha256.Sum256([]byte(command)) || len(req.Params.InputResponses) != 1 || !accepted(response) {
			return failure(refused)
		}
		ctx = WithConfirmation(ctx, func(_ context.Context, b Approval) bool { return time.Now().Before(a.expires) && b == a.prompt })
	} else if supports {
		ctx = WithConfirmation(ctx, func(wait context.Context, a Approval) bool {
			if modern {
				pending = &localApproval{a, sha256.Sum256([]byte(command)), time.Now().Add(approvalTTL)}
				return false
			}
			response, err := req.Session.Elicit(wait, form(a))
			return err == nil && accepted(response)
		})
	}
	r := e.Execute(ctx, "local", line)
	if pending != nil && ctx.Err() == nil {
		return p.issue(*pending)
	}
	return publicResult(r, asJSON)
}
