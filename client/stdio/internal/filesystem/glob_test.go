package filesystem

import "testing"

// TestFnmatchCaseMatchesPython314 pins the port against fnmatch.fnmatchcase
// behavior verified live against Python 3.14 stdlib.
func TestFnmatchCaseMatchesPython314(t *testing.T) {
	cases := []struct {
		pattern string
		name    string
		want    bool
	}{
		// Reversed ranges are impossible, never a match.
		{"[c-a]", "c", false},
		{"[c-a]", "b", false},
		{"[c-a]", "d", false},
		// Negated classes.
		{"[!abc]", "a", false},
		{"[!abc]", "d", true},
		// ? matches exactly one character.
		{"a?c", "abc", true},
		{"a?c", "ac", false},
		{"a?c", "abbc", false},
		// Consecutive stars collapse to one.
		{"a**c", "ac", true},
		{"a**c", "abbc", true},
		// An unclosed bracket is a literal "[" (Python 3.14 behavior).
		{"[unclosed", "x", false},
		{"[unclosed", "u", false},
		// Range combined with surrounding literals.
		{"[a-z]-file", "b-file", true},
		// POSIX-style class syntax is not special: literal set + trailing "]".
		{"[[:alpha:]]", "a", false},
	}
	for _, tc := range cases {
		if got := fnmatchCase(tc.name, tc.pattern); got != tc.want {
			t.Errorf("fnmatchCase(%q, %q) = %v, want %v", tc.name, tc.pattern, got, tc.want)
		}
	}
}

// TestCompileGlobImpossibleFlags checks conservative non-matching for
// patterns RE2 cannot express.
func TestCompileGlobImpossibleFlags(t *testing.T) {
	for _, pat := range []string{"[c-a]"} {
		if _, impossible := compileGlob(pat); !impossible {
			t.Errorf("compileGlob(%q): expected impossible flag", pat)
		}
	}
}
