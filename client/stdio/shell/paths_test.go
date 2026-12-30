package shell

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestVisiblePaths(t *testing.T) {
	p, dir, _ := fixture(t)
	for name, value := range map[string]string{
		"a/read.md": "alpha", "b/read.md": "bravo", "a/hide.md": "sensitive",
		"a/.dot.md": "dotfile", "a/list.txt": "list-only", "a/other.txt": "other", "a/.env": "secret",
		"a/[a].log": "literal", "private/read.md": "excluded",
	} {
		f := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(f), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	e, err := Open(p, "scope")
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	rules := map[string]string{"docs": "lr", "docs/a/hide.md": "", "docs/a/list.txt": "l"}
	const root = "/demo.host/docs/"
	run := func(line string, wantError bool) *result {
		t.Helper()
		r := e.ExecuteScoped(t.Context(), "owner", line, rules)
		if s := show(r); r.IsError != wantError || strings.Contains(s, "hide.md") || strings.Contains(s, "sensitive") || strings.Contains(s, "list-only") || strings.Contains(s, "excluded") || strings.Contains(s, "secret") {
			t.Fatalf("%s: %s", line, s)
		}
		return r
	}
	for _, line := range []string{"ls -la " + root + "b " + root + "a", "cat " + root + "b/read.md " + root + "a/read.md 2>/dev/null"} {
		got := show(run(line, false))
		if a, b := strings.Index(got, "/a/"), strings.Index(got, "/b/"); a < 0 || b < 0 || b >= a {
			t.Fatal(got)
		}
	}
	r := run("cat "+root+"*/?ead.[m]d 2>/dev/null | wc -l", false)
	if r.Content[0].(*mcp.TextContent).Text != "2" {
		t.Fatal(show(r))
	}
	run("ls -l "+root+"a/read.md "+root+"b/read.md", false)
	for _, op := range []string{"ls -l ", "cat "} {
		got := show(run(op+root+"a/*.md", false))
		if !strings.Contains(got, "read.md") || strings.Contains(got, ".dot.md") {
			t.Fatal(got)
		}
	}
	for _, file := range []string{"'" + root + "a/[a].log'", root + "a/\\[a].log", root + "a/'[a]'*.log"} {
		if !strings.Contains(show(run("cat "+file, false)), "literal") {
			t.Fatal(file)
		}
	}
	for _, line := range []string{"cat " + root + "a/re* " + root + "a/list.txt", "cat " + root + "a/*.txt | wc -l", "cat " + root + "a/.*env", "cat " + root + "a/missing*", "cat " + root + "a/read.md /other.host/a", "cat '" + root + "a/*.md'", "cat " + root + "a/list.txt 2>/dev/null", "ls " + root + "a 2>/tmp/file", "nohup cat " + root + "a/*.md"} {
		run(line, true)
	}
	got := show(run("cat "+root+"a/read.md "+root+"a/list.txt 2>/dev/null", true))
	if !strings.Contains(got, "alpha") || !strings.Contains(got, "access denied") {
		t.Fatal(got)
	}
	rules["docs/a/read.md"] = "l"
	run("cat "+root+"a/*.md", true)
	if run("echo '2>/dev/null'", false).Content[0].(*mcp.TextContent).Text != "2>/dev/null" {
		t.Fatal("quoted suffix stripped")
	}
	if !strings.Contains(show(run("find "+root+"a -name '*.md'", false)), "read.md") {
		t.Fatal("find pattern lost")
	}
}

func TestDiscardSuffix(t *testing.T) {
	for _, pair := range [][2]string{
		{"cat /demo.host/docs/a 2>/dev/null --json", "cat /demo.host/docs/a 2>/dev/null"},
		{"grep /demo.host/docs hit --json 2>/dev/null", "grep /demo.host/docs hit"},
		{"cat /demo.host/docs/a 2>/dev/null | wc -l --json", "cat /demo.host/docs/a 2>/dev/null | wc -l"},
	} {
		if raw, yes := outputMode(pair[0]); !yes || raw != pair[1] {
			t.Fatal(raw)
		}
	}
	for line, hint := range map[string]string{"ls / && ls /": "use ;", "ls / 2>&1": "omit 2>&1"} {
		if _, err := parse(line); err == nil || !strings.Contains(err.Error(), hint) {
			t.Fatal(line, err)
		}
	}
}
