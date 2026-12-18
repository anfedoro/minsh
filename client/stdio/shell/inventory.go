package shell

import (
	"encoding/json"
	"maps"
	"net/url"
	"runtime"
	"slices"
	"strings"

	"minsh/client/internal/config"
	"minsh/client/internal/supervisor"
)

// Inventory never opens a provider or enumerates the host filesystem. Only
// operator-selected virtual names and the last observed tool list are shared.
func (e *Engine) Inventory() object {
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
			names := slices.Clone(v.AllowTools)
			if v.svc.policy != nil {
				names = []string{supervisor.PolicyListTool, supervisor.PolicyTool}
			}
			slices.Sort(names)
			seen := v.svc.observed.Load()
			for _, tool := range slices.Compact(names) {
				id := url.PathEscape(tool)
				if id == "." || id == ".." {
					id = strings.ReplaceAll(id, ".", "%2E")
				}
				item := object{"path": name + "/bin/" + id, "kind": "tool", "mode": "x", "local_mode": v.toolMode(id)}
				if v.svc.policy != nil {
					item["available"] = true
				} else if seen != nil {
					item["available"] = (*seen)[id]
				}
				rows = append(rows, item)
			}
		}
		if len(rows) > 512 {
			break
		}
	}
	data["resources"] = rows
	if raw, err := json.Marshal(data); err != nil || len(raw) > 128<<10 || len(rows) > 512 {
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
