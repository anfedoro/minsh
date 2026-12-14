package shell

import (
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadOnlyCommands(t *testing.T) {
	p, dir, _ := fixture(t)
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0700); err != nil {
		t.Fatal(err)
	}
	for f, s := range map[string]string{"a.TXT": "One\ntwo\nthree\n", "b": "One\n2\nthree\n", "n": "10\n2\n2\n", "sub/a | wc": "One\n", ".show": "x", ".env": "SECRET"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	e, err := Open(p, "scope")
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	run := func(line string) string {
		t.Helper()
		r := e.Execute(t.Context(), "local", line)
		if r.IsError {
			t.Fatalf("%s: %s", line, show(r))
		}
		s := r.Content[0].(*mcp.TextContent).Text
		if strings.Contains(s, "SECRET") {
			t.Fatal("excluded content")
		}
		return s
	}
	const root = "/demo.host/docs"
	const f = root + "/a.TXT"
	for line, want := range map[string]string{
		"head -n 2 " + f: "One\ntwo\n",
		"tail -1 " + f:   "three\n",
		"cat -n " + f:    "     1\tOne\n     2\ttwo\n     3\tthree\n",
		"wc -w " + f:     "3", "wc -l " + f: "3", "wc -c " + f: "14",
		"sed -n '2,3p' " + f:             "two\nthree\n",
		"sed 's/o/O/g' " + f:             "One\ntwO\nthree\n",
		"sed '/two/d' " + f:              "One\nthree\n",
		"cat " + f + " | sed -n 2p":      "two",
		"cat " + root + "/n | sort -nru": "10\n2",
		"cat " + root + "/n | uniq -c":   "1 10\n2 2",
		"cat " + f + " | wc -w":          "3", "cat " + f + " | wc -c": "14",
		"tree -ad -L 1 " + root: root + "/sub/",
		"find " + root + " -iname '*.txt' -type f -size +10c -mtime 0 -maxdepth 1": f,
		"find " + root + " -type d":                          root + "/sub",
		"find " + root + " -name 'a*' -exec grep {} One \\;": f + ":\nOne\n" + root + "/sub/a | wc:\nOne\n",
		"grep -rEin '^TW' " + f:                              f + ":2:two",
		"grep -ic " + f + " one":                             f + ":1",
		"grep -v " + f + " two":                              f + ":1:One\n" + f + ":3:three",
		"grep -l two " + f:                                   f,
		"grep -C1 two " + f:                                  f + ":1:One\n" + f + ":2:two\n" + f + ":3:three",
		"grep -A 1 two " + f:                                 f + ":2:two\n" + f + ":3:three",
		"grep -B 1 two " + f:                                 f + ":1:One\n" + f + ":2:two",
	} {
		if got := run(line); got != want {
			t.Errorf("%s: %q, want %q", line, got, want)
		}
	}
	if !strings.Contains(run("diff "+f+" "+root+"/b"), "-two\n+2\n") {
		t.Error("wrong difference")
	}
	if !strings.Contains(run("ls -lahRt "+root), "sub/a | wc") {
		t.Error("recursive ls")
	}
	ordered := run("ls -lS " + root)
	if strings.Index(ordered, f) < 0 || strings.Index(ordered, f) >= strings.Index(ordered, root+"/b") {
		t.Error("size order")
	}
	if displaySize(2048, true) != "2.0K" {
		t.Fatal("human-readable units")
	}
	for _, line := range []string{
		"sed -i s/x/y/ " + f, "sed 's/a/b/e' " + f, "sed '1e whoami' " + f, "head " + root + "/.env",
		"diff " + f + " /other.host/docs/b", "diff " + f + " " + root + "/.env",
		"find " + root + " -type wrong", "find " + root + " -exec sh {} \\;", "find " + root + " -exec /demo.host/sample.mcp/bin/search {} \\;",
		"find " + root + " --limit 1 -exec cat {} \\;", "find " + root + " -exec cat /demo.host/docs/.env \\;",
		"find " + root + " -exec sed -i {} \\;", "tail " + root + "/../.env",
	} {
		if !e.Execute(t.Context(), "local", line).IsError {
			t.Errorf("accepted %s", line)
		}
	}
	e.volumes["docs"].Permissions = []string{"list"}
	for _, line := range []string{"head " + f, "sed -n 1p " + f, "find " + root + " -exec cat {} \\;"} {
		if !e.Execute(t.Context(), "local", line).IsError {
			t.Errorf("missing read permission %s", line)
		}
	}
}
