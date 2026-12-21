package shell

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"maps"
	"net/url"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"minsh/client/internal/config"
	"minsh/client/internal/supervisor"
)

// WatchCatalogs runs only on an authenticated remote connection. List changes
// invalidate the snapshot immediately. Poll quieter providers and retry failures
// once a minute, independently of requests and the connection heartbeat.
func (e *Engine) WatchCatalogs(ctx context.Context) {
	if len(e.automatic) == 0 {
		return
	}
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	var next time.Time
	for ctx.Err() == nil {
		refresh := time.Now().After(next)
		if refresh {
			next = time.Now().Add(time.Minute)
		}
		e.discover(ctx, refresh)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (e *Engine) discover(ctx context.Context, refresh bool) {
	var wg sync.WaitGroup
	slots := make(chan struct{}, 4)
	for _, v := range e.automatic {
		if !refresh && v.svc.observed.Load() != nil {
			continue
		}
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			if ctx.Err() != nil || !e.current() {
				return
			}
			_, _ = v.svc.snapshot(ctx)
		})
	}
	wg.Wait()
}

// Inventory reads immutable snapshots. Do not send command lines, input
// schemas, provider instructions or filesystem contents to the console.
func (e *Engine) Inventory() object {
	return e.inventory("", nil)
}

func (e *Engine) inventory(target string, preview *observedCatalog) object {
	rows := []object{}
	data := object{"os": runtime.GOOS, "arch": runtime.GOARCH}
	for _, name := range slices.Sorted(maps.Keys(e.volumes)) {
		v := e.volumes[name]
		label := []rune(v.Description)
		row := object{"path": name, "kind": v.Type, "description": string(label[:min(160, len(label))])}
		rows = append(rows, row)
		if v.fs != nil {
			row["mode"] = config.Mode(v.Permissions)
			for _, rel := range slices.Sorted(maps.Keys(v.Rules)) {
				rows = append(rows, object{"path": name + "/" + rel, "kind": "rule", "mode": v.Rules[rel]})
			}
		} else {
			seen := v.svc.observed.Load()
			if name == target {
				seen = preview
			}
			if v.svc.policy == nil {
				row["rediscover"] = true
				row["staged"] = true
				if seen != nil && !seen.failed {
					row["revision"] = hex.EncodeToString(seen.revision[:])
				}
			}
			var ids []string
			if v.Discovery == "auto" {
				row["discovery"] = "auto"
				switch {
				case seen == nil:
					row["catalog"] = "pending"
				case seen.failed:
					row["catalog"] = "failed"
				default:
					row["catalog"] = "ready"
					if seen.provider != "" {
						row["provider_id"] = seen.provider
					}
					ids = slices.Sorted(maps.Keys(seen.tools))
				}
			} else {
				names := slices.Clone(v.AllowTools)
				if v.svc.policy != nil {
					names = []string{supervisor.PolicyListTool, supervisor.PolicyTool}
				}
				slices.Sort(names)
				for _, tool := range slices.Compact(names) {
					id := url.PathEscape(tool)
					if id == "." || id == ".." {
						id = strings.ReplaceAll(id, ".", "%2E")
					}
					ids = append(ids, id)
				}
			}
			for _, id := range ids {
				item := object{"path": name + "/bin/" + id, "kind": "tool", "mode": "x", "local_mode": v.localToolMode(id)}
				if item["local_mode"] == "deny" {
					item["host_restriction"] = "tool_modes"
				}
				if v.svc.policy != nil {
					item["available"] = true
				} else if seen != nil {
					desc, ok := seen.tools[id]
					item["available"] = ok
					if v.Discovery == "auto" {
						item["description"] = desc
						if risk := seen.risks[id]; risk != "" {
							item["risk"] = risk
						}
					}
				}
				rows = append(rows, item)
			}
			if seen != nil {
				for _, id := range seen.unlisted {
					rows = append(rows, object{
						"path": name + "/bin/" + id, "kind": "tool", "mode": "x",
						"available": true, "local_mode": "deny", "host_restriction": "allow_tools",
					})
					if len(rows) > 512 {
						break
					}
				}
			}
		}
		if len(rows) > 512 {
			break
		}
	}
	data["resources"] = rows
	raw, err := json.Marshal(data)
	// Tool descriptions are optional. Keep the permissions editor usable
	// when the names and limits alone fit the existing inventory budget.
	if len(rows) <= 512 && len(raw) > 128<<10 {
		for _, row := range rows {
			if row["kind"] == "tool" {
				delete(row, "description")
			}
		}
		raw, err = json.Marshal(data)
	}
	if err != nil || len(raw) > 128<<10 || len(rows) > 512 {
		delete(data, "resources")
		data["truncated"] = true
	}
	return data
}

// Service counters track tool requests, including accepted background work.
// Never include tool arguments or a host file path in a counter.
func (e *Engine) ServiceName(line string) string {
	c, err := parse(line)
	if err != nil || c.op != "tool" || len(c.parts) != 4 || c.parts[2] != "bin" || len(c.args) == 1 && c.args[0] == "--help" {
		return ""
	}
	if v := e.volumes[c.parts[1]]; v != nil && v.svc != nil {
		return c.parts[1]
	}
	return ""
}
