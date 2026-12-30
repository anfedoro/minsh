package shell

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"minsh/client/stdio/internal/filesystem"
	"path"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// A transform consumes validated local text only. No shell, tool calls,
// script files or external commands are part of this grammar.
type transform func(context.Context, []byte) (string, error)

func textTransform(args []string) (transform, error) {
	if len(args) == 0 {
		return nil, syntax
	}
	switch args[0] {
	case "wc":
		if len(args) != 2 || !validFilter(args) {
			return nil, syntax
		}
		return func(_ context.Context, b []byte) (string, error) {
			n := len(b)
			if args[1] == "-l" {
				n = bytes.Count(b, []byte{'\n'})
			}
			if args[1] == "-w" {
				n = 0
				for range bytes.FieldsSeq(b) {
					n++
				}
			}
			return strconv.Itoa(n), nil
		}, nil
	case "head", "tail":
		if args[0] == "head" && len(args) == 3 && args[1] == "-c" {
			n, err := strconv.ParseUint(args[2], 10, 32)
			if err != nil || n > maxText {
				return nil, errors.New("use head -c BYTES with 0..1048576 bytes of text")
			}
			return func(_ context.Context, b []byte) (string, error) {
				end := min(len(b), int(n))
				for end > 0 && end < len(b) && !utf8.RuneStart(b[end]) {
					end--
				}
				return string(b[:end]), nil
			}, nil
		}
		n, ok := lineCount(args)
		if !ok {
			return nil, syntax
		}
		return func(_ context.Context, b []byte) (string, error) {
			if args[0] == "head" {
				end, nLeft := 0, n
				for line := range bytes.Lines(b) {
					end += len(line)
					nLeft--
					if nLeft == 0 {
						break
					}
				}
				b = b[:end]
			} else {
				i := len(bytes.TrimSuffix(b, []byte{'\n'}))
				for range n {
					i = bytes.LastIndexByte(b[:i], '\n')
					if i < 0 {
						break
					}
				}
				b = b[i+1:]
			}
			if len(b) > maxText {
				return "", limit
			}
			return string(b), nil
		}, nil
	}
	var match *regexp.Regexp
	var first, last int
	var replacement string
	var global bool
	mode := ""
	switch {
	case args[0] == "cat" && len(args) == 1:
		mode = "all"
	case args[0] == "cat" && len(args) == 2 && args[1] == "-n":
		mode = "number"
	case args[0] == "grep" && len(args) == 2 && args[1] != "":
		mode = "grep"
	case args[0] == "sed":
		if len(args) == 3 && args[1] == "-n" && strings.HasSuffix(args[2], "p") {
			lo, hi, both := strings.Cut(strings.TrimSuffix(args[2], "p"), ",")
			if !both {
				hi = lo
			}
			var e1, e2 error
			first, e1 = number(lo)
			last, e2 = number(hi)
			if e1 != nil || e2 != nil || first < 1 || last < first {
				return nil, syntax
			}
			mode = "range"
		} else if len(args) == 2 {
			parts := strings.Split(args[1], "/")
			switch {
			case len(parts) == 3 && parts[0] == "" && parts[2] == "d":
				mode = "delete"
			case len(parts) == 4 && parts[0] == "s" && (parts[3] == "" || parts[3] == "g"):
				mode = "replace"
				replacement = parts[2]
				global = parts[3] == "g"
				if len(replacement) > 256 || strings.ContainsAny(replacement, "\\&") {
					return nil, syntax
				}
			default:
				return nil, syntax
			}
			var err error
			match, err = grepExpression(parts[1])
			if err != nil {
				return nil, err
			}
		} else {
			return nil, syntax
		}
	default:
		return nil, syntax
	}
	return func(ctx context.Context, b []byte) (string, error) {
		var out strings.Builder
		num := 0
		for raw := range bytes.Lines(b) {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			num++
			line := bytes.TrimSuffix(bytes.TrimSuffix(raw, []byte{'\n'}), []byte{'\r'})
			switch mode {
			case "range":
				if num < first {
					continue
				}
			case "number":
				fmt.Fprintf(&out, "%6d\t", num)
			case "grep":
				if !bytes.Contains(line, []byte(args[1])) {
					continue
				}
			case "delete":
				if match.Match(line) {
					continue
				}
			case "replace":
				if len(line) > maxText {
					return "", limit
				}
				count := 1
				if global {
					count = maxRows + 1
				}
				indexes := match.FindAllIndex(line, count)
				if len(indexes) > maxRows {
					return "", limit
				}
				prev := 0
				for _, v := range indexes {
					if out.Len()+v[0]-prev+len(replacement) > maxText {
						return "", limit
					}
					out.Write(line[prev:v[0]])
					out.WriteString(replacement)
					prev = v[1]
				}
				raw = raw[prev:]
			}
			if out.Len()+len(raw) > maxText {
				return "", limit
			}
			out.Write(raw)
			if mode == "range" && num == last {
				break
			}
		}
		return out.String(), nil
	}, nil
}

