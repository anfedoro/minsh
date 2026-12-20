package shell

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestGuideAndDiagnostics(t *testing.T) {
	p, _, counter := fixture(t)
	e, err := Open(p, "scope")
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	for topic, want := range topics {
		if topic == "guide" {
			continue
		}
		for _, cmd := range []string{"help " + topic, topic + " --help"} {
			r := e.Execute(t.Context(), "a", cmd)
			if r.IsError || r.Content[0].(*mcp.TextContent).Text != want {
				t.Fatal(cmd, show(r))
			}
		}
	}
	for line, hint := range map[string]string{
		"help":                                "MINSH commands",
		"cat /AGENTS.md":                      "source_drift",
		"cat /demo.host/AGENTS.md":            "SERVICE.mcp/bin",
		"cat /demo.host/sample.mcp/AGENTS.md": "/demo.host/sample.mcp/bin",
	} {
		r := e.Execute(t.Context(), "a", line)
		if r.IsError || !strings.Contains(show(r), hint) {
			t.Fatal(line, show(r))
		}
	}
	for line, hint := range map[string]string{
		"find /demo.host/docs --maxdepth 3":                               "--depth",
		"/demo.host/sample.mcp/bin/search --query example | grep -E":      "one quoted expression",
		"cat /demo.host/docs/scan.pdf --format image":                     "page_count",
		"cat /demo.host/docs/scan.pdf --lines 1-3":                        "help cat",
		"cat /demo.host/docs/scan.pdf --pages 2 --format image --limit 5": "help cat",
		"echo '{}' | /demo.host/sample.mcp/search":                        "/bin/TOOL",
		"nohup /demo.host/sample.mcp/bin/search --limit private-value":    "--limit",
		"/demo.host/sample.mcp/bin/search --query private-value$":         "single quotes",
		"/demo.host/sample.mcp/bin/search":                                "missing required --query",
	} {
		r := e.Execute(t.Context(), "a", line)
		if !r.IsError || !strings.Contains(show(r), hint) || strings.Contains(show(r), "private-value") {
			t.Fatal(line, show(r))
		}
	}
	if _, err := os.Stat(counter); !os.IsNotExist(err) || len(e.jobs.records) != 0 {
		t.Fatal("unexpected call or PID")
	}
}

func TestSchemaExampleAndArrayHint(t *testing.T) {
	schema := object{"type": "object", "properties": object{"project": object{"type": "string"}, "aspects": object{"type": "array", "items": object{"type": "string", "enum": []string{"a'b|x", "languages"}}}}, "required": []string{"project"}}
	tool := &mcp.Tool{Name: "architecture", InputSchema: schema}
	const target = "/demo.host/sample.mcp/bin/architecture"
	for _, input := range []string{" --aspects languages", " --aspects true", " --aspects '[1]'"} {
		c, err := parse(target + " --project example" + input)
		if err != nil {
			t.Fatal(err)
		}
		_, err = arguments(tool, c)
		if err == nil || !strings.Contains(err.Error(), "--aspects") || !strings.Contains(err.Error(), "array of strings") {
			t.Fatal(input, err)
		}
	}
	h := help(tool, target).Content[0].(*mcp.TextContent).Text
	_, tail, ok := strings.Cut(h, "EXAMPLE (sample values only)\n  ")
	line, _, _ := strings.Cut(tail, "\n")
	c, err := parse(line)
	if !ok || err != nil || len(c.filters) != 0 || c.target != target {
		t.Fatal(h)
	}
	args, err := arguments(tool, c)
	if err != nil || args["aspects"].([]any)[0] != "a'b|x" {
		t.Fatal(args, err)
	}
	schema["required"] = []string{"missing"}
	if strings.Contains(help(tool, target).Content[0].(*mcp.TextContent).Text, "EXAMPLE (") {
		t.Fatal("invalid example")
	}
}

