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

// A restricted request gets a private view. Services, worker limits and job
// storage remain shared; the grant cannot change their local ceilings.
func (e *Engine) ExecuteScoped(ctx context.Context, who, line string, rules map[string]string) *result {
	if rules == nil || len(rules) > 256 || who == "" {
		return failure(unavailable)
	}
	view := *e
	view.volumes = make(map[string]*volume)
	for target, mode := range rules {
		// Keep manual grants distinct across changes of discovery policy.
		auto := mode == "auto-x" || mode == "auto-ask"
		toolRule := auto || mode == "x" || mode == "ask"
		if !config.ValidRule(target, "") || !toolRule && !config.ValidRule(target, mode) {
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
	raw, _ := json.Marshal([]any{who, rules})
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

// Automatic discovery delegates selection to explicit per-key grants only.
// Neither local stdio nor a Full access key carries such a grant.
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
