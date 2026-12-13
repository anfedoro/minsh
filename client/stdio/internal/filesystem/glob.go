package filesystem

import (
	"regexp"
	"runtime"
	"strings"
	"sync"
)

// fnmatch port: this package mirrors Python 3.14 fnmatch.translate behavior
// (shell PATTERN -> regex) with RE2-compatible output. Differences that are
// invisible to boolean full-string matching:
//   - Python's atomic groups (?>.*?X) are emitted as plain .*?X; RE2 is
//     non-backtracking, so boolean match results are identical.
//   - Python's (?s) dotall mode is emitted as the class [\\s\\S].
//   - Python's "never match" placeholder for empty character classes is
//     represented by an explicit impossible flag instead of (?!).
//   - Set-operation escaping (&&, ~~ and || inside classes) is unnecessary in
//     RE2, where these characters are already literals inside classes.

var (
	globCacheMu sync.Mutex
	globCache   = make(map[string]compiledGlob)
)

type compiledGlob struct {
	re         *regexp.Regexp
	impossible bool
}

// fnmatchCase reports whether name matches the shell-style pattern pat with
// case-sensitive comparison.
func fnmatchCase(name, pat string) bool {
	re, impossible := compileGlob(pat)
	if impossible {
		return false
	}
	return re.MatchString(name)
}

// fnmatch reports whether name matches pat with the platform normcase
// convention: case-sensitive on POSIX, case-insensitive on Windows.
func fnmatch(name, pat string) bool {
	if runtime.GOOS == "windows" {
		name = strings.ToLower(name)
		pat = strings.ToLower(pat)
	}
	return fnmatchCase(name, pat)
}

func compileGlob(pat string) (*regexp.Regexp, bool) {
	globCacheMu.Lock()
	defer globCacheMu.Unlock()
	if cached, ok := globCache[pat]; ok {
		return cached.re, cached.impossible
	}
	re, impossible := translateGlob(pat)
	compiled := compiledGlob{impossible: impossible}
	if impossible || re == nil {
		// Keep a harmless never-matching pattern for the impossible case.
		compiled.re = regexp.MustCompile("^$")
	} else {
		compiled.re = re
	}
	globCache[pat] = compiled
	return compiled.re, compiled.impossible
}

// translateGlob mirrors Python 3.14 fnmatch.translate and returns a
// full-match regex (anchored, dotall) plus an impossible flag for patterns
// that can never match (empty character classes).
func translateGlob(pat string) (*regexp.Regexp, bool) {
	star := "\x00" // sentinel for the STAR token
	var parts []string
	impossible := false
	i, n := 0, len(pat)
	for i < n {
		c := pat[i]
		i++
		switch {
		case c == '*':
			if len(parts) == 0 || parts[len(parts)-1] != star {
				parts = append(parts, star)
			}
		case c == '?':
			parts = append(parts, "[\\s\\S]")
		case c == '[':
			j := i
			if j < n && pat[j] == '!' {
				j++
			}
			if j < n && pat[j] == ']' {
				j++
			}
			for j < n && pat[j] != ']' {
				j++
			}
			if j >= n {
				parts = append(parts, "\\[")
			} else {
				stuff := pat[i:j]
				if !strings.Contains(stuff, "-") {
					stuff = strings.ReplaceAll(stuff, `\`, `\\`)
				} else {
					chunks := []string{}
					k := i + 1
					if pat[i] == '!' {
						k = i + 2
					}
					for {
						k = indexRune(pat, '-', k, j)
						if k < 0 {
							break
						}
						chunks = append(chunks, pat[i:k])
						i = k + 1
						k = k + 3
					}
					chunk := pat[i:j]
					if chunk != "" {
						chunks = append(chunks, chunk)
					} else {
						chunks[len(chunks)-1] += "-"
					}
					// Remove empty ranges -- invalid in RE.
					for k := len(chunks) - 1; k > 0; k-- {
						if chunks[k-1][len(chunks[k-1])-1] > chunks[k][0] {
							chunks[k-1] = chunks[k-1][:len(chunks[k-1])-1] + chunks[k][1:]
							chunks = append(chunks[:k], chunks[k+1:]...)
						}
					}
					escaped := make([]string, 0, len(chunks))
					for _, s := range chunks {
						escaped = append(escaped, strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), "-", `\-`))
					}
					stuff = strings.Join(escaped, "-")
				}
				i = j + 1
				switch {
				case stuff == "":
					// Empty range: never match.
					impossible = true
					parts = append(parts, "")
				case stuff == "!":
					// Negated empty range: match any character.
					parts = append(parts, "[\\s\\S]")
				default:
					if stuff[0] == '!' {
						stuff = "^" + stuff[1:]
					} else if stuff[0] == '^' || stuff[0] == '[' {
						stuff = "\\" + stuff
					}
					parts = append(parts, "["+stuff+"]")
				}
			}
		default:
			parts = append(parts, escapeCharGlob(string(c)))
		}
	}

	joined := joinTranslatedParts(parts, star)
	if impossible {
		return nil, true
	}
	re, err := regexp.Compile("(?s:" + joined + ")\\z")
	if err != nil {
		// A pattern that cannot be compiled by RE2 must not silently match;
		// treat it as impossible to stay conservative.
		return nil, true
	}
	return re, false
}

// joinTranslatedParts mirrors Python fnmatch._join_translated_parts.
func joinTranslatedParts(parts []string, star string) string {
	var res []string
	i, n := 0, len(parts)
	for i < n && parts[i] != star {
		res = append(res, parts[i])
		i++
	}
	for i < n {
		if parts[i] != star {
			res = append(res, parts[i])
			i++
			continue
		}
		i++
		if i == n {
			res = append(res, "[\\s\\S]*")
			break
		}
		var fixed []string
		for i < n && parts[i] != star {
			fixed = append(fixed, parts[i])
			i++
		}
		fixedStr := strings.Join(fixed, "")
		if i == n {
			res = append(res, "[\\s\\S]*", fixedStr)
		} else {
			res = append(res, "[\\s\\S]*?"+fixedStr)
		}
	}
	return strings.Join(res, "")
}

// indexRune is strings.IndexRune bounded to [start, end).
func indexRune(s string, r rune, start, end int) int {
	if start >= end {
		return -1
	}
	idx := strings.IndexRune(s[start:end], r)
	if idx < 0 {
		return -1
	}
	return start + idx
}

// escapeCharGlob mirrors Python re.escape (3.7+): only characters that can
// have special meaning in a regular expression are escaped.
func escapeCharGlob(c string) string {
	if c == "(" || c == ")" || c == "[" || c == "]" || c == "{" || c == "}" ||
		c == "*" || c == "?" || c == "+" || c == "-" || c == "|" || c == "^" ||
		c == "$" || c == `\` || c == "." || c == "&" || c == "~" || c == "#" ||
		c == " " || c == "\t" || c == "\n" || c == "\r" || c == "\v" || c == "\f" {
		return "\\" + c
	}
	return c
}
