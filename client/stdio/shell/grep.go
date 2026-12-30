package shell

import (
	"errors"
	"path"
	"strings"
)

const grepFlags = "ErRnivclh"

var invalidInclude = errors.New("use one --include='*.md' filename glob (up to 256 bytes)")

func (c *command) grepInclude(arg string, rest []string) ([]string, error) {
	pattern, inline := strings.CutPrefix(arg, "--include=")
	if !inline {
		if len(rest) == 0 {
			return nil, errors.New("expected a filename glob after --include")
		}
		pattern, rest = rest[0], rest[1:]
	}
	_, err := path.Match(pattern, "")
	if c.include != "" || pattern == "" || len(pattern) > 256 || strings.Contains(pattern, "/") || err != nil {
		return nil, invalidInclude
	}
	c.include = pattern
	return rest, nil
}

func (c command) includes(name string) bool {
	if c.include == "" {
		return true
	}
	match, _ := path.Match(c.include, name)
	return match
}

// Keep the lexer's original path indices. A regexp or an include pattern
// must never expand as a path, even if it contains unquoted wildcards.
func (c *command) grepArguments(a []string, patterns map[[2]int]string, stage, first int) error {
	msg, _, _ := strings.Cut(topics["grep"], "\n")
	usage := errors.New(msg)
	var paths, args []string
	if strings.HasPrefix(a[0], "/") {
		paths, args = a[:1], a[1:]
		// Only PATH -i PATTERN is unambiguous. PATH '-i' remains a literal.
		if len(args) == 2 && strings.HasPrefix(args[0], "-") && !strings.HasPrefix(args[1], "-") && !strings.HasPrefix(args[1], "/") {
			if !c.addFlags(args[0], grepFlags) {
				return usage
			}
			args = args[1:]
		}
	} else {
		n := 1
		for n < len(a) && strings.HasPrefix(a[n], "/") {
			n++
		}
		if n == 1 {
			return usage
		}
		paths, args = a[1:n], append([]string{a[0]}, a[n:]...)
		first++
	}
	if strings.Contains(c.flags, "c") && strings.Contains(c.flags, "l") {
		return usage
	}
	c.regex = strings.Contains(c.flags, "E")
	if err := c.setPath(paths[0]); err != nil {
		return err
	}
	if err := c.pathArguments(paths, patterns, stage, first); err != nil {
		return err
	}
	if len(args) == 0 {
		if c.input == nil {
			return usage
		}
		return nil
	}
	c.args = []string{args[0]}
	for args = args[1:]; len(args) > 0; {
		switch arg := args[0]; {
		case arg == "--include" || strings.HasPrefix(arg, "--include="):
			var err error
			args, err = c.grepInclude(arg, args[1:])
			if err != nil {
				return err
			}
		case len(args) >= 2 && (arg == "--limit" || arg == "-limit" || arg == "--cursor" || arg == "-cursor" || arg == "--depth" || arg == "-depth"):
			c.args = append(c.args, args[:2]...)
			args = args[2:]
		default:
			return usage
		}
	}
	return nil
}
