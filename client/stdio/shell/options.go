package shell

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	resyntax "regexp/syntax"
	"slices"
	"strconv"
	"strings"
)

type options struct {
	depth, offset, start, side int
	firstLine, lineCount       int
	pattern, kind, format      string
	expression                 *regexp.Regexp
	pages                      []int
	fold                       bool
	size, age                  string
	pageSize                   int
	cursor                     string
}

func searchExpression(pattern string, regex, ignoreCase bool) (*regexp.Regexp, error) {
	if ignoreCase {
		if !regex {
			pattern = regexp.QuoteMeta(pattern)
		}
		pattern = "(?i)" + pattern
	}
	return grepExpression(pattern)
}

var invalidExpression = errors.New("invalid grep -E expression. Use a single-quoted Go regexp up to 256 bytes. Run help grep")
var complexExpression = errors.New("grep -E expression too complex. Simplify repetitions or alternatives")

// A short counted repetition can expand to a large matching program.
// Check both limits before keeping a compiled expression in a queued job.
func grepExpression(pattern string) (*regexp.Regexp, error) {
	if pattern == "" || len(pattern) > 256 || strings.ContainsAny(pattern, "\r\n") {
		return nil, invalidExpression
	}
	tree, err := resyntax.Parse(pattern, resyntax.Perl)
	if err != nil {
		return nil, invalidExpression
	}
	prog, err := resyntax.Compile(tree.Simplify())
	if err != nil || len(prog.Inst) > 512 {
		return nil, complexExpression
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, invalidExpression
	}
	return re, nil
}

func number(s string) (int, error) {
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 || n > 1<<30 {
		return 0, syntax
	}
	return n, nil
}

var pageHint = errors.New("invalid --pages. Use 1-based page numbers or ascending ranges, e.g. --pages 1-3,5 (8 pages maximum)")
var pdfHint = errors.New("invalid PDF options. Use cat FILE.pdf for page_count or cat FILE.pdf --pages 2 --format image. Run help cat")

func pageNumbers(value string) ([]int, error) {
	var pages []int
	for _, part := range strings.Split(value, ",") {
		left, right, span := strings.Cut(part, "-")
		first, err := number(left)
		if err != nil || first < 1 {
			return nil, pageHint
		}
		last := first
		if span {
			last, err = number(right)
		}
		if err != nil || last < first || last-first+1 > 8-len(pages) {
			return nil, pageHint
		}
		for n := first; n <= last; n++ {
			pages = append(pages, n)
		}
	}
	return pages, nil
}

