package shell

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestGrepCompatibilityAndAccess(t *testing.T) {
	p, dir, _ := fixture(t)
	for name, value := range map[string]string{
		"a/first.md": "one\nHIT alpha", "a/not.txt": "hit unwanted", "a/third.md": "hit charlie",
		"a/private.md": "hit SECRET", "a/.hidden.md": "hit SECRET", "b/read.md": "hit bravo",
		"b/list.md": "hit SECRET", "private/hidden.md": "hit SECRET", "a/[a].log": "--json",
		"b/utf.txt": "oké!",
	} {
		f := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(f), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(dir, "a/private.md"), filepath.Join(dir, "a/link.log")); err != nil {
		t.Log("symlink unavailable", err)
	}
	e, err := Open(p, "scope")
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	rules := map[string]string{"docs": "lrs", "docs/a/private.md": "", "docs/b/list.md": "lr"}
	const root = "/demo.host/docs/"
	run := func(line string, wantError bool) *result {
		t.Helper()
		r := e.ExecuteScoped(t.Context(), "owner", line, rules)
		if got := show(r); r.IsError != wantError || strings.Contains(got, "SECRET") || strings.Contains(got, "private.md") {
			t.Fatalf("%s: %s", line, got)
		}
		return r
	}
	for cmd, want := range map[string]string{
		"grep -Rih hit " + root + "a":                                                     "HIT alpha\nhit unwanted\nhit charlie",
		"grep -Rihn hit " + root + "a --include='*.md'":                                   "2:HIT alpha\n1:hit charlie",
		"grep --include '*.md' -Rih hit " + root + "a":                                    "HIT alpha\nhit charlie",
		"grep -hin hit " + root + "b/r*.md " + root + "a/*.md":                            "1:hit bravo\n2:HIT alpha\n1:hit charlie",
		"grep -rin -E 'hit|missing' " + root + "b/read.md " + root + "a/first.md | wc -l": "2",
		"grep " + root + "a/first.md -i hit":                                              root + "a/first.md:2:HIT alpha",
		"grep -h '" + root + "a/[a].log' '--json'":                                        "--json",
		"grep -h " + root + "*/read.md hit":                                               "hit bravo",
		"grep -hc hit " + root + "b/read.md":                                              "1",
		"grep -h ok " + root + "b/utf.txt | head -c 3":                                    "ok",
		"head -c 4 " + root + "b/utf.txt":                                                 "oké",
	} {
		if got := run(cmd, false).Content[0].(*mcp.TextContent).Text; got != want {
			t.Fatalf("%s: got %q, want %q", cmd, got, want)
		}
	}
	for _, line := range []string{
		"grep -R hit " + root + "a/link.log",
		"grep hit " + root + "a | head -c -1", "head -c 1048577 " + root + "b/utf.txt",
		"grep -R hit " + root + "a/first.md " + root + "b/list.md",
		"grep hit " + root + "b/*.md", "grep hit " + root + "a/*.md /other.host/docs",
		"grep hit /other.host/docs/*.md", "grep hit '" + root + "a/*.md'",
		"grep hit " + root + "a/first.md " + root + "private/hidden.md",
		"grep hit " + root + "a/*.md --cursor nope", "nohup grep hit " + root + "a/*.md",
		"grep -R hit " + root + "a --include='['", "grep hit " + root + "a --include=../*",
	} {
		run(line, true)
	}
	cmd := "grep -i hit " + root + "a --include=*.md --limit 1"
	data := run(cmd, false).StructuredContent.(object)
	token := data["next_cursor"].(string)
	run(strings.Replace(cmd, "*.md", "*.txt", 1)+" --cursor "+token, true)
	if got := show(run(cmd+" --cursor "+token, false)); !strings.Contains(got, "charlie") {
		t.Fatal(got)
	}
	data = run("grep -i hit "+root+"a/*.md --limit 1", false).StructuredContent.(object)
	if data["next_cursor"] != nil || data["truncated"] != true || len(data["entries"].([]any)) != 1 {
		t.Fatal("expected a shared limit without a misleading cursor", data)
	}
	for _, suffix := range []string{" --json | head -1", " --json; ls /", " --json;", " --json 2>/dev/null | head -c 1024"} {
		r := run("grep "+root+"b/read.md hit"+suffix, false)
		if !json.Valid([]byte(r.Content[0].(*mcp.TextContent).Text)) {
			t.Fatal("missing JSON result", show(r))
		}
	}
	for line, code := range map[string]string{
		"grep -E " + root + "a '['":                                    "regexp",
		"ls " + root + "a | grep -Z hit":                               "grep_filter",
		"grep -i hit " + root + "a/*.md --limit 1 | wc -l":             "incomplete_search",
		"grep -i hit " + root + "a/*.md --limit 1 --json | head -c 10": "incomplete_search",
	} {
		if issue := IssueCode(run(line, true)); issue != code {
			t.Fatalf("%s: got issue %q, want %q", line, issue, code)
		}
	}
	rules["docs/a/first.md"] = "ls"
	run("grep -i hit "+root+"a/*.md", true)
}

