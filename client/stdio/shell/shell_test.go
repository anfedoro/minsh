package shell

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"minsh/client/internal/config"
	"minsh/client/internal/paths"
)

func TestRoutes(t *testing.T) {
	b, e := os.ReadFile("../../testdata/routes.json")
	if e != nil {
		t.Fatal(e)
	}
	var cases [][2]*string
	if e = json.Unmarshal(b, &cases); e != nil {
		t.Fatal(e)
	}
	for _, sample := range cases {
		c, e := parse(*sample[0])
		if sample[1] == nil {
			if e == nil {
				t.Errorf("accepted %q", *sample[0])
			}
			continue
		}
		host := "/"
		if len(c.parts) > 0 && c.parts[0] != "AGENTS.md" {
			host = c.parts[0]
		}
		if e != nil || host != *sample[1] {
			t.Error(*sample[0], host, e)
		}
	}
}

func fixture(t *testing.T) (paths.Paths, string, string) {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "test files")
	if e := os.Mkdir(dir, 0700); e != nil {
		t.Fatal(e)
	}
	count := filepath.Join(root, "counter")
	bin, e := os.Executable()
	if e != nil {
		t.Fatal(e)
	}
	p := paths.New(filepath.Join(root, "state"))
	p.ConfigPath = filepath.Join(root, "config.toml")
	s := fmt.Sprintf(`[device]
name="demo"
[policy]
default="deny"
[[mounts]]
name="docs"
type="filesystem"
path=%q
permissions=["list","read","search","pdf","image"]
exclude=["**/.env", "**/private/**"]
[[mounts]]
name="sample"
type="mcp"
command=[%q,"-test.run=^TestProvider$","--",%q]
allow_tools=["search"]
`, dir, bin, count)
	if e = os.WriteFile(p.ConfigPath, []byte(s), 0600); e != nil {
		t.Fatal(e)
	}
	return p, dir, count
}

