package shell

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type result = mcp.CallToolResult

const maxOutput = 8 << 20
const maxText = 1 << 20
const maxRows = 65536

var (
	grepFilterUsage  = errors.New("grep [-iE] expects one quoted expression. Run help grep")
	incompleteSearch = errors.New("pipeline input incomplete. Narrow the search or run it without filters and follow next_cursor if present")
)

func text(s string, data any) *result {
	return &result{Content: []mcp.Content{&mcp.TextContent{Text: s}}, StructuredContent: data}
}
func structured(data any) *result { b, _ := json.Marshal(data); return text(string(b), data) }
func failure(err error) *result {
	r := &result{}
	r.SetError(err)
	return r
}

// IssueCode is sent only to the owner's router. Never inspect provider
// messages or send their text as telemetry.
func IssueCode(r *mcp.CallToolResult) string {
	if !r.IsError {
		return ""
	}
	err := r.GetError()
	switch {
	case errors.Is(err, syntax):
		return "arguments"
	case errors.Is(err, invalidExpression), errors.Is(err, complexExpression):
		return "regexp"
	case errors.Is(err, invalidGlob), errors.Is(err, invalidInclude):
		return "glob"
	case errors.Is(err, grepFilterUsage):
		return "grep_filter"
	case errors.Is(err, incompleteSearch):
		return "incomplete_search"
	case errors.Is(err, incompatible):
		return "pipeline"
	case errors.Is(err, unavailable):
		return "unavailable"
	case errors.Is(err, changed):
		return "policy_changed"
	case errors.Is(err, limit):
		return "limit"
	case errors.Is(err, downstream), errors.Is(err, toolFailure):
		return "provider"
	case errors.Is(err, unknownOutcome):
		return "unknown_outcome"
	}
	return ""
}

func bounded(r *result) bool {
	b, err := json.Marshal(r)
	return err == nil && len(b) <= maxOutput
}

var selectorToken = regexp.MustCompile(`^(\.[a-zA-Z_][a-zA-Z0-9_]*|\[(0|[1-9][0-9]*)?\])`)

type selection struct {
	field string
	index int // -1 expands the array
}

// Use the same grammar before invoking a tool and when projecting its result.
func parseSelector(expr string) ([]selection, bool) {
	if len(expr) > 256 || !strings.HasPrefix(expr, ".") {
		return nil, false
	}
	if expr == "." {
		return nil, true
	}
	if strings.HasPrefix(expr, ".[") {
		expr = expr[1:]
	}
	var steps []selection
	for expr != "" {
		token := selectorToken.FindString(expr)
		switch {
		case token == "":
			return nil, false
		case token[0] == '.':
			steps = append(steps, selection{field: token[1:]})
		case token == "[]":
			steps = append(steps, selection{index: -1})
		default:
			n, err := strconv.ParseUint(token[1:len(token)-1], 10, 31)
			if err != nil {
				return nil, false
			}
			steps = append(steps, selection{index: int(n)})
		}
		expr = expr[len(token):]
	}
	return steps, true
}

func lineCount(f []string) (int, bool) {
	if len(f) == 1 {
		return 10, true
	}
	var raw string
	switch {
	case len(f) == 2 && strings.HasPrefix(f[1], "-"):
		raw = f[1][1:]
	case len(f) == 3 && f[1] == "-n":
		raw = f[2]
	default:
		return 0, false
	}
	n, err := strconv.ParseUint(raw, 10, 32)
	if err != nil || n == 0 || n > maxRows {
		return 0, false
	}
	return int(n), true
}

type filter struct {
	args       []string
	expression *regexp.Regexp
}

// Validate the full pipeline before invoking its source, including MCP tools.
func compileFilters(stages [][]string) ([]filter, error) {
	filters := make([]filter, len(stages))
	for i, args := range stages {
		filters[i].args = args
		if args[0] == "grep" {
			expr, pattern, err := grepFilter(args[1:])
			if err != nil {
				return nil, fmt.Errorf("filter %d: %w", i+1, err)
			}
			filters[i] = filter{args: []string{"grep", pattern}, expression: expr}
		} else if !validFilter(args) {
			return nil, fmt.Errorf("filter %d: %w", i+1, syntax)
		}
	}
	return filters, nil
}

