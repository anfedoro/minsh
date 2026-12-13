package model

import (
	"path"
	"strings"
)

// Excluded reports whether a path or any of its ancestors is hidden.
// Glob matching is component-based. ** consumes zero or more components.
// An excluded prefix hides the entire subtree even for direct lookups.
func (v Mount) Excluded(rel string) bool {
	if rel == "." {
		return false
	}
	parts := strings.Split(strings.ToLower(rel), "/")
	for _, pattern := range v.Exclude {
		seg := strings.Split(strings.ToLower(pattern), "/")
		if _, hidden := matchPrefix(seg, parts); hidden {
			return true
		}
	}
	return false
}

// ChildExclusions applies the same path rules to direct children of dir.
// Compute the reachable pattern positions once for all entries in a listing.
func (v Mount) ChildExclusions(dir string) func(string) bool {
	var parts []string
	if dir != "." {
		parts = strings.Split(strings.ToLower(dir), "/")
	}
	var globs []string
	for _, pattern := range v.Exclude {
		seg := strings.Split(strings.ToLower(pattern), "/")
		reach, hidden := matchPrefix(seg, parts)
		if hidden || reach[len(seg)] {
			return func(string) bool { return true }
		}
		// Only a reachable last component followed by zero or more ** can
		// finish a rule after consuming one more name.
		last := len(seg) - 1
		for last > 0 && seg[last] == "**" {
			last--
		}
		if reach[last] {
			globs = append(globs, seg[last])
		}
	}
	return func(name string) bool {
		name = strings.ToLower(name)
		for _, glob := range globs {
			if ok, _ := path.Match(glob, name); ok {
				return true
			}
		}
		return false
	}
}

func matchPrefix(seg, parts []string) ([]bool, bool) {
	// reach[i] means the first i pattern components match the path so far.
	reach := make([]bool, len(seg)+1)
	reach[0] = true
	for i, x := range seg {
		reach[i+1] = reach[i] && x == "**"
	}
	for _, part := range parts {
		prev := reach[0]
		reach[0] = false
		for i, x := range seg {
			old := reach[i+1]
			if x == "**" {
				// Match no component or extend an existing recursive match.
				reach[i+1] = reach[i] || old
			} else {
				ok, _ := path.Match(x, part)
				reach[i+1] = prev && ok
			}
			prev = old
		}
		if reach[len(seg)] {
			return reach, true
		}
	}
	return reach, false
}