// TestProvider is an isolated downstream executable using the real MCP protocol.
func TestProvider(t *testing.T) {
	if len(os.Args) < 4 || os.Args[len(os.Args)-2] != "--" {
		return
	}
	s := mcp.NewServer(&mcp.Implementation{Name: "fixture", Version: "1"}, &mcp.ServerOptions{Instructions: "Fixture guide"})
	// Change only the schema between discovery and the pre-call refresh.
	s.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			res, err := next(ctx, method, req)
			if list, ok := res.(*mcp.ListToolsResult); ok && err == nil {
				if _, err := os.Stat(os.Args[len(os.Args)-1] + ".missing"); err == nil {
					list.Tools = nil
				}
				if _, err := os.Stat(os.Args[len(os.Args)-1] + ".updated"); err == nil {
					for i, original := range list.Tools {
						if original.Name == "search" {
							tool := *original
							tool.InputSchema = object{"type": "object", "properties": object{"query": object{"type": "integer"}}}
							list.Tools[i] = &tool
						}
					}
				}
			}
			return res, err
		}
	})
	for _, name := range []string{"search", "forbidden"} {
		tool := &mcp.Tool{Name: name, Description: "Lookup", InputSchema: object{"type": "object", "properties": object{"query": object{"type": "string"}, "limit": object{"type": "integer", "minimum": 1}}, "required": []string{"query"}, "additionalProperties": false}}
		closed := false
		tool.Annotations = &mcp.ToolAnnotations{ReadOnlyHint: name == "search", DestructiveHint: &closed, OpenWorldHint: &closed}
		s.AddTool(tool, func(ctx context.Context, r *mcp.CallToolRequest) (*result, error) {
			f, e := os.OpenFile(os.Args[len(os.Args)-1], os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
			if e != nil {
				return nil, e
			}
			fmt.Fprintln(f, string(r.Params.Arguments))
			if strings.Contains(string(r.Params.Arguments), "retire") {
				s.RemoveTools("search")
			}
			f.Close()
			switch string(r.Params.Arguments) {
			case `{"query":"drop-reply"}`:
				os.Exit(42)
			case `{"query":"tool-error"}`:
				return failure(fmt.Errorf("private provider diagnostic")), nil
			}
			return structured(object{"results": []object{{"name": "b"}, {"name": "a"}, {"name": "b"}}}), nil
		})
	}
	if s.Run(context.Background(), &mcp.StdioTransport{}) != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

func show(r *result) string {
	b, _ := json.Marshal(r)
	return string(b)
}

func TestCatalog(t *testing.T) {
	p, _, counter := fixture(t)
	e, err := Open(p, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	bin := "/demo.host/sample.mcp/bin/"
	tool := bin + "search"
	for _, line := range []string{"ls " + bin, "cat " + tool, tool + " --help", "cat /demo.host/sample.mcp/AGENTS.md", "find /demo.host/sample.mcp -type tool", "grep /demo.host/sample.mcp Lookup"} {
		r := e.Execute(t.Context(), "local", line)
		if r.IsError || strings.Contains(show(r), "forbidden") {
			t.Fatal(line, show(r))
		}
	}
	for _, line := range []string{bin + "forbidden", tool + " --limit 0", tool + " --query X --limit 0", tool + " --query X | bad", tool + " --query X | head -z", `echo '{"query":1}' | ` + tool, `echo '{"query":"a","query":"b"}' | ` + tool, `echo '{} {}' | ` + tool, `echo '{}' | ` + tool + " --query X"} {
		if !e.Execute(t.Context(), "local", line).IsError {
			t.Error("accepted", line)
		}
	}
	if !e.Execute(t.Context(), "local", tool+` --query X | jq '.rows[][-1]'`).IsError {
		t.Fatal("accepted invalid index")
	}
	if _, err := os.Stat(counter); !os.IsNotExist(err) {
		t.Fatal("unexpected invocation")
	}
	for _, line := range []string{tool + " --query 001 --limit=2", tool + ` '{"query":"001","limit":2}'`, `echo '{"query":"001","limit":2}' | ` + tool} {
		r := e.Execute(t.Context(), "local", line+` | jq '.results[].name' | sort | uniq`)
		if r.IsError || r.Content[0].(*mcp.TextContent).Text != "a\nb" {
			t.Fatal(line, show(r))
		}
	}
	b, _ := os.ReadFile(counter)
	if strings.Count(string(b), `"query":"001"`) != 3 || strings.Count(string(b), "\n") != 3 {
		t.Fatal(string(b))
	}
}

func TestFilesystem(t *testing.T) {
	p, dir, _ := fixture(t)
	for k, v := range map[string]string{"visible.go": "first\nRouter\nlast\n", ".env": "Router-secret", "private/key": "Router-private", "two words": "Hello | world"} {
		name := filepath.Join(dir, k)
		os.MkdirAll(filepath.Dir(name), 0700)
		if e := os.WriteFile(name, []byte(v), 0600); e != nil {
			t.Fatal(e)
		}
	}
	if err := os.Symlink(".env", filepath.Join(dir, "alias")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("private", filepath.Join(dir, "aliasdir")); err != nil {
		t.Fatal(err)
	}
	e, err := Open(p, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	detail := e.Execute(t.Context(), "local", "ls -l /demo.host/docs")
	if detail.IsError || !strings.Contains(show(detail), "file read 18 ") {
		t.Fatal("long listing must include the actual file size", show(detail))
	}
	for line, want := range map[string]string{
		"ls /": "demo.host", "ls -la /demo.host/docs": "alias", "tree /demo.host/docs": "visible.go",
		"grep /demo.host/docs Router":                              "visible.go:2:Router",
		"find /demo.host/docs -name '*.go' | grep visible | wc -l": "1",
		"cat '/demo.host/docs/two words'":                          "Hello | world",
		"cat /demo.host/docs/visible.go --lines 2-2":               "Router",
	} {
		r := e.Execute(t.Context(), "local", line)
		if r.IsError || !strings.Contains(show(r), want) || strings.Contains(show(r), "Router-secret") || strings.Contains(show(r), "private") || strings.Contains(show(r), ".env") {
			t.Fatal(line, show(r))
		}
	}
	for _, target := range []string{"alias", "aliasdir/key", ".env", "private/key", "../config.toml"} {
		if !e.Execute(t.Context(), "local", "cat /demo.host/docs/"+target).IsError {
			t.Error(target)
		}
	}
	if err = os.WriteFile(p.ConfigPath, []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	if !e.Execute(t.Context(), "local", "cat /demo.host/docs/visible.go").IsError {
		t.Fatal("stale config")
	}
}

func TestHomeMountHidesPrivateTrees(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p := paths.New(filepath.Join(home, ".local", "state", "minsh"))
	p.ConfigPath = filepath.Join(home, ".config", "minsh", "config.toml")
	for _, dir := range []string{p.StateDir, filepath.Dir(p.ConfigPath), filepath.Join(home, "projects", "demo")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	cfg := fmt.Sprintf(`[device]
name="demo"
[policy]
default="deny"
[[mounts]]
type="filesystem"
name="home"
path=%q
permissions=["list", "read", "search"]
exclude=["**/.*"]
`, home)
	for path, data := range map[string]string{
		p.ConfigPath: cfg, p.CredentialsPath: "sample-secret", filepath.Join(home, "projects", "ok"): "sample-public",
		filepath.Join(home, "projects", "demo", ".env"): "sample-secret",
	} {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	e, err := Open(p, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	for _, cmd := range []string{"ls -la /demo.host/home", "tree /demo.host/home", "find /demo.host/home -name '*'", "grep /demo.host/home sample"} {
		got := e.Execute(t.Context(), "a", cmd)
		data := show(got)
		if got.IsError || !strings.Contains(data, "projects") || strings.Contains(data, "sample-secret") || strings.Contains(data, ".local") || strings.Contains(data, ".config") {
			t.Fatal(cmd, data)
		}
	}
	for _, cmd := range []string{
		"ls /demo.host/home/.local", "cat /demo.host/home/.config/minsh/config.toml",
		"grep /demo.host/home/.local sample", "cat /demo.host/home/.local/state/minsh/credentials.json | head",
		"nohup cat /demo.host/home/.local/state/minsh/credentials.json",
		"cat /demo.host/home/projects/demo/.env", "grep /demo.host/home/projects/demo/.env sample",
		"cat /demo.host/home/projects/demo/.env | head", "nohup cat /demo.host/home/projects/demo/.env",
	} {
		if !e.Execute(t.Context(), "a", cmd).IsError {
			t.Fatal(cmd)
		}
	}
}

func TestJobs(t *testing.T) {
	p, dir, _ := fixture(t)
	if err := os.WriteFile(filepath.Join(dir, "data"), []byte("completed"), 0600); err != nil {
		t.Fatal(err)
	}
	e, err := Open(p, "test")
	if err != nil {
		t.Fatal(err)
	}
	r := e.Execute(t.Context(), "a", "nohup cat /demo.host/docs/data")
	if r.IsError {
		t.Fatal(show(r))
	}
	path := r.StructuredContent.(object)["path"].(string)
	for _, cmd := range []string{"cat " + path + "/result", "cat " + path + "/status", "kill " + path} {
		if !e.Execute(t.Context(), "b", cmd).IsError {
			t.Fatal(cmd)
		}
	}
	for i := 0; i < 100; i++ {
		if !e.Execute(t.Context(), "a", "cat "+path+"/result").IsError {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	e.Close()
	e, err = Open(p, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	if r = e.Execute(t.Context(), "a", "cat "+path+"/result"); r.IsError || !strings.Contains(show(r), "completed") {
		t.Fatal(show(r))
	}
	if err := os.Remove(filepath.Join(dir, "data")); err != nil {
		t.Fatal(err)
	}
	if !e.Execute(t.Context(), "a", "cat "+path+"/result").IsError || strings.Contains(show(e.Execute(t.Context(), "a", "ls /demo.host/proc")), path) {
		t.Fatal("stale job source")
	}
}

func TestCancellationRetentionAndInterruptedRecovery(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "jobs")
	j, err := openJobs(dir, [32]byte{})
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	r, err := j.start("a", "host.host", command{target: "/host.host/slow"}, func(ctx context.Context) (*result, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	<-started
	id := r.StructuredContent.(object)["pid"].(string)
	address := []string{"host.host", "proc", id}
	if _, err = j.kill("b", address); err == nil {
		t.Fatal("cross-key cancellation")
	}
	if _, err = j.kill("a", address); err != nil {
		t.Fatal(err)
	}
	j.close()
	if j.records[id].Status != "interrupted" {
		t.Fatal("unconfirmed cancellation treated as success")
	}
	pending := &job{ID: "234", Owner: "a", Status: "running"}
	if err = j.persist(pending); err != nil {
		t.Fatal(err)
	}
	j, err = openJobs(dir, [32]byte{})
	if err != nil {
		t.Fatal(err)
	}
	defer j.close()
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.records["234"].Status != "interrupted" {
		t.Fatal("replayed job")
	}
	j.records[id].Finished = time.Now().Add(-retention)
	j.expire()
	if _, err = os.Stat(filepath.Join(dir, id+".json")); !os.IsNotExist(err) || j.records[id] != nil {
		t.Fatal("expired job retained")
	}
}

func TestCompletedJobLimits(t *testing.T) {
	for _, bound := range []string{"bytes", "records"} {
		t.Run(bound, func(t *testing.T) {
			j, err := openJobs(filepath.Join(t.TempDir(), "jobs"), [32]byte{})
			if err != nil {
				t.Fatal(err)
			}
			defer j.close()
			j.mu.Lock()
			if bound == "bytes" {
				// Leave one byte less than the reservation for a new job.
				j.records["1"] = &job{Finished: time.Now(), size: maxJobBytes - maxJobRecord + 1}
			} else {
				for i := range maxJobs {
					j.records[fmt.Sprint(i)] = &job{Finished: time.Now(), size: 256}
				}
			}
			j.mu.Unlock()
			run := func(context.Context) (*result, error) {
				t.Error("operation started despite job limit")
				return text("unexpected", nil), nil
			}
			if r, err := j.start("a", "demo.host", command{target: "/demo.host/docs"}, run); err != limit || r != nil {
				t.Fatalf("expected rejection without PID, got %v %v", r, err)
			}
		})
	}
}

func TestExpiredJobRetriesRemoval(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "jobs")
	j, err := openJobs(dir, [32]byte{})
	if err != nil {
		t.Fatal(err)
	}
	defer j.close()
	a := &job{ID: "123", Owner: "a", Status: "succeeded", Finished: time.Now().Add(-retention), Result: text("expired", nil)}
	if err := j.persist(a); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, a.ID+".json")
	// Force ENOTDIR on removal, independently of the test user's privileges.
	j.mu.Lock()
	j.records[a.ID] = a
	j.dir = file
	j.mu.Unlock()
	p := []string{"demo.host", "proc", a.ID}
	for _, field := range []string{"status", "progress", "result", "stderr"} {
		if _, err := j.read("a", append(p, field)); err != unavailable {
			t.Fatalf("expired field %s: %v", field, err)
		}
	}
	if entries, err := j.list("a", "/demo.host/proc", p[:2]); err != nil || len(entries) != 0 {
		t.Fatalf("expired job listed: %v %v", entries, err)
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if pending := j.records["123"]; pending == nil || pending.size == 0 || pending.Result != nil {
		t.Fatal("failed removal must retain disk accounting only")
	}
	j.dir = dir
	j.expire()
	if _, err := os.Stat(file); !os.IsNotExist(err) || len(j.records) != 0 {
		t.Fatal("cleanup did not retry removal")
	}
}

func TestMetadataAndPrivateFiles(t *testing.T) {
	p, dir, _ := fixture(t)
	if err := os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte("real file"), 0600); err != nil {
		t.Fatal(err)
	}
	e, err := Open(p, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	const listing = "ls /demo.host"
	page := e.Execute(t.Context(), "a", listing)
	tag := e.MetadataTag(listing, page)
	if tag == "" || tag != e.MetadataTag(listing, page) {
		t.Fatal("unstable metadata tag")
	}
	if r := e.Execute(t.Context(), "a", "ls /demo.host/sample.mcp/bin"); r.IsError {
		t.Fatal(show(r))
	}
	if tag == e.MetadataTag(listing, page) {
		t.Fatal("reused a tag from before the catalog update")
	}
	for line, want := range map[string]bool{
		"ls /demo.host": true, "cat /demo.host/AGENTS.md": true, "cat /demo.host/sample.mcp/bin/search": true,
		"ls /demo.host/docs": false, "cat /demo.host/docs/AGENTS.md": false, "ls /demo.host/proc": false,
		"find /demo.host/docs -name '*.md'": false, "/demo.host/sample.mcp/bin/search --query test": false,
	} {
		r := e.Execute(t.Context(), "a", line)
		if r.IsError || (e.MetadataTag(line, r) != "") != want {
			t.Fatal(line, show(r))
		}
	}
	if err = os.Chmod(p.ConfigPath, 0644); err != nil {
		t.Fatal(err)
	}
	if !e.Execute(t.Context(), "a", "ls /").IsError {
		t.Fatal("insecure config accepted")
	}
}

func TestFailureIsolationAndExclusions(t *testing.T) {
	p, dir, _ := fixture(t)
	f, err := os.OpenFile(p.ConfigPath, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprint(f, `
[[mounts]]
name = "broken"
type = "mcp"
command = ["/nonexistent/provider"]
allow_tools = ["example"]
[supervisor]
enabled = true
`)
	f.Close()
	if err = os.WriteFile(filepath.Join(dir, "fake.txt"), []byte("%PDF-1234567"), 0600); err != nil {
		t.Fatal(err)
	}
	e, err := Open(p, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	for _, line := range []string{"ls /demo.host/broken.mcp/bin", "cat /demo.host/docs/fake.txt --offset-bytes 5", "/demo.host/supervisor.mcp/bin/supervisor_state_update"} {
		if !e.Execute(t.Context(), "a", line).IsError {
			t.Fatal(line)
		}
	}
	for _, line := range []string{"ls /demo.host/docs", "ls /demo.host/sample.mcp/bin", "ls /demo.host/supervisor.mcp/bin"} {
		if r := e.Execute(t.Context(), "a", line); r.IsError {
			t.Error(line, show(r))
		}
	}
}

func TestFilesystemNamedLikeServiceIsNotCallable(t *testing.T) {
	p, dir, counter := fixture(t)
	cfg, err := os.ReadFile(p.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.ConfigPath, []byte(strings.Replace(string(cfg), `name="docs"`, `name="docs.mcp"`, 1)), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "bin"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bin", "search"), []byte("fixture"), 0700); err != nil {
		t.Fatal(err)
	}
	e, err := Open(p, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	run := func(line string) *result { return e.Execute(t.Context(), "local", line) }
	const file = "/demo.host/docs.mcp/bin/search"
	if r := run("cat " + file); r.IsError || r.Content[0].(*mcp.TextContent).Text != "fixture" {
		t.Fatal(show(r))
	}
	for _, line := range []string{file, file + " --help", file + " --query test", "nohup " + file, `echo '{"query":"test"}' | ` + file, "ls /demo.host | " + file} {
		if r := run(line); !r.IsError || r.StructuredContent != nil {
			t.Fatal("filesystem command accepted", line, show(r))
		}
	}
	if _, err := os.Stat(counter); !os.IsNotExist(err) {
		t.Fatal("unexpected fallback to the MCP service")
	}
}

func testPipeline(r *result, args [][]string) (*result, error) {
	filters, err := compileFilters(args)
	if err != nil {
		return nil, err
	}
	return pipeline(r, filters)
}

func TestJSONColumns(t *testing.T) {
	const table = `{"rows":[["demo.Router",3],["demo.Other",5]]}`
	for _, tc := range []struct{ input, expr, want string }{
		{table, ".rows[][0]", "demo.Router\ndemo.Other"},
		{table, ".rows[1][1]", "5"},
		{table, ".rows[0][]", "demo.Router\n3"},
		{table, ".rows[2]", "null"},
		{`[{"name":"Router"}]`, ".[0].name", "Router"},
		{`[{"name":"Router"}]`, ".[].name", "Router"},
		{`{"rows":[]}`, ".rows[][0]", ""},
	} {
		f := []string{"jq", tc.expr}
		if !validFilter(f) {
			t.Errorf("rejected %s", tc.expr)
			continue
		}
		got, err := testPipeline(text(tc.input, nil), [][]string{f})
		if err != nil || got.Content[0].(*mcp.TextContent).Text != tc.want {
			t.Errorf("%s: got %v, %v, want %q", tc.expr, got, err, tc.want)
		}
	}
	if _, err := testPipeline(text(table, nil), [][]string{{"jq", ".[0]"}}); !errors.Is(err, incompatible) {
		t.Fatal("indexed an object as an array", err)
	}
	for _, bad := range []string{"[0]", ".[-1]", ".rows[1:3]", ".rows[", ".rows[00]", ".rows[0]name", ".rows.[1]", ".rows[2147483648]", ".rows[0] | .foo"} {
		if validFilter([]string{"jq", bad}) {
			t.Error("accepted", bad)
		}
	}
}

func TestLimitsAndSchema(t *testing.T) {
	invalid := []string{"ls / | head -0", "ls / | jq '.foo; .bar'", "ls / | grep X && true", strings.Repeat("x", 65537), "ls /" + strings.Repeat(" | sort", 16)}
	for _, line := range invalid {
		if _, e := parse(line); e == nil {
			t.Error("accepted invalid syntax")
		}
	}
	if _, e := testPipeline(text("partial", object{"truncated": true}), [][]string{{"wc", "-l"}}); e == nil {
		t.Fatal("counted partial data")
	}
	if _, e := testPipeline(&result{Content: []mcp.Content{&mcp.ImageContent{Data: []byte{1}, MIMEType: "image/png"}}}, [][]string{{"sort"}}); e == nil {
		t.Fatal("silently coerced image")
	}
	tool := &mcp.Tool{InputSchema: object{"type": "object", "properties": object{"nested": object{"type": "object", "properties": object{"active": object{"type": "boolean"}}, "required": []string{"active"}}}, "required": []string{"nested"}}}
	for _, line := range []string{`{"nested":{"active":"true"}}`, `{"nested":{"active":false,"active":true}}`, `{"nested":{}}`} {
		if _, e := arguments(tool, command{args: []string{line}}); e == nil {
			t.Error(line)
		}
	}
	if _, e := arguments(tool, command{args: []string{"--nested", `{"active":true}`}}); e != nil {
		t.Fatal(e)
	}
}

func TestListingCursorScope(t *testing.T) {
	p, dir, _ := fixture(t)
	for _, file := range []string{"a", "b", "c", ".env"} {
		if err := os.WriteFile(filepath.Join(dir, file), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	e, err := Open(p, "scope")
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	line := "ls /demo.host/docs --limit 2"
	page := e.Execute(t.Context(), "a", line)
	if page.IsError {
		t.Fatal(show(page))
	}
	d := page.StructuredContent.(object)
	if d["truncated"] != true || len(d["entries"].([]any)) != 2 {
		t.Fatal(show(page))
	}
	next := line + " --cursor " + d["next_cursor"].(string)
	second := e.Execute(t.Context(), "a", next)
	if second.IsError || !strings.Contains(show(second), "/docs/c") || second.StructuredContent.(object)["truncated"] != false {
		t.Fatal(show(second))
	}
	for _, q := range []string{next + "0", strings.Replace(next, "ls ", "ls -l ", 1), strings.Replace(next, "--limit 2", "--limit 1", 1), line + " | wc -l"} {
		if !e.Execute(t.Context(), "a", q).IsError {
			t.Fatal(q)
		}
	}
	if !e.Execute(t.Context(), "b", next).IsError {
		t.Fatal("cross-key cursor")
	}
	if err := os.WriteFile(filepath.Join(dir, "extra"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if !e.Execute(t.Context(), "a", next).IsError {
		t.Fatal("stale cursor")
	}
}

func TestActiveJobLimit(t *testing.T) {
	j, err := openJobs(filepath.Join(t.TempDir(), "jobs"), [32]byte{})
	if err != nil {
		t.Fatal(err)
	}
	defer j.close()
	slow := func(ctx context.Context) (*result, error) { <-ctx.Done(); return nil, ctx.Err() }
	for i := 0; i < 4; i++ {
		if _, err := j.start("a", "demo.host", command{target: "/demo.host/docs"}, slow); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := j.start("b", "demo.host", command{target: "/demo.host/docs"}, slow); err != limit {
		t.Fatalf("expected limit, got %v", err)
	}
}

func TestBoundedInput(t *testing.T) {
	for _, bad := range []string{"{\n}\n", strings.Repeat("x", 100), "\n"} {
		if _, err := io.ReadAll(boundedInput(io.NopCloser(strings.NewReader(bad)), 10)); err == nil {
			t.Fatal("invalid frame")
		}
	}
	good := "{}\n{\"a\":2}\n"
	b, err := io.ReadAll(boundedInput(io.NopCloser(strings.NewReader(good)), 10))
	if err != nil || string(b) != good {
		t.Fatal(err, string(b))
	}
}

func TestProviderOutcome(t *testing.T) {
	for _, tc := range []struct{ query, status, message string }{
		{"drop-reply", "interrupted", "outcome unknown"},
		{"tool-error", "failed", "downstream tool returned an error"},
	} {
		t.Run(tc.query, func(t *testing.T) {
			p, _, counter := fixture(t)
			e, err := Open(p, "scope")
			if err != nil {
				t.Fatal(err)
			}
			defer e.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			run := func(line string) *result { return e.Execute(ctx, "a", line) }
			command := "/demo.host/sample.mcp/bin/search --query " + tc.query
			check := func(r *result, part string) {
				t.Helper()
				if !strings.Contains(show(r), part) || strings.Contains(show(r), "private provider diagnostic") {
					t.Fatal(show(r))
				}
			}
			job := run("nohup " + command)
			if job.IsError {
				t.Fatal(show(job))
			}
			path := job.StructuredContent.(object)["path"].(string)
		poll:
			for {
				state := run("cat " + path + "/status")
				if !state.IsError {
					switch status := state.StructuredContent.(object)["status"]; status {
					case "queued", "running":
					case tc.status:
						break poll
					default:
						t.Fatalf("unexpected status: %v", status)
					}
				}
				if ctx.Err() != nil {
					t.Fatal(show(state))
				}
				time.Sleep(10 * time.Millisecond)
			}
			result := run("cat " + path + "/result")
			if !result.IsError {
				t.Fatal("unexpected success", show(result))
			}
			if tc.status == "interrupted" {
				check(run("cat "+path+"/stderr"), tc.message)
			} else {
				check(result, tc.message)
			}
			r := run(command)
			if !r.IsError {
				t.Fatal("lost error")
			}
			check(r, tc.message)
			if r := run("ls /demo.host/sample.mcp/bin"); r.IsError {
				t.Fatal(show(r))
			}
			if r := run("ls /demo.host/docs"); r.IsError {
				t.Fatal(show(r))
			}
			data, err := os.ReadFile(counter)
			if err != nil || strings.Count(string(data), "\n") != 2 {
				t.Fatalf("expected one call for each explicit request: %q, %v", data, err)
			}
		})
	}
}

func TestCatalogRemoval(t *testing.T) {
	p, _, counter := fixture(t)
	e, err := Open(p, "scope")
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	bin := "/demo.host/sample.mcp/bin/"
	call := bin + "search --query retire"
	if r := e.Execute(t.Context(), "a", call); r.IsError {
		t.Fatal(show(r))
	}
	for _, line := range []string{call, "nohup " + call, "echo '{}' | " + bin + "search", bin + "search --help", "cat " + bin + "search", "nohup " + bin + "forbidden", "echo '{}' | " + bin + "forbidden"} {
		if !e.Execute(t.Context(), "a", line).IsError {
			t.Fatal(line)
		}
	}
	b, _ := os.ReadFile(counter)
	if strings.Count(string(b), "\n") != 1 {
		t.Fatal("unexpected invocation")
	}
}

func TestFiltersAndLimits(t *testing.T) {
	input := "ab\nab\nba\naa\n"
	for filter, want := range map[string]string{"head -2": "ab\nab", "tail -2": "ba\naa", "uniq": "ab\nba\naa", "grep ab": "ab\nab", "wc -l": "4", "sort": "aa\nab\nab\nba", "head -2 | uniq | wc -l": "1"} {
		c, err := parse("cat /demo.host/docs/data | " + filter)
		if err != nil {
			t.Fatal(err)
		}
		r, err := pipeline(text(input, nil), c.filters)
		if err != nil || r.Content[0].(*mcp.TextContent).Text != want {
			t.Fatal(filter, err, show(r))
		}
	}
	if _, err := pipeline(text(strings.Repeat("x", maxOutput), nil), nil); err != limit {
		t.Fatalf("expected size rejection, got %v", err)
	}
}

func TestLineCountBounds(t *testing.T) {
	for _, raw := range []string{"0", "65537", "4294967295", "4294967296"} {
		if n, ok := lineCount([]string{"head", "-n", raw}); ok || n != 0 {
			t.Errorf("invalid count %s returned (%d, %t)", raw, n, ok)
		}
	}
	if n, ok := lineCount([]string{"tail", "-65536"}); !ok || n != maxRows {
		t.Errorf("maximum count returned (%d, %t)", n, ok)
	}
}

func TestRejectInvalidPipelineBeforeCall(t *testing.T) {
	p, _, counter := fixture(t)
	e, err := Open(p, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	for _, filter := range []string{"head -n -2", "tail -+3", "head -n +2"} {
		r := e.Execute(t.Context(), "a", "/demo.host/sample.mcp/bin/search --query X | "+filter)
		if !r.IsError || !strings.Contains(show(r), "filter 1") {
			t.Errorf("expected a filter error for %s", filter)
		}
	}
	if _, err := os.Stat(counter); !os.IsNotExist(err) {
		t.Error("invalid filter invoked a tool")
	}
}

func TestBlankRecordsInPipeline(t *testing.T) {
	for filter, want := range map[string]string{
		"head -1 | wc -l": "1", "tail -2 | wc -l": "2",
		"sort | uniq | wc -l": "2", "grep missing | wc -l": "0",
	} {
		c, err := parse("cat /demo.host/docs/data | " + filter)
		if err != nil {
			t.Fatal(err)
		}
		r, err := pipeline(text("\nx\n\n", nil), c.filters)
		if err != nil || r.Content[0].(*mcp.TextContent).Text != want {
			t.Errorf("%s: %v %s", filter, err, show(r))
		}
	}
}

func TestBackgroundPreflight(t *testing.T) {
	p, dir, counter := fixture(t)
	for _, name := range []string{"data", "scan.pdf"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("sample"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	e, err := Open(p, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	for _, cmd := range []string{
		"cat /demo.host/docs/data --lines 2-1",
		"cat /demo.host/docs/scan.pdf --pages 1 --format image --offset-chars 1",
		"cat /demo.host/docs/scan.pdf --pages 1 --start-page 2",
		"cat /demo.host/docs/scan.pdf --pages 1 --format text --max-side 1",
		"cat /demo.host/docs/scan.pdf --pages 1 --format image | wc -l",
		"cat /demo.host/sample.mcp/bin/forbidden",
		"cat /demo.host/sample.mcp/bin/search --lines 1-2",
		"ls /demo.host/sample.mcp/bin/search",
		"cat /demo.host", "cat /demo.host/AGENTS.md/other",
	} {
		if r := e.Execute(t.Context(), "a", "nohup "+cmd); !r.IsError {
			t.Errorf("accepted %q", cmd)
		}
	}
	if _, err := os.Stat(counter); !os.IsNotExist(err) {
		t.Error("unexpected invocation")
	}
	if r := e.Execute(t.Context(), "a", "ls /demo.host/proc"); r.IsError || len(r.StructuredContent.(object)["entries"].([]any)) != 0 {
		t.Error("invalid command left jobs")
	}
}

func TestPartialFinalLine(t *testing.T) {
	p, dir, _ := fixture(t)
	data := "first\n" + strings.Repeat("x", 256<<10) + "\nlast\n"
	if err := os.WriteFile(filepath.Join(dir, "data"), []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	e, err := Open(p, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	const cmd = "cat /demo.host/docs/data --lines "
	r := e.Execute(t.Context(), "a", cmd+"2-2")
	if r.IsError || r.StructuredContent.(object)["truncated"] != true {
		t.Error("partial final line reported as complete")
	}
	if r := e.Execute(t.Context(), "a", cmd+"2-2 | wc -l"); !r.IsError {
		t.Error("incomplete range reached filter")
	}
	if r := e.Execute(t.Context(), "a", cmd+"1-1 | wc -l"); r.IsError || r.Content[0].(*mcp.TextContent).Text != "1" {
		t.Error("complete range rejected")
	}
}

func TestFilterRecordLimit(t *testing.T) {
	full := strings.Repeat("x\n", maxRows)
	filters := [][]string{{"grep", "x"}, {"head", "-n", "65536"}, {"tail", "-20"}, {"wc", "-l"}}
	r, err := testPipeline(text(full, nil), filters)
	if err != nil || r.Content[0].(*mcp.TextContent).Text != "20" {
		t.Fatalf("full input: %v", err)
	}
	if _, err := testPipeline(text(full+"x", nil), filters); err == nil {
		t.Fatal("too many input records")
	}
	if _, err := testPipeline(structured(object{"field": full}), [][]string{{"jq", ".field"}, {"head", "-1"}}); err == nil {
		t.Fatal("too many records between stages")
	}
}

func TestRefreshBeforeCallRejectsChangedSchema(t *testing.T) {
	p, _, counter := fixture(t)
	e, err := Open(p, "scope")
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	path := "/demo.host/sample.mcp/bin/search"
	c, err := parse(path + " --query string")
	if err != nil {
		t.Fatal(err)
	}
	op, err := e.prepare(t.Context(), "a", c)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(counter+".updated", nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = op(t.Context()); err != changed {
		t.Fatalf("stale invocation: %v", err)
	}
	if !e.Execute(t.Context(), "a", path+" --query string").IsError {
		t.Fatal("old type accepted")
	}
	if _, err = os.Stat(counter); !os.IsNotExist(err) {
		t.Fatal("unexpected call")
	}
	if r := e.Execute(t.Context(), "a", path+" --query 7"); r.IsError {
		t.Fatal(show(r))
	}
	if data, err := os.ReadFile(counter); err != nil || strings.TrimSpace(string(data)) != "{\"query\":7}" {
		t.Fatal(string(data), err)
	}
}

func TestSameToolOnDifferentMounts(t *testing.T) {
	p, _, counter := fixture(t)
	cfg, err := config.LoadPrivate(p.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	other := cfg.Mounts[1]
	other.Name = "other"
	other.Command = append([]string(nil), other.Command...)
	other.Command[len(other.Command)-1] = counter + "-other"
	cfg.Mounts = append(cfg.Mounts, other)
	if err = config.Write(p.ConfigPath, cfg, true); err != nil {
		t.Fatal(err)
	}
	e, err := Open(p, "scope")
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	for _, mount := range []string{"sample", "other"} {
		tool := "/demo.host/" + mount + ".mcp/bin/search"
		if r := e.Execute(t.Context(), "a", tool+" --help"); r.IsError || !strings.Contains(show(r), tool) {
			t.Fatal(show(r))
		}
	}
	for name, file := range map[string]string{"sample": counter, "other": counter + "-other"} {
		if r := e.Execute(t.Context(), "a", "/demo.host/"+name+".mcp/bin/search --query "+name); r.IsError {
			t.Fatal(show(r))
		}
		if data, err := os.ReadFile(file); err != nil || strings.TrimSpace(string(data)) != fmt.Sprintf("{\"query\":%q}", name) {
			t.Fatal(string(data), err)
		}
	}
}

func TestDiscoveryErrorsGuideRetryWithoutCallingProvider(t *testing.T) {
	p, _, counter := fixture(t)
	e, err := Open(p, "scope")
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	tool := "/demo.host/sample.mcp/bin/search"
	for line, hint := range map[string]string{
		"ls -la /demo.host/sample.mcp/ /demo.host/private-name/": "access denied",
		"ls /demo.host/docs --limit 5 /demo.host/private-name":   "before listing options",
		tool + " --stats private-name":                           "--help",
		"nohup " + tool + " --stats=true":                        "--help",
	} {
		r := e.Execute(t.Context(), "a", line)
		if !r.IsError || !strings.Contains(show(r), hint) || strings.Contains(show(r), "private-name") {
			t.Fatal(show(r))
		}
	}
	if r := e.Execute(t.Context(), "a", tool+" --help"); r.IsError || !strings.Contains(show(r), "--query") {
		t.Fatal(show(r))
	}
	if _, err := os.Stat(counter); !os.IsNotExist(err) {
		t.Fatal("unexpected tools/call")
	}
	if r := e.Execute(t.Context(), "a", tool+" --query ok"); r.IsError {
		t.Fatal(show(r))
	}
	if data, err := os.ReadFile(counter); err != nil || strings.Count(string(data), "\n") != 1 {
		t.Fatal("wrong number of calls", err)
	}
}

func TestNamedToolParameters(t *testing.T) {
	props := object{"detail": object{"type": "string", "enum": []string{"identity", "stats"}}}
	tool := &mcp.Tool{InputSchema: object{"type": "object", "properties": props}}
	const bin = "/demo.host/sample.mcp/bin/list_projects"
	for _, line := range []string{bin + " --stats true", bin + ` '{"stats":true}'`, `echo '{"stats":true}' | ` + bin} {
		c, err := parse(line)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = arguments(tool, c); err != unknownArgument {
			t.Fatalf("%s: %v", line, err)
		}
	}
	for _, line := range []string{bin + " --detail stats", bin + ` '{"detail":"stats"}'`, `echo '{"detail":"stats"}' | ` + bin} {
		c, err := parse(line)
		if err != nil {
			t.Fatal(err)
		}
		args, err := arguments(tool, c)
		if err != nil || args["detail"] != "stats" || len(args) != 1 {
			t.Fatal(args, err)
		}
	}
	for _, schema := range []object{
		{"type": "object"},
		{"type": "object", "properties": props, "additionalProperties": true},
		{"type": "object", "properties": props, "additionalProperties": object{"type": "boolean"}},
		{"type": "object", "properties": props, "patternProperties": object{"^sta": object{"type": "boolean"}}},
		{"type": "object", "properties": props, "allOf": []object{{"properties": object{"stats": object{"type": "boolean"}}}}},
	} {
		tool.InputSchema = schema
		if _, err := arguments(tool, command{input: object{"stats": true}}); err != nil {
			t.Fatal(schema, err)
		}
	}
	for _, additional := range []any{false, object{"type": "integer"}} {
		tool.InputSchema = object{"type": "object", "properties": props, "additionalProperties": additional}
		if _, err := arguments(tool, command{input: object{"stats": true}}); err == nil {
			t.Fatal("ignored explicit schema")
		}
	}
}