func grepFilter(args []string) (*regexp.Regexp, string, error) {
	flags := ""
	for len(args) > 0 {
		arg := args[0]
		if arg == "--" {
			args = args[1:]
			break
		}
		if len(arg) < 2 || arg[0] != '-' || strings.Trim(arg[1:], "Ei") != "" {
			break
		}
		flags += arg[1:]
		args = args[1:]
	}
	if len(args) != 1 || args[0] == "" {
		return nil, "", grepFilterUsage
	}
	if flags == "" {
		return nil, args[0], nil
	}
	re, err := searchExpression(args[0], strings.Contains(flags, "E"), strings.Contains(flags, "i"))
	return re, args[0], err
}

func validFilter(f []string) bool {
	switch f[0] {
	case "head", "tail":
		_, err := textTransform(f)
		return err == nil
	case "wc":
		return len(f) == 2 && slices.Contains([]string{"-l", "-w", "-c"}, f[1])
	case "sort":
		return len(f) == 1 || len(f) == 2 && len(f[1]) > 1 && strings.HasPrefix(f[1], "-") && strings.Trim(f[1][1:], "rnu") == ""
	case "uniq":
		return len(f) == 1 || len(f) == 2 && f[1] == "-c"
	case "sed":
		_, err := textTransform(f)
		return err == nil
	case "jq":
		if len(f) == 2 {
			_, ok := parseSelector(f[1])
			return ok
		}
	}
	return false
}

func selectJSON(data any, expr string) ([]string, error) {
	steps, ok := parseSelector(expr)
	if !ok {
		return nil, incompatible
	}
	values := []any{data}
	for _, step := range steps {
		var next []any
		for _, v := range values {
			if step.field != "" {
				m, ok := v.(map[string]any)
				if !ok {
					return nil, incompatible
				}
				next = append(next, m[step.field])
				continue
			}
			arr, ok := v.([]any)
			if !ok {
				return nil, incompatible
			}
			switch {
			case step.index < 0:
				if len(arr) > maxRows-len(next) {
					return nil, limit
				}
				next = append(next, arr...)
			case step.index >= len(arr):
				next = append(next, nil)
			default:
				next = append(next, arr[step.index])
			}
		}
		values = next
	}
	lines := make([]string, 0, len(values))
	for _, v := range values {
		if s, ok := v.(string); ok {
			lines = append(lines, s)
		} else {
			b, e := json.Marshal(v)
			if e != nil {
				return nil, incompatible
			}
			lines = append(lines, string(b))
		}
	}
	return lines, nil
}

// Process text incrementally and preserve empty records across filters.
func streamLines(in iter.Seq[string], stage filter) iter.Seq[string] {
	f := stage.args
	return func(yield func(string) bool) {
		n, _ := lineCount(f)
		var prev string
		seen := false
		for line := range in {
			switch f[0] {
			case "grep":
				if stage.expression != nil {
					if !stage.expression.MatchString(strings.TrimSuffix(line, "\r")) {
						continue
					}
				} else if !strings.Contains(line, f[1]) {
					continue
				}
			case "uniq":
				if seen && line == prev {
					continue
				}
				prev, seen = line, true
			}
			if !yield(line) {
				return
			}
			if f[0] == "head" {
				n--
				if n == 0 {
					return
				}
			}
		}
	}
}

func tailLines(in iter.Seq[string], n int) iter.Seq[string] {
	window := make([]string, 0)
	pos := 0
	for line := range in {
		if len(window) < n {
			window = append(window, line)
		} else {
			window[pos] = line
			pos = (pos + 1) % n
		}
	}
	return func(yield func(string) bool) {
		for i := range window {
			if !yield(window[(pos+i)%len(window)]) {
				return
			}
		}
	}
}

func joinLines(lines iter.Seq[string]) string {
	var out strings.Builder
	first := true
	for line := range lines {
		if !first {
			out.WriteByte('\n')
		}
		out.WriteString(line)
		first = false
	}
	return out.String()
}

