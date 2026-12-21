package shell

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/url"
	"path"
	"runtime"
	"slices"
	"strings"

	"minsh/client/internal/config"
)

// Capture admission in tunnel order, before scheduling the worker. Requests
// spanning a reset must never invoke tools using their previous grant.
func (e *Engine) ForRequest(held []string) *Engine {
	view := *e
	view.volumes = make(map[string]*volume, len(e.volumes))
	view.automatic = nil
	for name, v := range e.volumes {
		if v.svc != nil {
			if slices.Contains(held, name) {
				continue
			}
			scoped := *v
			epoch := v.svc.epoch.Load()
			scoped.admission = &epoch
			v = &scoped
			if v.Discovery == "auto" {
				view.automatic = append(view.automatic, v)
			}
		}
		view.volumes[name] = v
	}
	return &view
}

// A restricted request gets a private view. Services, worker limits and job
// storage remain shared; the grant cannot change their local ceilings.
func (e *Engine) ExecuteScoped(ctx context.Context, who, line string, rules map[string]string) *result {
	if rules == nil {
		return failure(unavailable)
	}
	return e.ExecuteGrant(ctx, who, line, rules, nil)
}

// Only the authenticated tunnel supplies provider trust. Missing rules mean
// Full access, whereas an empty Custom rule set grants nothing.
func (e *Engine) ExecuteGrant(ctx context.Context, who, line string, rules, trusted map[string]string) *result {
	if len(rules) > 256 || len(trusted) > 512 || who == "" {
		return failure(unavailable)
	}
	if rules == nil && len(trusted) == 0 {
		return e.Execute(ctx, who, line)
	}
	view := *e
	view.volumes = make(map[string]*volume)
	if rules == nil {
		for name, v := range e.volumes {
			if v.Discovery != "auto" {
				view.volumes[name] = v
			}
		}
	}
	for _, v := range e.automatic {
		name := v.Node()
		pin := trusted[name]
		if pin == "" {
			continue
		}
		seen := v.svc.observed.Load()
		if seen == nil || seen.failed || seen.provider != pin {
			continue
		}
		copy := *v
		copy.grant = make(map[string]string)
		for id, risk := range seen.risks {
			if risk != "safe" && risk != "unsafe" || v.localToolMode(id) == "deny" {
				continue
			}
			rel := "bin/" + id
			if rules != nil && rules[name+"/"+rel] != "auto-"+risk {
				continue
			}
			if risk == "safe" {
				copy.grant[rel] = "x"
			} else {
				copy.grant[rel] = "ask"
			}
		}
		if len(copy.grant) > 0 {
			copy.inherited = seen
			view.volumes[name] = &copy
		}
	}
	for target, mode := range rules {
		if !config.ValidRule(target, "") {
			return failure(unavailable)
		}
		if mode == "auto-safe" || mode == "auto-unsafe" {
			continue
		}
		// Keep manual grants distinct across changes of discovery policy.
		auto := mode == "auto-x" || mode == "auto-ask"
		toolRule := auto || mode == "x" || mode == "ask"
		if !toolRule && !config.ValidRule(target, mode) {
			return failure(unavailable)
		}
		name, rel, _ := strings.Cut(target, "/")
		original := e.volumes[name]
		if original == nil {
			continue
		}
		if original.svc != nil {
			tool, ok := strings.CutPrefix(rel, "bin/")
			if !ok || !component(tool) || !toolRule || auto != (original.Discovery == "auto") || original.localToolMode(tool) == "deny" {
				continue
			}
			if auto {
				mode = strings.TrimPrefix(mode, "auto-")
			}
		} else if toolRule {
			continue
		}
		v := view.volumes[name]
		if v == nil {
			copy := *original
			copy.grant = map[string]string{}
			v = &copy
			view.volumes[name] = v
		}
		if rel == "" {
			rel = "."
		}
		v.grant[rel] = mode
	}
	// Scope jobs and cursors to both the grant generation and its exact rules.
	scope := []any{who, rules}
	if len(trusted) > 0 {
		scope = append(scope, trusted)
	}
	raw, _ := json.Marshal(scope)
	return view.runCommands(ctx, fmt.Sprintf("%x", sha256.Sum256(raw)), line)
}

func (v *volume) tool(name string) bool {
	return v.toolMode(name) != "deny"
}

func (v *volume) localToolMode(name string) string {
	raw, err := url.PathUnescape(name)
	if err != nil || v.svc == nil || v.Discovery != "auto" && v.svc.policy == nil && !slices.Contains(v.AllowTools, raw) {
		return "deny"
	}
	mode, set := v.ToolModes[raw]
	if !set {
		mode = "allow"
	}
	if mode != "allow" && mode != "ask" {
		return "deny"
	}
	return mode
}

// Only ExecuteGrant can apply trusted defaults or explicit per-key grants.
// Local stdio has neither and cannot call auto-discovered tools.
func (v *volume) toolMode(name string) string {
	mode := v.localToolMode(name)
	if mode == "deny" || v.Discovery == "auto" && v.grant == nil {
		return "deny"
	}
	if v.grant == nil {
		return mode
	}
	switch v.grant["bin/"+name] {
	case "x":
		return mode
	case "ask":
		return "ask"
	default:
		return "deny"
	}
}

func permits(rules map[string]string, rel string, bit rune, defaultAllow bool) bool {
	for {
		if mode, ok := rules[rel]; ok {
			return strings.ContainsRune(mode, bit)
		}
		if rel == "." || rel == "/" {
			return defaultAllow
		}
		rel = path.Dir(rel)
	}
}

func (v *volume) can(action, rel string) bool {
	if !v.allowed(action) {
		return false
	}
	if v.grant == nil && len(v.Rules) == 0 {
		return true
	}
	bit := map[string]rune{"list": 'l', "read": 'r', "search": 's', "image": 'i', "pdf": 'p'}[action]
	if bit == 0 || !permits(v.Rules, rel, bit, true) {
		return false
	}
	if v.grant == nil || permits(v.grant, rel, bit, false) {
		return true
	}
	// Navigation through ancestors exposes only branches with listed descendants.
	if action == "list" {
		for sub, mode := range v.grant {
			if strings.ContainsRune(mode, 'l') && (rel == "." || strings.HasPrefix(sub, rel+"/")) {
				return true
			}
		}
	}
	return false
}

// Do not accept case, normalization or short-name aliases for direct lookups
// on platforms whose filesystems can resolve them to a restricted subtree.
func (v *volume) exact(ctx context.Context, rel string) bool {
	if runtime.GOOS == "linux" || rel == "." || len(v.Rules) == 0 && v.grant == nil {
		return true
	}
	dir := "."
	for _, part := range strings.Split(rel, "/") {
		entries, err := v.fs.Entries(ctx, dir)
		if err != nil {
			return false
		}
		found := false
		for _, item := range entries {
			if item.Name() == part {
				found = true
				break
			}
		}
		if !found {
			return false
		}
		dir = path.Join(dir, part)
	}
	return true
}
