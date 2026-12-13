package model

import "testing"

func TestExcludedRecursivePatterns(t *testing.T) {
	m := Mount{Exclude: []string{"**/.env", "**/*.key", "work/**/private/**", "*/only", "a/**/b/**/c", "one/**/**/two"}}
	for _, name := range []string{
		".env", "dir/.env", "dir/deep/.ENV", "a/b/c/d/E.key",
		"work/private", "work/a/b/c/private/file", "file/only/child",
		"a/b/c", "a/p/q/b/r/s/c", "one/a/b/two", "one/two",
	} {
		if !m.Excluded(name) {
			t.Errorf("expected %q to be excluded", name)
		}
	}
	for _, name := range []string{".", "dir/deep/.env-sample", "work/private-other", "other/work/private", "one/a/b", "one/a/only", "a/c"} {
		if m.Excluded(name) {
			t.Errorf("unexpected exclusion of %q", name)
		}
	}
}

func TestChildExclusionsMatchDirectLookups(t *testing.T) {
	for _, rule := range []string{"**", "**/**", "**/*.pem", "**/.env", "a", "**/a/**", "a/**/b/**/c", "a/**/**/b", "a/**", "*/b", "a/**/*/*.go", "*/a/**/b/**", "x??", "[a-b]*", "**/ü/*", "*/a/**/z*"} {
		m := Mount{Exclude: []string{rule}}
		for _, dir := range []string{".", "a", "x", "A/b", "x/y/a", "a/b/c", "a/x/b", "a/b/z", "a/b/c/d", "a/ü", "one/a/b/foo"} {
			child := m.ChildExclusions(dir)
			for _, name := range []string{"a", "A", "b", "C", "abc", "z", "a.go", "file.pem", ".env", "Ü", "Xyz"} {
				rel := name
				if dir != "." {
					rel = dir + "/" + name
				}
				if child(name) != m.Excluded(rel) {
					t.Errorf("different decision: %q %q", rule, rel)
				}
			}
		}
	}
}
