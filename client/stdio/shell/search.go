package shell

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"minsh/client/stdio/internal/filesystem"
)

// Keep only positions in the cursor. Every continuation resolves directories
// again through the normal permission checks. No file data is retained.
type searchPosition struct {
	Index []int
	Line  int
	View  []byte
}

type searchPage struct {
	engine        *Engine
	who           string
	cmd           command
	opt           options
	needle        []byte
	scanner       filesystem.TextScanner
	pending       []filesystem.ScanResult
	resume        searchPosition
	stack         [][]node
	index         []int
	scanned, size int
	textObjects   int
	skippedMedia  map[string]int
	entries       []any
	lines         []string
	reason, next  string
	skipped       bool
}

func (s *searchPage) sign(b []byte) []byte {
	mac := hmac.New(sha256.New, s.engine.cursorKey[:])
	o := s.opt
	json.NewEncoder(mac).Encode([]any{"search", s.who, s.engine.TreeVersion(), s.cmd.op, s.cmd.target, o.pattern, o.expression != nil, o.kind, o.depth, o.pageSize, o.fold, o.size, o.age, s.cmd.flags, s.cmd.before, s.cmd.after})
	if s.cmd.include != "" {
		json.NewEncoder(mac).Encode(s.cmd.include)
	}
	mac.Write(b)
	return mac.Sum(nil)
}

func (s *searchPage) restore() error {
	token := s.opt.cursor
	if len(token) > 2048 {
		return changed
	}
	data, err := base64.RawURLEncoding.Strict().DecodeString(token)
	if err != nil || len(data) <= sha256.Size || base64.RawURLEncoding.EncodeToString(data) != token {
		return changed
	}
	b, sig := data[:len(data)-sha256.Size], data[len(data)-sha256.Size:]
	if !hmac.Equal(sig, s.sign(b)) || json.Unmarshal(b, &s.resume) != nil || len(s.resume.Index) == 0 || len(s.resume.Index) > s.opt.depth {
		return changed
	}
	return nil
}

// Hash only when stopping or resuming. Bind a mid-file position to the
// complete validated text, including lines that did not match.
func (s *searchPage) view(data []byte) []byte {
	h := hmac.New(sha256.New, s.engine.cursorKey[:])
	enc := json.NewEncoder(h)
	for _, nodes := range s.stack {
		enc.Encode(nodes)
	}
	h.Write(data)
	return h.Sum(nil)
}

var pageFull = errors.New("search page ready")

func (s *searchPage) pause(reason string, line int, data []byte) error {
	s.reason = reason
	if len(s.cmd.paths) > 0 {
		return pageFull // A cursor cannot resume a batch of paths.
	}
	b, err := json.Marshal(searchPosition{s.index, line, s.view(data)})
	if err != nil {
		return limit
	}
	s.next = base64.RawURLEncoding.EncodeToString(append(b, s.sign(b)...))
	return pageFull
}

func (s *searchPage) emit(item any, line string, num int, data []byte) error {
	if len(line)+1 > maxText {
		return limit
	}
	if len(s.entries) >= s.opt.pageSize || s.size+len(line)+1 > maxText {
		return s.pause("result_limit", num, data)
	}
	s.size += len(line) + 1
	s.lines = append(s.lines, line)
	s.entries = append(s.entries, item)
	return nil
}

// Batch adjacent, already permitted files from a single directory. Stop
// at a directory, hidden entry, link, different media type or scan limit.
// Consumption remains in the same order as the sequential traversal.
func (s *searchPage) scan(ctx context.Context, v *volume, p []string, nodes []node) filesystem.ScanResult {
	if len(s.pending) == 0 {
		names := []string{relative(p)}
		for _, n := range nodes[1:] {
			if len(names) >= filesystem.SearchBatch || s.scanned+len(names) > 10000 || n.Type != "file" || strings.HasPrefix(n.Name, ".") || mediaKind(n.Name) != "read" {
				break
			}
			next := path.Join(relative(p[:len(p)-1]), n.Name)
			if !s.cmd.includes(n.Name) || !v.can("search", next) || !v.can("read", next) {
				break
			}
			names = append(names, next)
		}
		s.pending = s.scanner.Scan(ctx, v.fs, names, s.needle, s.engine.searchWorkers)
	}
	result := s.pending[0]
	s.pending = s.pending[1:]
	return result
}