func settings(c command) (options, error) {
	o := options{pageSize: 4096, depth: 32, side: 1024, start: 1}
	fields := map[string][]string{
		"ls": {"limit", "cursor"}, "tree": {"depth"}, "find": {"name", "iname", "type", "depth", "limit", "cursor", "size", "mtime"},
		"grep": {"pattern", "depth", "limit", "cursor"}, "cat": {"lines", "offset_bytes", "offset_chars", "format", "pages", "max_side", "start_page"}, "kill": {},
	}
	values := map[string]string{}
	if c.input != nil {
		for k, v := range c.input {
			switch k {
			case "pages":
				arr, ok := v.([]any)
				if !ok || len(arr) == 0 || len(arr) > 8 {
					return o, pageHint
				}
				var nums []string
				for _, a := range arr {
					n, ok := a.(json.Number)
					if !ok {
						return o, pageHint
					}
					nums = append(nums, n.String())
				}
				values[k] = strings.Join(nums, ",")
			case "limit", "depth", "max_side", "offset_bytes", "offset_chars", "start_page":
				n, ok := v.(json.Number)
				if !ok {
					return o, fmt.Errorf("invalid --%s. Expected a JSON integer", strings.ReplaceAll(k, "_", "-"))
				}
				values[k] = n.String()
			default:
				s, ok := v.(string)
				if !ok {
					return o, syntax
				}
				values[k] = s
			}
		}
	} else {
		a := c.args
		if c.op == "grep" && len(a) > 0 {
			values["pattern"] = a[0]
			a = a[1:]
		}
		for len(a) > 0 {
			if c.op == "ls" && strings.HasPrefix(a[0], "/") {
				return o, errors.New("put all ls paths together before listing options")
			}
			if len(a) < 2 || !strings.HasPrefix(a[0], "-") {
				return o, fmt.Errorf("expected an option and its value. Run help %s", c.op)
			}
			k := strings.ReplaceAll(strings.TrimPrefix(strings.TrimPrefix(a[0], "-"), "-"), "-", "_")
			if c.op == "find" && a[0] == "-maxdepth" {
				k = "depth"
			}
			if _, ok := values[k]; ok {
				return o, fmt.Errorf("duplicate option. Run help %s", c.op)
			}
			values[k] = a[1]
			a = a[2:]
		}
	}
	for k, v := range values {
		if !slices.Contains(fields[c.op], k) || v == "" {
			if k == "maxdepth" && slices.Contains(fields[c.op], "depth") {
				return o, errors.New("use --depth N (1..64) instead of --maxdepth")
			}
			if c.op == "cat" && mediaKind(c.target) == "pdf" {
				return o, pdfHint
			}
			return o, fmt.Errorf("unknown or empty option. Run help %s", c.op)
		}
		var err error
		switch k {
		case "limit":
			o.pageSize, err = number(v)
			if o.pageSize < 1 || o.pageSize > 4096 {
				return o, errors.New("invalid --limit. Use an integer from 1 to 4096")
			}
		case "cursor":
			o.cursor = v
		case "lines":
			a, b, ok := strings.Cut(v, "-")
			first, e1 := number(a)
			last, e2 := number(b)
			if !ok || e1 != nil || e2 != nil || first < 1 || last < first {
				return o, errors.New("invalid --lines. Use an ascending range such as --lines 1-20")
			}
			o.firstLine, o.lineCount = first, last-first+1
		case "type":
			o.kind = v
			switch v {
			case "f":
				o.kind = "file"
			case "d":
				o.kind = "directory"
			case "l":
				o.kind = "link"
			case "directory", "file", "link", "tool", "service", "job", "documentation", "host":
			default:
				return o, errors.New("invalid -type. Use f, d, l or a MINSH node type")
			}
		case "iname":
			if values["name"] != "" {
				return o, syntax
			}
			o.pattern, o.fold = strings.ToLower(v), true
		case "size", "mtime":
			if _, err := findNumber(v, k == "size"); err != nil {
				return o, err
			}
			if k == "size" {
				o.size = v
			} else {
				o.age = v
			}
		case "name", "pattern":
			o.pattern = v
		case "format":
			o.format = v
			if v == "png" {
				o.format = "image"
			}
		case "pages":
			o.pages, err = pageNumbers(v)
			if err != nil {
				return o, err
			}
		case "depth":
			o.depth, err = number(v)
		case "max_side":
			o.side, err = number(v)
		case "start_page":
			o.start, err = number(v)
		case "offset_bytes", "offset_chars":
			o.offset, err = number(v)
		}
		if err != nil {
			return o, fmt.Errorf("invalid --%s. Expected a nonnegative integer", strings.ReplaceAll(k, "_", "-"))
		}
	}
	if o.depth < 1 || o.depth > 64 {
		return o, errors.New("invalid --depth. Use an integer from 1 to 64")
	}
	if o.start < 1 {
		return o, errors.New("invalid --start-page. Pages start at 1")
	}
	if o.side < 1 || o.side > 2048 {
		return o, errors.New("invalid --max-side. Use an integer from 1 to 2048")
	}
	if c.op == "find" {
		if o.pattern == "" {
			o.pattern = "*"
		}
		if _, e := path.Match(o.pattern, ""); e != nil || len(o.pattern) > 256 {
			return o, errors.New("invalid -name pattern. Use a quoted glob up to 256 bytes, e.g. '*.go'")
		}
	}
	if c.op == "grep" && o.pattern == "" {
		return o, syntax
	}
	if c.regex || c.op == "grep" && strings.Contains(c.flags, "i") {
		var err error
		o.expression, err = searchExpression(o.pattern, c.regex, strings.Contains(c.flags, "i"))
		if err != nil {
			return o, err
		}
	} else if c.op == "grep" && (o.pattern == "" || strings.ContainsAny(o.pattern, "\r\n")) {
		return o, errors.New("grep expects a nonempty single-line literal. Run help grep")
	}
	if c.op == "cat" {
		switch mediaKind(c.target) {
		case "pdf":
			if len(o.pages) == 0 {
				if len(values) != 0 && !(len(values) == 1 && values["start_page"] != "") {
					return o, pdfHint
				}
				return o, nil
			}
			if values["offset_bytes"] != "" || o.lineCount != 0 || values["start_page"] != "" {
				return o, pdfHint
			}
			switch o.format {
			case "", "text":
				o.format = "text"
				if values["max_side"] != "" || values["offset_chars"] != "" && len(o.pages) != 1 {
					return o, pdfHint
				}
			case "image":
				if values["offset_chars"] != "" {
					return o, pdfHint
				}
			default:
				return o, pdfHint
			}
		case "image":
			if len(values) > 0 && !(len(values) == 1 && values["max_side"] != "") {
				return o, syntax
			}
		default:
			if len(values) > 1 || len(values) == 1 && o.lineCount == 0 && values["offset_bytes"] == "" {
				return o, syntax
			}
		}
	}
	return o, nil
}