func TestSearchPagesAndParallelOrder(t *testing.T) {
	p, dir, _ := fixture(t)
	for _, sub := range []string{"a", "b", "private"} {
		if err := os.Mkdir(filepath.Join(dir, sub), 0700); err != nil {
			t.Fatal(err)
		}
		for i := range 7 {
			data := strings.Repeat("x\n", 120000) + "hit hit\r\nmiss\nhit"
			if err := os.WriteFile(filepath.Join(dir, sub, fmt.Sprintf("file%d", i)), []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	e, err := Open(p, "scope")
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	run := func(line string) *result {
		t.Helper()
		r := e.Execute(t.Context(), "a", line)
		if r.IsError {
			t.Fatal(line, show(r))
		}
		return r
	}
	for _, line := range []string{
		"find /demo.host/docs -name 'file*'", "grep /demo.host/docs hit", "grep /demo.host/docs/a/file0 hit",
		"grep -E /demo.host/docs 'hit( hit)?$'",
	} {
		e.searchWorkers = make(chan struct{})
		serial := run(line)
		e.searchWorkers = make(chan struct{}, 3)
		parallel := run(line)
		if show(serial) != show(parallel) || strings.Contains(show(parallel), "private") {
			t.Fatal("different visibility or order")
		}
		expect := parallel.Content[0].(*mcp.TextContent).Text
		if strings.HasPrefix(line, "grep") && (!strings.Contains(expect, ":120001:hit hit") || !strings.Contains(expect, ":120003:hit")) {
			t.Fatal("late hits missed", expect)
		}
		if strings.HasPrefix(line, "find") && len(strings.Split(expect, "\n")) != 14 {
			t.Fatal(expect)
		}
		var all []string
		cmd := line + " --limit 1"
		next := cmd
		for i := 0; i < 32; i++ {
			r := run(next)
			all = append(all, r.Content[0].(*mcp.TextContent).Text)
			page := r.StructuredContent.(object)
			if page["truncated"] == false {
				if !e.Execute(t.Context(), "a", next+" | wc -l").IsError {
					t.Fatal("counted tail as entire result")
				}
				break
			}
			if page["reason"] != "result_limit" {
				t.Fatal(show(r))
			}
			next = cmd + " --cursor " + page["next_cursor"].(string)
			if i == 0 {
				if !e.Execute(t.Context(), "b", next).IsError || !e.Execute(t.Context(), "a", next+"x").IsError || !e.Execute(t.Context(), "a", strings.Replace(next, "--limit 1", "--limit 2", 1)).IsError {
					t.Fatal("cursor scope")
				}
			}
		}
		if strings.Join(all, "\n") != expect {
			t.Fatal("pagination lost or duplicated matches", line)
		}
	}
	for cmd, want := range map[string]string{
		"find /demo.host/docs -name 'file*' | grep 'file0' | wc -l": "2",
		"find /demo.host/docs -name 'file*' | grep 'hit' | wc -l":   "0",
		"grep /demo.host/docs hit | wc -l":                          "28",
	} {
		if got := run(cmd).Content[0].(*mcp.TextContent).Text; got != want {
			t.Fatal(cmd, got, want)
		}
	}
	const file = "grep /demo.host/docs/a/file0 hit --limit 1"
	token := run(file).StructuredContent.(object)["next_cursor"].(string)
	if !e.Execute(t.Context(), "a", strings.Replace(file, "grep ", "grep -E ", 1)+" --cursor "+token).IsError {
		t.Fatal("resumed literal search in regex mode")
	}
	if err := os.WriteFile(filepath.Join(dir, "a", "file0"), []byte("hit\nhit"), 0600); err != nil {
		t.Fatal(err)
	}
	if !e.Execute(t.Context(), "a", file+" --cursor "+token).IsError {
		t.Fatal("changed file resumed")
	}
	const find = "find /demo.host/docs --limit 1"
	token = run(find).StructuredContent.(object)["next_cursor"].(string)
	if err := os.Mkdir(filepath.Join(dir, "added"), 0700); err != nil {
		t.Fatal(err)
	}
	if !e.Execute(t.Context(), "a", find+" --cursor "+token).IsError {
		t.Fatal("changed listing resumed")
	}
}

func TestGrepCoverage(t *testing.T) {
	p, dir, _ := fixture(t)
	for _, sub := range []string{"private", "notes"} {
		if err := os.Mkdir(filepath.Join(dir, sub), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for name, content := range map[string]string{
		"a.txt": "one\none", "b.txt": "absent", "notes/c.txt": "one",
		"book.PDF": "one", "notes/photo.jpg": "one", "pic.png": "one",
		"private/hidden.png": "one", "private/hidden.txt": "one", ".hidden.pdf": "one",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	e, err := Open(p, "scope")
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	run := func(line string) object {
		t.Helper()
		r := e.Execute(t.Context(), "a", line)
		if r.IsError {
			t.Fatal(line, show(r))
		}
		return r.StructuredContent.(object)
	}
	for _, cmd := range []string{"grep /demo.host/docs one", "grep -E /demo.host/docs '^one$'"} {
		page := run(cmd)
		media := page["skipped_media"].(map[string]int)
		if page["text_objects"] != 3 || page["scanned"].(int) <= 3 || media["pdf"] != 1 || media["image"] != 2 ||
			page["truncated"] != false || len(page["entries"].([]any)) != 3 {
			t.Fatal(page)
		}
		short := run(cmd + " --limit 1")
		if short["text_objects"] != 1 || short["skipped_media"] != nil || short["truncated"] != true {
			t.Fatal("counted past first page", short)
		}
		next := run(cmd + " --limit 1 --cursor " + short["next_cursor"].(string))
		if next["text_objects"] != 3 || next["continued"] != true {
			t.Fatal(next)
		}
	}
	if page := run("grep /demo.host/docs/a.txt nobody"); page["text_objects"] != 1 || page["skipped_media"] != nil {
		t.Fatal("no-hit search", page)
	}
	if page := run("grep /demo.host/sample.mcp/bin Lookup"); page["text_objects"] != 1 || page["skipped_media"] != nil {
		t.Fatal("tool descriptions", page)
	}
	if page := run("find /demo.host/docs -name '*.txt'"); page["text_objects"] != nil || page["skipped_media"] != nil {
		t.Fatal("unexpected grep metadata", page)
	}
	if r := e.Execute(t.Context(), "a", "grep /demo.host/docs one | wc -l"); r.IsError || r.Content[0].(*mcp.TextContent).Text != "3" {
		t.Fatal("diagnostics changed pipeline data", show(r))
	}
}

func TestGrepModes(t *testing.T) {
	p, dir, counter := fixture(t)
	const input = "func (e *Engine) Execute()\r\nnohup\nbackground\nnohup|background\n\nТекст\n"
	if err := os.WriteFile(filepath.Join(dir, "code"), []byte(input), 0600); err != nil {
		t.Fatal(err)
	}
	e, err := Open(p, "scope")
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	const file = "/demo.host/docs/code"
	for cmd, want := range map[string]string{
		"grep " + file + " 'nohup|background'":                                    file + ":4:nohup|background",
		"grep -E " + file + " 'nohup|background' | wc -l":                         "3",
		"grep -E " + file + " 'func.*Execute'":                                    file + ":1:func (e *Engine) Execute()",
		"grep -E " + file + " '^func \\(e \\*Engine\\) Execute\\(\\)$' | wc -l":   "1",
		"grep -E " + file + " '^$'":                                               file + ":5:",
		"grep -E " + file + " '^' | wc -l":                                        "6",
		"grep -E " + file + " '(?i)^текст$' | wc -l":                              "1",
		"grep -E " + file + " '(?s)nohup.*Текст' | wc -l":                         "0",
		"grep -E " + file + " 'absent.*' | wc -l":                                 "0",
		"cat " + file + " | grep 'nohup|background' | wc -l":                      "1",
		"cat " + file + " | grep -E '^(nohup|background)$' | wc -l":               "2",
		"echo '{\"pattern\":\"^nohup$\"}' | grep -E " + file:                      file + ":2:nohup",
		"grep -E /demo.host/sample.mcp/bin '^(search|forbidden) Lookup$' | wc -l": "1",
	} {
		r := e.Execute(t.Context(), "a", cmd)
		if r.IsError || r.Content[0].(*mcp.TextContent).Text != want {
			t.Errorf("%s: got %s, want %s", cmd, show(r), want)
		}
	}
	for _, pattern := range []string{"private-value[", "(?=x)", strings.Repeat("x", 257), "a{900}"} {
		for _, prefix := range []string{"nohup grep -E " + file + " ", "nohup /demo.host/sample.mcp/bin/search --query test | grep -E "} {
			r := e.Execute(t.Context(), "a", prefix+"'"+pattern+"'")
			if !r.IsError || !strings.Contains(show(r), "grep -E") || strings.Contains(show(r), "private-value") {
				t.Fatal(show(r))
			}
		}
	}
	if _, err := os.Stat(counter); !os.IsNotExist(err) || len(e.jobs.records) != 0 {
		t.Fatal("unexpected downstream call or job")
	}
	r := e.Execute(t.Context(), "a", "nohup grep -E "+file+" 'nohup|background' | grep -E ':2:|:3:' | wc -l")
	if r.IsError {
		t.Fatal(show(r))
	}
	resultPath := r.StructuredContent.(object)["path"].(string) + "/result"
	for range 100 {
		r = e.Execute(t.Context(), "a", "cat "+resultPath)
		if !r.IsError {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if r.IsError || r.Content[0].(*mcp.TextContent).Text != "2" || !e.Execute(t.Context(), "b", "cat "+resultPath).IsError {
		t.Fatal("wrong background result or owner", show(r))
	}
}

func TestSearchBinaryAndLinkFiltering(t *testing.T) {
	p, dir, _ := fixture(t)
	for name, value := range map[string]string{"a": "hit", "b": "hit\x00", "c": "hit\xff", "d": "%PDF-hit", "e": "hit", "f": "hit", ".env": "hit", "g": "hit", "h": "hit"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(dir, ".env"), filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(dir, ".env"), filepath.Join(dir, "hard")); err != nil {
		t.Fatal(err)
	}
	e, err := Open(p, "scope")
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	e.searchWorkers = make(chan struct{}, 3)
	for _, line := range []string{"grep /demo.host/docs hit", "grep -E /demo.host/docs '^hi.'"} {
		r := e.Execute(t.Context(), "a", line)
		if r.IsError {
			t.Fatal(show(r))
		}
		d := r.StructuredContent.(object)
		if len(d["entries"].([]any)) != 5 || d["text_objects"] != 5 || d["reason"] != "unreadable_entries" || d["truncated"] != true {
			t.Fatal(show(r))
		}
		if !e.Execute(t.Context(), "a", line+" | wc -l").IsError {
			t.Fatal("counted incomplete input")
		}
	}
}
