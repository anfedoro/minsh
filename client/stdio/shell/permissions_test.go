package shell

import (
	"context"
	"fmt"
	"minsh/client/internal/config"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func setToolModes(t *testing.T, path, modes string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(data, "tool_modes = "+modes+"\n"...), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestToolPermissionMatrix(t *testing.T) {
	const target = "sample.mcp/bin/search"
	const tool = "/demo.host/" + target
	const call = tool + " --query test"
	for _, row := range []struct {
		local, allow, ask, deny string
	}{
		{"allow", "allow", "ask", "deny"},
		{"ask", "ask", "ask", "deny"},
		{"deny", "deny", "deny", "deny"},
	} {
		t.Run(row.local, func(t *testing.T) {
			p, _, counter := fixture(t)
			setToolModes(t, p.ConfigPath, `{search = "`+row.local+`"}`)
			e, err := Open(p, "policy")
			if err != nil {
				t.Fatal(err)
			}
			defer e.Close()
			found := false
			for _, item := range e.Inventory()["resources"].([]object) {
				if item["path"] == target && item["local_mode"] == row.local {
					found = true
				}
			}
			if !found {
				t.Fatal("missing local mode")
			}
			wantCalls := 0
			for _, key := range []struct {
				id    string
				rules map[string]string
				want  string
			}{
				{"allow", map[string]string{target: "x"}, row.allow},
				{"ask", map[string]string{target: "ask"}, row.ask},
				{"deny", map[string]string{}, row.deny},
				{"invalid", map[string]string{target: "maybe"}, "deny"},
				{"full", nil, row.local},
			} {
				run := func(line string) *result {
					if key.rules == nil {
						return e.Execute(t.Context(), key.id, line)
					}
					return e.ExecuteScoped(t.Context(), key.id, line, key.rules)
				}
				if r := run(tool + " --help"); r.IsError != (key.want == "deny") {
					t.Fatal(key.id, show(r))
				}
				if r := run("tree /demo.host"); strings.Contains(show(r), target) != (key.want != "deny") {
					t.Fatal(key.id, show(r))
				}
				lines := []string{call}
				if key.want != "allow" {
					lines = append(lines, "echo first; "+call+"; echo last", "nohup "+call, `echo '{"query":"test"}' | `+tool+` | jq '.results'`)
				} else {
					wantCalls++
				}
				for _, line := range lines {
					r := run(line)
					if r.IsError != (key.want != "allow") || strings.Contains(show(r), "confirmation required") != (key.want == "ask") {
						t.Fatal(key.id, line, show(r))
					}
				}
				got, err := os.ReadFile(counter)
				if err != nil && !os.IsNotExist(err) || strings.Count(string(got), "\n") != wantCalls {
					t.Fatal(key.id, "unexpected tool calls", string(got), err)
				}
			}
		})
	}
}

func TestAskRechecksBeforeBackgroundLaunch(t *testing.T) {
	for _, change := range []string{"policy", "catalog", "canceled"} {
		t.Run(change, func(t *testing.T) {
			p, _, counter := fixture(t)
			setToolModes(t, p.ConfigPath, `{search="ask"}`)
			e, err := Open(p, "scope")
			if err != nil {
				t.Fatal(err)
			}
			defer e.Close()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			count := 0
			ctx = WithConfirmation(ctx, func(_ context.Context, a Approval) bool {
				count++
				if !a.Background {
					t.Fatal("not a background prompt")
				}
				switch change {
				case "policy":
					err = os.WriteFile(p.ConfigPath, nil, 0600)
				case "catalog":
					err = os.WriteFile(counter+".updated", nil, 0600)
				case "canceled":
					cancel()
				}
				if err != nil {
					t.Fatal(err)
				}
				return true
			})
			r := e.ExecuteScoped(ctx, "one", "nohup /demo.host/sample.mcp/bin/search --query test", map[string]string{"sample.mcp/bin/search": "ask"})
			if count != 1 || !r.IsError || r.StructuredContent != nil {
				t.Fatal(count, show(r))
			}
			if _, err := os.Stat(counter); !os.IsNotExist(err) {
				t.Fatal("unexpected invocation")
			}
		})
	}
}

func TestLocalApprovalBoundToCommand(t *testing.T) {
	p, _, counter := fixture(t)
	setToolModes(t, p.ConfigPath, `{search="ask"}`)
	e, err := Open(p, "scope")
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	pending := &localApprovals{items: make(map[string]localApproval)}
	const line = "/demo.host/sample.mcp/bin/search --query private"
	request := func(token, command string) *result {
		params := &mcp.CallToolParamsRaw{Meta: mcp.Meta{
			mcp.MetaKeyProtocolVersion:    "2026-07-28",
			mcp.MetaKeyClientCapabilities: object{"elicitation": object{"form": object{}}},
		}}
		if token != "" {
			params.RequestState = token
			params.InputResponses = mcp.InputResponseMap{"approval": &mcp.ElicitResult{Action: "accept", Content: object{"confirmed": true}}}
		}
		return pending.call(t.Context(), e, &mcp.CallToolRequest{Params: params}, command)
	}
	for _, scenario := range []string{"expired", "different", "accepted"} {
		prompt := request("", line)
		token := prompt.RequestState
		if token == "" || len(prompt.InputRequests) != 1 || strings.Contains(show(prompt), "private") {
			t.Fatal("missing or unsafe prompt")
		}
		command := line
		switch scenario {
		case "expired":
			a := pending.items[token]
			a.expires = time.Now().Add(-time.Second)
			pending.items[token] = a
		case "different":
			command += "2"
		}
		if r := request(token, command); r.IsError != (scenario != "accepted") {
			t.Fatal(scenario, show(r))
		}
		if !request(token, line).IsError {
			t.Fatal("replayed approval")
		}
	}
	data, err := os.ReadFile(counter)
	if err != nil || strings.Count(string(data), "\n") != 1 {
		t.Fatal(err, string(data))
	}
}

func TestToolModeConfig(t *testing.T) {
	for _, modes := range []string{`{search="auto"}`, `{search=""}`, `{forbidden="allow"}`} {
		p, _, _ := fixture(t)
		setToolModes(t, p.ConfigPath, modes)
		if _, err := config.Load(p.ConfigPath); err == nil {
			t.Fatal("accepted", modes)
		}
	}
	p, _, _ := fixture(t)
	setToolModes(t, p.ConfigPath, `{search="ask"}`)
	for _, delta := range []string{"+x", "-x"} {
		if err := config.Chmod(p.ConfigPath, p.StateDir, delta, "sample.mcp/bin/search"); err != nil {
			t.Fatal(err)
		}
		cfg, err := config.Load(p.ConfigPath)
		if err != nil {
			t.Fatal(err)
		}
		if (cfg.Mounts[1].ToolModes["search"] == "ask") != (delta == "+x") {
			t.Fatal("wrong override after", delta)
		}
	}
}

func TestScopedResources(t *testing.T) {
	p, root, counter := fixture(t)
	for _, file := range []string{"work/a", "work/b", "work/c", "work/hidden/a", "outside/secret"} {
		name := filepath.Join(root, file)
		if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte("match "+file), 0600); err != nil {
			t.Fatal(err)
		}
	}
	e, err := Open(p, "scope")
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	rules := map[string]string{"docs/work": "lrs", "docs/work/b": "l", "docs/work/hidden": "", "sample.mcp/bin/forbidden": "x"}
	run := func(line string) *result { return e.ExecuteScoped(t.Context(), "user", line, rules) }
	for _, line := range []string{"tree /demo.host", "find /demo.host/docs", "grep /demo.host/docs/work match", "grep /demo.host match"} {
		r := run(line)
		if r.IsError || strings.Contains(show(r), "secret") || strings.Contains(show(r), "outside") || strings.Contains(show(r), "hidden") || strings.Contains(show(r), "match work/b") || strings.Contains(show(r), "/bin/search") {
			t.Fatal(line, show(r))
		}
	}
	if r := show(run("grep /demo.host/docs/work match")); !strings.Contains(r, "match work/c") || !strings.Contains(r, "match work/a") {
		t.Fatal(r)
	}
	for _, line := range []string{"ls /demo.host/sample.mcp/bin", "cat /demo.host/docs/work/b", "head /demo.host/docs/work/b", "cat /demo.host/docs/outside/secret", "diff /demo.host/docs/work/a /demo.host/docs/work/b", "nohup grep /demo.host/docs/work/b match", "ls /demo.host/docs/work/hidden", "cat /demo.host/sample.mcp/bin/search", "/demo.host/sample.mcp/bin/search --help", "/demo.host/sample.mcp/bin/search --query test", "/demo.host/sample.mcp/bin/forbidden", "chmod +x sample.mcp/bin/search"} {
		if !run(line).IsError {
			t.Fatal("unexpected access", line)
		}
	}
	if _, err := os.Stat(counter); !os.IsNotExist(err) {
		t.Fatal("unexpected invocation")
	}
	if run("cat /demo.host/docs/work/a").IsError {
		t.Fatal("allowed file unavailable")
	}
	job := run("nohup cat /demo.host/docs/work/a")
	if job.IsError {
		t.Fatal(show(job))
	}
	status := "cat " + job.StructuredContent.(object)["path"].(string) + "/status"
	if run(status).IsError {
		t.Fatal("own job inaccessible")
	}
	rules["sample.mcp/bin/search"] = "x"
	if !run(status).IsError || run("/demo.host/sample.mcp/bin/search --help").IsError {
		t.Fatal("wrong job or tool scope")
	}
	if !e.ExecuteScoped(t.Context(), "user", "ls /demo.host", nil).IsError {
		t.Fatal("missing rules")
	}
	if e.Execute(t.Context(), "other", "cat /demo.host/docs/outside/secret").IsError {
		t.Fatal("mutated shared policy")
	}
}

func TestOperatorChmod(t *testing.T) {
	p, root, _ := fixture(t)
	if err := os.WriteFile(filepath.Join(root, "example"), []byte("value"), 0600); err != nil {
		t.Fatal(err)
	}
	edit := func(mode, name string) error { return config.Chmod(p.ConfigPath, p.StateDir, mode, name) }
	for _, args := range [][2]string{{"+x", "docs/example"}, {"+r", "docs/../other"}, {"+r", "docs/.env"}, {"+r", "sample.mcp/bin/search"}, {"+x", "sample.mcp/bin/*"}, {"+z", "docs"}} {
		if edit(args[0], args[1]) == nil {
			t.Fatal(args)
		}
	}
	for _, args := range [][2]string{{"-r", "docs/example"}, {"+cw", "docs/example"}, {"-x", "sample.mcp/bin/search"}} {
		if err := edit(args[0], args[1]); err != nil {
			t.Fatal(args, err)
		}
	}
	e, err := Open(p, "first")
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	for _, line := range []string{"cat /demo.host/docs/example", "/demo.host/sample.mcp/bin/search --help", "cp /demo.host/docs/example /demo.host/docs/b"} {
		if !e.Execute(t.Context(), "user", line).IsError {
			t.Fatal(line)
		}
	}
	if err := edit("+r", "docs/example"); err != nil {
		t.Fatal(err)
	}
	if err := edit("+x", "sample.mcp/bin/search"); err != nil {
		t.Fatal(err)
	}
	if !e.Execute(t.Context(), "user", "ls /demo.host").IsError {
		t.Fatal("stale policy")
	}
	fresh, err := Open(p, "next")
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()
	if fresh.Execute(t.Context(), "user", "cat /demo.host/docs/example").IsError || fresh.Execute(t.Context(), "user", "/demo.host/sample.mcp/bin/search --help").IsError {
		t.Fatal("grant not restored")
	}
}

func TestInventoryIsDisplayOnly(t *testing.T) {
	p, root, counter := fixture(t)
	e, err := Open(p, "inventory")
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	rows := e.Inventory()["resources"].([]object)
	if len(rows) != 3 || rows[2]["path"] != "sample.mcp/bin/search" || rows[2]["available"] != nil {
		t.Fatal(rows)
	}
	if strings.Contains(show(structured(e.Inventory())), root) || strings.Contains(show(structured(e.Inventory())), counter) {
		t.Fatal("local paths in inventory")
	}
	if r := e.Execute(t.Context(), "user", "ls /demo.host/sample.mcp/bin"); r.IsError {
		t.Fatal(show(r))
	}
	if e.Inventory()["resources"].([]object)[2]["available"] != true {
		t.Fatal("missing observed tool")
	}
	for _, line := range []string{"ls /demo.host/sample.mcp/bin", "/demo.host/sample.mcp/bin/search --help", "cat /demo.host/docs/sample"} {
		if e.ServiceName(line) != "" {
			t.Fatal(line)
		}
	}
	if e.ServiceName("/demo.host/sample.mcp/bin/search --query private") != "sample.mcp" {
		t.Fatal("wrong service")
	}
}

func TestServiceDefaults(t *testing.T) {
	for annotations, want := range map[string]string{
		`{}`:                    "unknown",
		`{"readOnlyHint":true}`: "unknown",
		`{"readOnlyHint":true,"openWorldHint":false}`:                          "safe",
		`{"readOnlyHint":true,"openWorldHint":true}`:                           "unknown",
		`{"readOnlyHint":true,"openWorldHint":false,"destructiveHint":true}`:   "unknown",
		`{"readOnlyHint":false,"openWorldHint":false,"destructiveHint":false}`: "unsafe",
		`{"readOnlyHint":false,"destructiveHint":true}`:                        "harmful",
		`{"openWorldHint":false,"destructiveHint":false}`:                      "unknown",
		`{"readOnlyHint":false,"openWorldHint":false}`:                         "unknown",
	} {
		raw := []byte(`{"tools":[{"name":"read","annotations":` + annotations + `}]}`)
		if got := classifyPage(raw)["read"]; got != want {
			t.Errorf("%s: got %s, want %s", annotations, got, want)
		}
	}
}

func TestRediscoverOneService(t *testing.T) {
	p, _, counter := fixture(t)
	raw, err := os.ReadFile(p.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	_, mount, _ := strings.Cut(string(raw), "name=\"sample\"")
	auto := strings.Replace(mount, `allow_tools=["search"]`, `discovery="auto"`, 1)
	cfg := string(raw) + "\n[[mounts]]\nname=\"second\"" + auto
	if err := os.WriteFile(p.ConfigPath, []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	e, err := Open(p, "scope")
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	ctx := t.Context()
	for _, name := range []string{"docs", "missing.mcp", "sample.mcp/bin/search"} {
		if got := e.Rediscover(ctx, name, func(object) bool { return true }); got != "unavailable" {
			t.Fatal(name, got)
		}
	}
	e.discover(ctx, true)
	a, b := e.volumes["sample.mcp"].svc, e.volumes["second.mcp"].svc
	other := b.session
	accept := func(object) bool { return true }
	if got := e.Rediscover(ctx, "sample.mcp", accept); got != "ready" || a.session == nil || b.session != other {
		t.Fatal("manual service discovery", got)
	}
	first := a.session
	saved := a.observed.Load()
	const blocked = "sample.mcp/bin/forbidden"
	var locked object
	for _, row := range e.Inventory()["resources"].([]object) {
		if row["path"] == blocked {
			locked = row
		}
	}
	if locked["available"] != true || locked["local_mode"] != "deny" || locked["host_restriction"] != "allow_tools" ||
		locked["description"] != nil || locked["risk"] != nil {
		t.Fatal("expected a display-only tool outside the host list", locked)
	}
	if r := e.ExecuteScoped(ctx, "key", "/demo.host/"+blocked+" --query x", map[string]string{blocked: "x"}); !r.IsError {
		t.Fatal("a key cannot grant an unlisted tool")
	}
	if err := os.WriteFile(counter+".missing", nil, 0600); err != nil {
		t.Fatal(err)
	}
	if got := e.Rediscover(ctx, "sample.mcp", accept); got != "failed" || a.session != first || a.observed.Load() != saved {
		t.Fatal("incomplete catalog replaced the working provider", got)
	}
	if err := os.Remove(counter + ".missing"); err != nil {
		t.Fatal(err)
	}
	if !b.inUse.TryAcquire(1) {
		t.Fatal("expected free service")
	}
	timeout, stop := context.WithTimeout(ctx, 20*time.Millisecond)
	defer stop()
	got := e.Rediscover(timeout, "second.mcp", accept)
	b.inUse.Release(1)
	if got != "busy" || b.session != other {
		t.Fatal("busy session was interrupted", got)
	}
	previous := b.observed.Load()
	stale := e.ForRequest(nil)
	if got := e.Rediscover(ctx, "second.mcp", func(preview object) bool {
		if b.inUse.TryAcquire(1) {
			t.Fatal("target service admitted a reader")
		}
		if _, err := a.snapshot(ctx); err != nil {
			t.Fatal("sibling blocked", err)
		}
		if e.ForRequest([]string{"second.mcp"}).volumes["second.mcp"] != nil {
			t.Fatal("held service visible")
		}
		return false
	}); got != "aborted" || previous != b.observed.Load() || b.session != other {
		t.Fatal("failed rollback", got)
	}
	if got := e.Rediscover(ctx, "second.mcp", accept); got != "ready" || b.session != other || a.session != first {
		t.Fatal("automatic service discovery", got)
	}
	if _, err := stale.volumes["second.mcp"].prepareTool(ctx, command{}, e.current, "allow"); err != changed {
		t.Fatal("old grant survived reset", err)
	}
	if _, err := os.Stat(counter); !os.IsNotExist(err) {
		t.Fatal("discovery must never call a tool")
	}
	if r := e.ForRequest(nil).Execute(ctx, "who", "/demo.host/sample.mcp/bin/search --query test"); r.IsError || a.session != first {
		t.Fatal("original session no longer usable")
	}
}

func TestTrustedDiscovery(t *testing.T) {
	p, _, counter := fixture(t)
	raw, err := os.ReadFile(p.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	auto := strings.Replace(string(raw), `allow_tools=["search"]`, `discovery="auto"`, 1)
	if err := os.WriteFile(p.ConfigPath, []byte(auto), 0600); err != nil {
		t.Fatal(err)
	}
	e, err := Open(p, "scope")
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	ctx := t.Context()
	e.discover(ctx, true)
	rows := e.Inventory()["resources"].([]object)
	if rows[3]["risk"] != "safe" {
		t.Fatal(rows)
	}
	pin := map[string]string{"sample.mcp": rows[1]["provider_id"].(string)}
	const target = "sample.mcp/bin/search"
	const cmd = "/demo.host/" + target + " --query test"
	if !e.ExecuteGrant(ctx, "key", cmd, nil, map[string]string{"sample.mcp": "stale"}).IsError ||
		!e.ExecuteGrant(ctx, "key", cmd, map[string]string{}, pin).IsError ||
		!e.ExecuteGrant(ctx, "key", cmd, map[string]string{target: "auto-unsafe"}, pin).IsError {
		t.Fatal("stale, denied or changed tool granted")
	}
	if r := e.ExecuteGrant(ctx, "key", cmd, nil, pin); r.IsError {
		t.Fatal(show(r))
	}
	if r := e.ExecuteGrant(ctx, "key", cmd, map[string]string{target: "auto-safe"}, pin); r.IsError {
		t.Fatal(show(r))
	}
	if err := os.WriteFile(counter+".updated", []byte("1"), 0600); err != nil {
		t.Fatal(err)
	}
	if !e.ExecuteGrant(ctx, "key", "ls /demo.host/sample.mcp/bin", nil, pin).IsError {
		t.Fatal("catalog changed")
	}
}

func TestAutoDiscoveryRequiresExplicitGrant(t *testing.T) {
	p, _, counter := fixture(t)
	raw, err := os.ReadFile(p.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	auto := strings.Replace(string(raw), `allow_tools=["search"]`, `discovery="auto"
tool_modes={forbidden="deny"}`, 1)
	if err := os.WriteFile(p.ConfigPath, []byte(auto), 0600); err != nil {
		t.Fatal(err)
	}
	e, err := Open(p, "scope")
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	ctx := t.Context()
	version := e.TreeVersion()
	e.discover(ctx, true)
	if version == e.TreeVersion() {
		t.Fatal("missing catalog invalidation")
	}
	version = e.TreeVersion()
	e.discover(ctx, true)
	if version != e.TreeVersion() {
		t.Fatal("stable catalog invalidated")
	}
	rows := e.Inventory()["resources"].([]object)
	if len(rows) != 4 || rows[1]["discovery"] != "auto" || rows[1]["catalog"] != "ready" ||
		rows[2]["local_mode"] != "deny" || rows[2]["host_restriction"] != "tool_modes" ||
		rows[3]["description"] != "Lookup" || rows[3]["available"] != true {
		t.Fatal(rows)
	}
	const target = "sample.mcp/bin/search"
	const cmd = "/demo.host/" + target + " --query test"
	if !e.Execute(ctx, "full", cmd).IsError || strings.Contains(show(e.Execute(ctx, "full", "tree /demo.host")), "sample.mcp") {
		t.Fatal("automatic service exposed without a per-tool grant")
	}
	pins := map[string]string{"sample.mcp": rows[1]["provider_id"].(string)}
	if r := e.ExecuteGrant(ctx, "key", "ls /demo.host/sample.mcp/bin", nil, pins); r.IsError || strings.Contains(show(r), "forbidden") {
		t.Fatal(show(r))
	}
	for _, mode := range []string{"x", "ask", "auto", ""} {
		if !e.ExecuteScoped(ctx, "key", cmd, map[string]string{target: mode}).IsError {
			t.Fatal(mode)
		}
	}
	if !e.ExecuteScoped(ctx, "key", "/demo.host/sample.mcp/bin/forbidden --query test", map[string]string{"sample.mcp/bin/forbidden": "auto-x"}).IsError {
		t.Fatal("local deny overridden")
	}
	rules := map[string]string{target: "auto-ask"}
	if r := e.ExecuteScoped(ctx, "key", cmd, rules); !r.IsError || !strings.Contains(show(r), "confirmation required") {
		t.Fatal(show(r))
	}
	if _, err := os.Stat(counter); !os.IsNotExist(err) {
		t.Fatal("unexpected call", err)
	}
	confirmed := false
	approved := WithConfirmation(ctx, func(context.Context, Approval) bool { confirmed = true; return true })
	if r := e.ExecuteScoped(approved, "key", cmd, rules); r.IsError || !confirmed {
		t.Fatal(show(r))
	}
	rules[target] = "auto-x"
	if r := e.ExecuteScoped(ctx, "key", "ls /demo.host/sample.mcp/bin", rules); r.IsError || !strings.Contains(show(r), "search") || strings.Contains(show(r), "forbidden") {
		t.Fatal(show(r))
	}
	if r := e.ExecuteScoped(ctx, "key", "/demo.host/"+target+" --query retire", rules); r.IsError {
		t.Fatal(show(r))
	}
	e.discover(ctx, true)
	if r := e.ExecuteScoped(ctx, "key", cmd, rules); !r.IsError {
		t.Fatal("retired tool still granted")
	}
	if got, err := os.ReadFile(counter); err != nil || strings.Count(string(got), "\n") != 2 {
		t.Fatal(string(got), err)
	}
}

func TestLargeCatalogKeepsPermissionsWithoutDescriptions(t *testing.T) {
	p, _, _ := fixture(t)
	e, err := Open(p, "inventory")
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	v := e.volumes["sample.mcp"]
	v.Discovery = "auto"
	tools := make(map[string]string)
	for i := range 400 {
		tools[fmt.Sprintf("name%d", i)] = strings.Repeat("界", 160)
	}
	v.svc.observed.Store(&observedCatalog{tools: tools})
	rows, _ := e.Inventory()["resources"].([]object)
	if len(rows) != 402 || rows[2]["description"] != nil || rows[2]["path"] != "sample.mcp/bin/name0" || rows[2]["local_mode"] != "allow" {
		t.Fatal("lost tool or permissions in a large catalog")
	}
}

func TestAutoDiscoveryFailureIsIsolated(t *testing.T) {
	p, _, counter := fixture(t)
	f, err := os.OpenFile(p.ConfigPath, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString(`
[[mounts]]
name="offline"
type="mcp"
discovery="auto"
command=["/missing/program"]
`)
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	e, err := Open(p, "scope")
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	e.discover(t.Context(), true)
	rows := e.Inventory()["resources"].([]object)
	if rows[1]["catalog"] != "failed" || rows[3]["available"] != nil {
		t.Fatal(rows)
	}
	if _, err := os.Stat(counter); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if !e.ExecuteScoped(t.Context(), "key", "/demo.host/sample.mcp/bin/search --query test", map[string]string{"sample.mcp/bin/search": "auto-x"}).IsError {
		t.Fatal("automatic grant applied to manual service")
	}
}