func (s *searchPage) virtualText(ctx context.Context, n node, p []string) ([]byte, error) {
	if n.Type == "tool" {
		return []byte(n.Name + " " + n.Description), nil
	}
	r, err := s.engine.read(ctx, s.who, command{target: n.Path, parts: p}, options{})
	if err != nil {
		return nil, err
	}
	if len(r.Content) != 1 {
		return nil, nil
	}
	t, ok := r.Content[0].(*mcp.TextContent)
	if !ok {
		return nil, nil
	}
	return []byte(t.Text), nil
}

func (s *searchPage) emitLine(name string, num int, line, data []byte) error {
	if len(line) > maxText {
		return limit
	}
	txt := string(line)
	item := object{"path": name, "line": num, "text": txt}
	if strings.Contains(s.cmd.flags, "h") {
		if strings.Contains(s.cmd.flags, "n") {
			txt = fmt.Sprintf("%d:%s", num, txt)
		}
		return s.emit(item, txt, num, data)
	}
	return s.emit(item, fmt.Sprintf("%s:%d:%s", name, num, txt), num, data)
}

func (s *searchPage) grep(ctx context.Context, nodes []node, p []string, start int) error {
	if len(p) < 2 || p[1] == "proc" {
		return nil
	}
	n := nodes[0]
	var data []byte
	var err error
	needle := s.needle
	var first int
	if v := s.engine.volumes[p[1]]; v != nil && v.fs != nil {
		if !v.can("search", relative(p)) || !v.can("read", relative(p)) {
			return nil
		}
		if kind := mediaKind(n.Name); kind != "read" {
			// Only classify entries already returned by the permitted listing.
			if s.skippedMedia == nil {
				s.skippedMedia = make(map[string]int)
			}
			s.skippedMedia[kind]++
			return nil
		}
		r := s.scan(ctx, v, p, nodes)
		data, first, err = r.Data, r.First, r.Err
	} else {
		data, err = s.virtualText(ctx, n, p)
		first = bytes.Index(data, needle)
	}
	if start > 0 && (err != nil || !hmac.Equal(s.resume.View, s.view(data))) {
		return changed
	}
	if errors.Is(err, filesystem.ErrSearchBudget) {
		return s.pause("byte_limit", 0, nil)
	}
	if err != nil {
		return unavailable
	}
	// Count validated text even when the literal prefilter ruled out a hit.
	// Read-ahead beyond this page is never counted.
	s.textObjects++
	if strings.ContainsAny(s.cmd.flags, "vcl") || s.cmd.before+s.cmd.after > 0 {
		return s.grepLines(ctx, n.Path, data, start)
	}
	if first < 0 {
		return nil
	}
	if re := s.opt.expression; re != nil {
		// Match one logical line at a time, even with (?s) or empty matches.
		num := 0
		for raw := range bytes.Lines(data) {
			if err := ctx.Err(); err != nil {
				return err
			}
			num++
			line := bytes.TrimSuffix(bytes.TrimSuffix(raw, []byte{'\n'}), []byte{'\r'})
			if num >= start && re.Match(line) {
				if err := s.emitLine(n.Path, num, line, data); err != nil {
					return err
				}
			}
		}
		return nil
	}
	// Locate lines around matches only. Skip the rest of each matching
	// line so repeated occurrences produce one row.
	pos, num := 0, 1
	for first >= 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		prefix := data[pos : pos+first]
		num += bytes.Count(prefix, []byte{'\n'})
		begin := pos + bytes.LastIndexByte(prefix, '\n') + 1
		end := pos + first + len(needle)
		if tail := bytes.IndexByte(data[end:], '\n'); tail >= 0 {
			end += tail
		} else {
			end = len(data)
		}
		line := bytes.TrimSuffix(data[begin:end], []byte{'\r'})
		if num >= start {
			if err := s.emitLine(n.Path, num, line, data); err != nil {
				return err
			}
		}
		if end == len(data) {
			break
		}
		pos = end + 1
		num++
		first = bytes.Index(data[pos:], needle)
	}
	return nil
}