func (e *Engine) readText(ctx context.Context, scan *filesystem.TextScanner, target string, search bool) ([]byte, error) {
	parts := strings.Split(strings.TrimPrefix(target, "/"), "/")
	if !strings.HasPrefix(target, "/") || path.Clean(target) != target || strings.Contains(target, "\\") || len(parts) < 3 || len(parts) > 128 || parts[0] != e.host || mediaKind(target) != "read" || !e.current() {
		return nil, unavailable
	}
	v := e.volumes[parts[1]]
	if v == nil || v.fs == nil || !v.can("read", relative(parts)) || search && !v.can("search", relative(parts)) || !v.exact(ctx, relative(parts)) || v.Excluded(relative(parts)) {
		return nil, unavailable
	}
	r := scan.Scan(ctx, v.fs, []string{relative(parts)}, nil, e.searchWorkers)[0]
	if errors.Is(r.Err, filesystem.ErrSearchBudget) {
		return nil, limit
	}
	if r.Err != nil {
		return nil, unavailable
	}
	return r.Data, nil
}

func (e *Engine) prepareReader(c command) (operation, error) {
	if len(c.args) != 0 || len(c.parts) < 3 {
		return nil, syntax
	}
	v := e.volumes[c.parts[1]]
	if v == nil || v.fs == nil || !v.can("read", relative(c.parts)) || v.Excluded(relative(c.parts)) || mediaKind(c.target) != "read" {
		return nil, unavailable
	}
	if c.op == "diff" {
		if c.background {
			return nil, syntax
		}
		return func(ctx context.Context) (*result, error) {
			var scan filesystem.TextScanner
			a, err := e.readText(ctx, &scan, c.target, false)
			if err != nil {
				return nil, err
			}
			if len(a) > maxText {
				return nil, limit
			}
			a = bytes.Clone(a)
			b, err := e.readText(ctx, &scan, c.reader[1], false)
			if err != nil {
				return nil, err
			}
			if len(b) > maxText {
				return nil, limit
			}
			return compareText(c.target, c.reader[1], a, b)
		}, nil
	}
	f, err := textTransform(c.reader)
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context) (*result, error) {
		b, err := e.readText(ctx, new(filesystem.TextScanner), c.target, false)
		if err != nil {
			return nil, err
		}
		s, err := f(ctx, b)
		if err != nil {
			return nil, err
		}
		return text(s, nil), nil
	}, nil
}

// Emit one changed span. Avoid quadratic work on unrelated inputs.
func compareText(left, right string, a, b []byte) (*result, error) {
	if bytes.Equal(a, b) {
		return text("", nil), nil
	}
	if bytes.Count(a, []byte{'\n'})+bytes.Count(b, []byte{'\n'}) > maxRows {
		return nil, limit
	}
	x, y := bytes.SplitAfter(a, []byte{'\n'}), bytes.SplitAfter(b, []byte{'\n'})
	if len(x[len(x)-1]) == 0 {
		x = x[:len(x)-1]
	}
	if len(y[len(y)-1]) == 0 {
		y = y[:len(y)-1]
	}
	i := 0
	for i < min(len(x), len(y)) && bytes.Equal(x[i], y[i]) {
		i++
	}
	x, y = x[i:], y[i:]
	for len(x) > 0 && len(y) > 0 && bytes.Equal(x[len(x)-1], y[len(y)-1]) {
		x, y = x[:len(x)-1], y[:len(y)-1]
	}
	start := func(n int) int {
		if n == 0 {
			return i
		}
		return i + 1
	}
	var out strings.Builder
	fmt.Fprintf(&out, "--- %s\n+++ %s\n@@ -%d,%d +%d,%d @@\n", left, right, start(len(x)), len(x), start(len(y)), len(y))
	for k, lines := range [][][]byte{x, y} {
		for _, l := range lines {
			out.WriteByte("-+"[k])
			out.Write(l)
			if l[len(l)-1] != '\n' {
				out.WriteString("\n\\ No newline at end of file\n")
			}
		}
	}
	if out.Len() > maxText {
		return nil, limit
	}
	return text(out.String(), nil), nil
}

// Bind {} as a node, never by substituting text into a new command.
func eachTransform(args []string) (transform, error) {
	if len(args) < 2 {
		return nil, syntax
	}
	if args[0] == "grep" && len(args) == 3 && args[1] == "{}" {
		return textTransform([]string{"grep", args[2]})
	}
	if args[len(args)-1] != "{}" {
		return nil, syntax
	}
	return textTransform(args[:len(args)-1])
}
func (e *Engine) eachFile(ctx context.Context, c command, r *result) (*result, error) {
	data := r.StructuredContent.(object)
	if data["truncated"] == true {
		return nil, errors.New("find -exec requires a complete search. Narrow the path or pattern")
	}
	f, err := eachTransform(c.each)
	if err != nil {
		return nil, err
	}
	var scan filesystem.TextScanner
	var out strings.Builder
	for _, item := range data["entries"].([]any) {
		n := item.(node)
		if n.Type != "file" {
			return nil, unavailable
		}
		b, err := e.readText(ctx, &scan, n.Path, c.each[0] == "grep")
		if err != nil {
			return nil, err
		}
		s, err := f(ctx, b)
		if err != nil {
			return nil, err
		}
		if s == "" {
			continue
		}
		if out.Len()+len(n.Path)+len(s)+3 > maxText {
			return nil, limit
		}
		out.WriteString(n.Path + ":\n")
		out.WriteString(s)
		if !strings.HasSuffix(s, "\n") {
			out.WriteByte('\n')
		}
	}
	return text(out.String(), nil), nil
}