func pipeline(r *result, filters []filter) (*result, error) {
	if r == nil || !bounded(r) {
		return nil, limit
	}
	if r.IsError || len(filters) == 0 {
		return r, nil
	}
	if d, ok := r.StructuredContent.(object); ok && (d["truncated"] == true || d["continued"] == true) {
		if d["scanned"] != nil {
			return nil, incompleteSearch
		}
		return nil, fmt.Errorf("pipeline input incomplete: %w", limit)
	}
	lines := slices.Values([]string(nil))
	var data any
	structuredInput := filters[0].args[0] == "jq" && r.StructuredContent != nil
	if structuredInput {
		b, _ := json.Marshal(r.StructuredContent)
		if len(b) > maxText {
			return nil, fmt.Errorf("filter 1: %w", limit)
		}
		var err error
		data, err = jsonValue(string(b))
		if err != nil {
			return nil, fmt.Errorf("filter 1: %w", incompatible)
		}
	} else {
		if len(r.Content) != 1 {
			return nil, fmt.Errorf("filter 1: %w", incompatible)
		}
		t, ok := r.Content[0].(*mcp.TextContent)
		if !ok {
			return nil, fmt.Errorf("filter 1: %w", incompatible)
		}
		if len(t.Text) > maxText {
			return nil, fmt.Errorf("filter 1: %w", limit)
		}
		if t.Text != "" {
			raw := strings.TrimSuffix(t.Text, "\n")
			if strings.Count(raw, "\n") >= maxRows {
				return nil, fmt.Errorf("filter 1: %w", limit)
			}
			lines = strings.SplitSeq(raw, "\n")
		}
	}
	for i, stage := range filters {
		f := stage.args
		switch f[0] {
		case "uniq":
			if len(f) == 1 {
				lines = streamLines(lines, stage)
				break
			}
			var counts []string
			chunk := slices.Collect(lines)
			for len(chunk) > 0 {
				n := 1
				for n < len(chunk) && chunk[n] == chunk[0] {
					n++
				}
				counts = append(counts, fmt.Sprintf("%d %s", n, chunk[0]))
				chunk = chunk[n:]
			}
			lines = slices.Values(counts)
		case "head":
			if len(f) != 3 || f[1] != "-c" {
				lines = streamLines(lines, stage)
				break
			}
			fallthrough
		case "sed":
			fn, _ := textTransform(f)
			var input string
			if i == 0 && f[0] == "head" {
				input = r.Content[0].(*mcp.TextContent).Text
			} else {
				input = joinLines(lines)
			}
			out, err := fn(context.Background(), []byte(input))
			if err != nil {
				return nil, err
			}
			if f[0] == "head" && i == len(filters)-1 {
				return text(out, nil), nil
			}
			lines = slices.Values([]string(nil))
			if out != "" {
				lines = strings.SplitSeq(strings.TrimSuffix(out, "\n"), "\n")
			}
		case "grep":
			lines = streamLines(lines, stage)
		case "tail":
			n, _ := lineCount(f)
			lines = tailLines(lines, n)
		case "wc":
			count := 0
			for line := range lines {
				switch f[1] {
				case "-l":
					count++
				case "-w":
					for range strings.FieldsSeq(line) {
						count++
					}
				case "-c":
					count += len(line) + 1
				}
			}
			if i == 0 && f[1] == "-c" {
				count = len(r.Content[0].(*mcp.TextContent).Text)
			}
			lines = slices.Values([]string{strconv.Itoa(count)})
		case "sort":
			values := slices.Collect(lines)
			flags := strings.Join(f[1:], "")
			numberKey := func(s string) float64 {
				first, _, _ := strings.Cut(strings.TrimSpace(s), " ")
				n, _ := strconv.ParseFloat(first, 64)
				return n
			}
			compare := func(a, b string) int {
				if strings.Contains(flags, "r") {
					a, b = b, a
				}
				if strings.Contains(flags, "n") {
					return cmp.Compare(numberKey(a), numberKey(b))
				}
				return strings.Compare(a, b)
			}
			slices.SortStableFunc(values, compare)
			if strings.Contains(flags, "u") {
				values = slices.CompactFunc(values, func(a, b string) bool { return compare(a, b) == 0 })
			}
			lines = slices.Values(values)
		case "jq":
			var err error
			if i != 0 || !structuredInput {
				data, err = jsonValue(joinLines(lines))
				if err != nil {
					return nil, fmt.Errorf("filter %d: %w", i+1, incompatible)
				}
			}
			values, err := selectJSON(data, f[1])
			if err != nil {
				return nil, fmt.Errorf("filter %d: %w", i+1, err)
			}
			// Only jq can expand the input. A string may itself contain newlines.
			rows, size := len(values), len(values)-1
			for _, line := range values {
				size += len(line)
				rows += strings.Count(line, "\n")
			}
			if size > maxText || rows > maxRows {
				return nil, fmt.Errorf("filter %d: %w", i+1, limit)
			}
			lines = slices.Values(values)
			if rows > len(values) {
				lines = strings.SplitSeq(strings.Join(values, "\n"), "\n")
			}
		}
	}
	out := joinLines(lines)
	if len(out) > maxText {
		return nil, limit
	}
	return text(out, nil), nil
}