func (s *searchPage) visit(ctx context.Context, dir string, parts []string, single bool) error {
	depth := len(s.index)
	var nodes []node
	if single {
		nodes = []node{entry(path.Dir(dir), path.Base(dir), "file", "")}
	} else {
		var err error
		nodes, err = s.engine.listing(ctx, s.who, dir, parts, s.opt.size != "" || s.opt.age != "")
		if err != nil {
			if len(s.resume.Index) > depth {
				return changed
			}
			if depth == 0 {
				return err
			}
			s.skipped = true
			return nil
		}
		slices.SortFunc(nodes, func(a, b node) int { return strings.Compare(a.Name, b.Name) })
	}
	s.stack = append(s.stack, nodes)
	s.index = append(s.index, 0)
	defer func() { s.stack = s.stack[:depth]; s.index = s.index[:depth] }()
	start := 0
	if len(s.resume.Index) > depth {
		start = s.resume.Index[depth]
		if start < 0 || start >= len(nodes) {
			return changed
		}
	}
	for i := start; i < len(nodes); i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		s.index[depth] = i
		n := nodes[i]
		child := append(parts, n.Name)
		if single {
			child = parts
		}
		folder := n.Type == "directory" || n.Type == "job" || n.Type == "service" || n.Type == "host"
		descend := folder && depth+1 < s.opt.depth && !(len(child) == 2 && child[1] == "proc" && s.cmd.op == "grep")
		if len(s.resume.Index) > depth+1 {
			if !descend {
				return changed
			}
			if err := s.visit(ctx, n.Path, child, false); err != nil {
				return err
			}
			continue
		}
		firstLine := 0
		if len(s.resume.Index) > 0 {
			firstLine = s.resume.Line
			if firstLine > 0 && (folder || n.Type == "link" || (!single && strings.HasPrefix(n.Name, "."))) {
				return changed
			}
			if firstLine == 0 && !hmac.Equal(s.resume.View, s.view(nil)) {
				return changed
			}
			s.resume.Index = nil
		}
		if s.scanned >= 10000 {
			return s.pause("scan_limit", 0, nil)
		}
		s.scanned++
		if !single && strings.HasPrefix(n.Name, ".") {
			continue
		}
		if s.cmd.op == "find" {
			name := n.Name
			if s.opt.fold {
				name = strings.ToLower(name)
			}
			match, _ := path.Match(s.opt.pattern, name)
			match = match && s.opt.matchesInfo(n)
			if match && (s.opt.kind == "" || n.Type == s.opt.kind) {
				if err := s.emit(n, n.Path, 0, nil); err != nil {
					return err
				}
			}
		} else if !folder && n.Type != "link" && s.cmd.includes(n.Name) {
			err := s.grep(ctx, nodes[i:], child, firstLine)
			if err == unavailable && !single {
				s.skipped = true
			} else if err != nil {
				return err
			}
		}
		if descend {
			if err := s.visit(ctx, n.Path, child, false); err != nil {
				return err
			}
		}
	}
	return nil
}