func TestProjectionExample(t *testing.T) {
	record := object{"type": "object", "required": []string{"name"}, "properties": object{"name": object{"type": "string"}}}
	list := object{"type": "array", "items": object{"$ref": "#/$defs/Row"}}
	schema := object{"type": "object", "required": []string{"rows"}, "properties": object{"rows": list}, "$defs": object{"Row": record}}
	tool := &mcp.Tool{Name: "results", InputSchema: object{"type": "object"}, OutputSchema: schema}
	const target = "/demo.host/sample.mcp/bin/results"
	h := help(tool, target).Content[0].(*mcp.TextContent).Text
	_, tail, ok := strings.Cut(h, "append ")
	suffix, _, _ := strings.Cut(tail, " (")
	if !ok || suffix != "| jq '.rows[].name' | head -3" {
		t.Fatal(h)
	}
	c, err := parse(target + " '{}' " + suffix)
	if err != nil || len(c.filters) != 2 {
		t.Fatal(err, suffix)
	}
	for _, invalid := range []any{nil, object{}, object{"$ref": "https://example.invalid/Row"}, object{"$ref": "#/$defs/Unknown"}, object{"type": "object", "properties": record["properties"]}} {
		list["items"] = invalid
		data, _ := json.Marshal(schema)
		if projectionExample(data) != "" {
			t.Fatal("unsupported or optional field", invalid)
		}
	}
	list["items"] = record
	for _, key := range []string{"a.b", "bad-key", "a[]", "a' | head -2", "a\n"} {
		schema["properties"] = object{key: list}
		schema["required"] = []string{key}
		data, _ := json.Marshal(schema)
		if projectionExample(data) != "" {
			t.Fatal("invalid selector", key)
		}
	}
}

func TestPageRange(t *testing.T) {
	for _, s := range []string{"0", "2-1", "1-9", "1-1073741824", "1-3,4-9", "2-", "1,,2", "1-2-3"} {
		if _, err := pageNumbers(s); err == nil {
			t.Fatal(s)
		}
	}
	if pages, err := pageNumbers("1-2,4,6-7"); err != nil || len(pages) != 5 || pages[3] != 6 {
		t.Fatal(pages, err)
	}
}

func TestAgentCommands(t *testing.T) {
	p, dir, counter := fixture(t)
	e, err := Open(p, "scope")
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	const tool = "/demo.host/sample.mcp/bin/search"
	if err := os.WriteFile(dir+"/lines", []byte("MCP.one\nmcpXone\nТест\n--help\n"), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(line string) *result {
		t.Helper()
		r := e.Execute(t.Context(), "a", line)
		if r.IsError {
			t.Fatal(line, show(r))
		}
		return r
	}
	for line, want := range map[string]string{
		"cat /demo.host/docs/lines | grep -i mcp | wc -l":                   "2",
		"cat /demo.host/docs/lines | grep -i 'mcp.one'":                     "MCP.one",
		"cat /demo.host/docs/lines | grep -Ei '^тест$'":                     "Тест",
		"cat /demo.host/docs/lines | grep -i -E 'mcp.one' | wc -l":          "2",
		"cat /demo.host/docs/missing --help":                                topics["cat"],
		"grep -E /demo.host/docs 'Execute\\(|runShell|shell\\.Open' --help": topics["grep"],
		"echo 'a;b'": "a;b",
		"echo a\\;b": "a;b",
	} {
		if got := run(line).Content[0].(*mcp.TextContent).Text; got != want {
			t.Errorf("%s: %q", line, got)
		}
	}
	if !strings.Contains(show(run("grep /demo.host/docs/lines '--help'")), ":4:--help") {
		t.Fatal("quoted help treated as an option")
	}
	if !strings.Contains(show(run(tool+" --query abc --help")), "--query") {
		t.Fatal("missing tool help")
	}
	line, asJSON := outputMode("cat /demo.host/AGENTS.md; echo ---; cat /demo.host/sample.mcp/AGENTS.md; echo ---; ls /demo.host/sample.mcp/bin --json")
	r := run(line)
	if !asJSON || len(r.Content) != 5 || r.Content[1].(*mcp.TextContent).Text != "---" || len(publicResult(r, true).StructuredContent.(object)["results"].([]any)) != 5 {
		t.Fatal(show(r))
	}
	for _, cmd := range []string{"echo a;;echo b", ";echo b", "echo a;echo 'bad", strings.Repeat("echo x;", 17), "cat /demo.host/docs/.env; " + tool + " --query x", tool + " --query x | grep -i"} {
		if !e.Execute(t.Context(), "a", cmd).IsError {
			t.Fatal(cmd)
		}
	}
	if _, err := os.Stat(counter); !os.IsNotExist(err) {
		t.Fatal("unexpected provider call")
	}
	run(tool + " --query 'a;b' | grep -i RESULTS")
}