// Only an unquoted, standalone final flag selects the response format.
// Keep the original command bytes (including quoting) for the actual parser.
func outputMode(line string) (string, bool) {
	raw := strings.TrimRight(line, " \t")
	if strings.HasSuffix(raw, " 2>/dev/null") || strings.HasSuffix(raw, "\t2>/dev/null") {
		raw = strings.TrimRight(strings.TrimSuffix(raw, "2>/dev/null"), " \t")
	}
	if strings.HasSuffix(raw, " --json") || strings.HasSuffix(raw, "\t--json") {
		commands, err := lex(line)
		if err == nil {
			parts := commands[len(commands)-1].stages
			last := parts[len(parts)-1]
			if len(last) > 1 && last[len(last)-1] == "--json" {
				return strings.TrimRight(strings.TrimSuffix(raw, "--json"), " \t"), true
			}
		}
	}
	return line, false
}

// Projection happens after the pipeline. Retain native MCP media blocks.
// Explicit JSON has the same value in the text fallback for legacy MCP clients.
func publicResult(r *result, asJSON bool) *result {
	if r.IsError {
		return r
	}
	var bodies []string
	for _, block := range r.Content {
		t, ok := block.(*mcp.TextContent)
		if !ok {
			return r
		}
		bodies = append(bodies, t.Text)
	}
	out := *r
	data := r.StructuredContent
	fields, _ := data.(object)
	if asJSON {
		if data == nil {
			data = object{"text": strings.Join(bodies, "\n")}
		} else if fields["start_line"] != nil && fields["end_line"] != nil {
			copy := maps.Clone(fields)
			copy["text"] = strings.Join(bodies, "\n")
			data = copy
		}
		out.StructuredContent = data
		out.Content = nil
	}
	if asJSON || len(out.Content) == 0 && data != nil {
		b, err := json.Marshal(data)
		if err != nil {
			return failure(incompatible)
		}
		out.Content = []mcp.Content{&mcp.TextContent{Text: string(b)}}
	} else if fields["truncated"] == true || fields["continued"] == true || fields["skipped_media"] != nil {
		info := object{}
		for _, k := range []string{"truncated", "continued", "incomplete", "reason", "next_cursor", "next_offset_bytes", "scanned", "text_objects", "skipped_media", "remaining_pages"} {
			if v, ok := fields[k]; ok {
				info[k] = v
			}
		}
		if pages, ok := fields["pages"]; ok {
			b, _ := json.Marshal(pages)
			var offsets []struct {
				Page int `json:"page"`
				Next int `json:"next_offset_chars"`
			}
			if json.Unmarshal(b, &offsets) == nil {
				for _, p := range offsets {
					if p.Next > 0 {
						info["next_offset_chars"] = p.Next
					}
				}
			}
		}
		b, _ := json.Marshal(info)
		out.Content = append(slices.Clone(r.Content), &mcp.TextContent{Text: string(b)})
	}
	if !asJSON {
		out.StructuredContent = nil
	}
	if !bounded(&out) {
		return failure(limit)
	}
	return &out
}