func (e *Engine) search(ctx context.Context, who string, c command, o options) (*result, error) {
	s := searchPage{engine: e, who: who, cmd: c, opt: o, entries: []any{}}
	if c.op == "grep" {
		// Reuse the parallel scanner's literal prefilter only for a required
		// prefix. An empty prefix admits every validated file.
		prefix := o.pattern
		if o.expression != nil {
			prefix, _ = o.expression.LiteralPrefix()
		}
		if !strings.Contains(c.flags, "v") {
			s.needle = []byte(prefix)
		}
	}
	if o.cursor != "" {
		if err := s.restore(); err != nil {
			return nil, err
		}
	}
	var err error
	if len(c.paths) == 0 {
		err = s.visitTarget(ctx, c)
	} else {
		err = s.visitPaths(ctx, c)
	}
	if err != nil && err != pageFull {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return s.result(), nil
}

// All roots share one scan, byte and output budget. A cursor only makes
// sense for one exact root. A partial batch must never look complete.
func (s *searchPage) visitPaths(ctx context.Context, c command) error {
	paths := c.paths
	c.paths = nil
	budget := 10000
	for _, operand := range paths {
		targets, err := s.engine.expand(ctx, s.who, operand, c, &budget)
		if err != nil {
			return err
		}
		for _, target := range targets {
			if err := ctx.Err(); err != nil {
				return err
			}
			if !s.engine.current() {
				return changed
			}
			if err := c.setPath(target.Path); err != nil {
				return err
			}
			if _, err := s.engine.prepare(ctx, s.who, c); err != nil {
				return err
			}
			if err := s.visitTarget(ctx, c); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *searchPage) visitTarget(ctx context.Context, c command) error {
	s.pending = nil
	single := false
	p := c.parts
	if c.op == "grep" && len(p) > 1 {
		v := s.engine.volumes[p[1]]
		single = (len(p) == 2 && p[1] == "AGENTS.md") || (v != nil && v.svc != nil && (len(p) == 3 && p[2] == "AGENTS.md" || len(p) == 4 && p[2] == "bin"))
		if v != nil && v.fs != nil {
			if !v.can("search", relative(p)) || !v.can("read", relative(p)) || v.Excluded(relative(p)) {
				return unavailable
			}
			info, err := v.fs.Metadata(relative(p))
			if err != nil {
				return unavailable
			}
			single = info.Mode().IsRegular()
			if single && mediaKind(c.target) != "read" {
				return unavailable
			}
		}
	}
	return s.visit(ctx, c.target, p, single)
}

func (s *searchPage) result() *result {
	c, o := s.cmd, s.opt
	data := object{"entries": s.entries, "scanned": s.scanned, "truncated": s.reason != "" || s.skipped}
	if c.op == "grep" {
		data["text_objects"] = s.textObjects
		if len(s.skippedMedia) > 0 {
			data["skipped_media"] = s.skippedMedia
		}
	}
	if s.skipped {
		data["incomplete"] = true
		if s.reason == "" {
			s.reason = "unreadable_entries"
		}
	}
	if s.reason != "" {
		data["reason"] = s.reason
	}
	if s.next != "" {
		data["next_cursor"] = s.next
	}
	if o.cursor != "" {
		data["continued"] = true
	}
	return text(strings.Join(s.lines, "\n"), data)
}

// Keep at most B preceding lines. Re-scan on continuation so context
// crossing a page boundary is reported once, in file order.
func (s *searchPage) grepLines(ctx context.Context, name string, data []byte, start int) error {
	c := s.cmd
	invert, countOnly, listOnly := strings.Contains(c.flags, "v"), strings.Contains(c.flags, "c"), strings.Contains(c.flags, "l")
	var previous [][]byte
	num, count, last, until := 0, 0, 0, 0
	emit := func(i int, line []byte) error {
		if i < start || i <= last {
			return nil
		}
		last = i
		return s.emitLine(name, i, line, data)
	}
	for raw := range bytes.Lines(data) {
		if err := ctx.Err(); err != nil {
			return err
		}
		num++
		line := bytes.TrimSuffix(bytes.TrimSuffix(raw, []byte{'\n'}), []byte{'\r'})
		var hit bool
		if s.opt.expression != nil {
			hit = s.opt.expression.Match(line)
		} else {
			hit = bytes.Contains(line, []byte(s.opt.pattern))
		}
		if hit != invert {
			count++
			if listOnly {
				return s.emit(object{"path": name}, name, 0, nil)
			}
			if countOnly {
				continue
			}
			for i, p := range previous {
				if err := emit(num-len(previous)+i, p); err != nil {
					return err
				}
			}
			previous = previous[:0]
			until = num + c.after
		}
		if countOnly || listOnly {
			continue
		}
		if num <= until {
			if err := emit(num, line); err != nil {
				return err
			}
		} else if c.before > 0 {
			previous = append(previous, line)
			if len(previous) > c.before {
				previous = previous[1:]
			}
		}
	}
	if countOnly {
		label := fmt.Sprintf("%s:%d", name, count)
		if strings.Contains(s.cmd.flags, "h") {
			label = fmt.Sprint(count)
		}
		return s.emit(object{"path": name, "count": count}, label, 0, nil)
	}
	return nil
}
