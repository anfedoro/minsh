package shell

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type pathOperand struct {
	target, pattern string
}

func (c *command) setPath(raw string) error {
	if len(raw) > 4096 || !strings.HasPrefix(raw, "/") || strings.Contains(raw, "\\") || strings.Contains(raw, "//") {
		return syntax
	}
	c.target = strings.TrimSuffix(raw, "/")
	if c.target == "" {
		c.target = "/"
		c.parts = nil
		return nil
	}
	if path.Clean(c.target) != c.target {
		return syntax
	}
	c.parts = strings.Split(c.target[1:], "/")
	if len(c.parts) > 128 {
		return limit
	}
	for _, s := range c.parts {
		if !component(s) {
			return syntax
		}
	}
	return nil
}

func (c *command) pathArguments(args []string, patterns map[[2]int]string, stage, first int) error {
	n := 1
	for n < len(args) && strings.HasPrefix(args[n], "/") {
		n++
	}
	if n == 1 && patterns[[2]int{stage, first}] == "" {
		return nil
	}
	// Job records and listing cursors bind to one concrete target.
	if c.background || c.input != nil {
		return errors.New("use explicit foreground paths for multiple inputs or globs")
	}
	c.args = args[n:]
	for i, raw := range args[:n] {
		var item command
		if err := item.setPath(raw); err != nil {
			return err
		}
		if len(c.parts) == 0 || len(item.parts) == 0 || item.parts[0] != c.parts[0] || c.parts[0] == "AGENTS.md" || strings.ContainsAny(c.parts[0], "*?[") {
			return errors.New("use absolute paths on one named host")
		}
		pattern := strings.TrimSuffix(patterns[[2]int{stage, first + i}], "/")
		if pattern != "" {
			for _, part := range strings.Split(pattern, "/") {
				if _, err := path.Match(part, ""); err != nil {
					return errors.New("invalid glob in path")
				}
			}
		}
		c.paths = append(c.paths, pathOperand{item.target, pattern})
	}
	return nil
}

// Match one component at a time against the caller's visible virtual tree.
// Never glob OS paths, follow links, or evaluate matched names as commands.
func (e *Engine) expand(ctx context.Context, who string, operand pathOperand, c command, budget *int) ([]node, error) {
	if operand.pattern == "" {
		return []node{{Path: operand.target}}, nil
	}
	nodes := []node{{Path: "/" + e.host, Type: "host"}}
	parts := strings.Split(operand.pattern[1:], "/")
	for idx, part := range parts[1:] {
		var matches []node
		for _, parent := range nodes {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if !parent.folder() {
				continue
			}
			children, err := e.listing(ctx, who, parent.Path, strings.Split(parent.Path[1:], "/"), c.long && idx == len(parts)-2)
			if err != nil {
				return nil, err
			}
			*budget -= len(children)
			if *budget < 0 {
				return nil, limit
			}
			sortNodes(children, "")
			for _, child := range children {
				if strings.HasPrefix(child.Name, ".") && !strings.HasPrefix(part, ".") {
					continue
				}
				if ok, _ := path.Match(part, child.Name); ok {
					matches = append(matches, child)
				}
			}
		}
		nodes = matches
		if len(nodes) == 0 {
			return nil, unavailable
		}
	}
	return nodes, nil
}

func (e *Engine) readPaths(ctx context.Context, who string, c command) (*result, error) {
	operands := c.paths
	c.paths = nil
	if len(c.parts) == 0 || c.parts[0] != e.host {
		return nil, unavailable
	}
	if c.op == "ls" {
		o, err := settings(c)
		if err != nil {
			return nil, err
		}
		if o.cursor != "" {
			return nil, errors.New("resume a listing with one explicit path")
		}
	}
	var out result
	var items []object
	var truncated bool
	var body strings.Builder
	budget, remaining := 10000, maxOutput
	for i, operand := range operands {
		targets, err := e.expand(ctx, who, operand, c, &budget)
		if err != nil {
			if err != unavailable {
				return nil, err
			}
			out.IsError = true
			out.Content = append(out.Content, &mcp.TextContent{Text: fmt.Sprintf("Path %d: %s", i+1, err)})
			continue
		}
		for j, target := range targets {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if !e.current() {
				return nil, changed
			}
			if err := c.setPath(target.Path); err != nil {
				return nil, err
			}
			// Reuse ordinary per-path checks, including media rights and exclusions.
			op, err := e.prepare(ctx, who, c)
			var r *result
			if err == nil {
				if (c.op == "ls" || c.op == "tree") && target.Type != "" && !target.folder() {
					r = text(target.line(c), object{"entries": []node{target}, "truncated": false})
				} else {
					r, err = op(ctx)
				}
			}
			if err != nil {
				r = failure(err)
			}
			if r.IsError {
				out.IsError = true
				out.Content = append(out.Content, &mcp.TextContent{Text: fmt.Sprintf("Path %d (match %d) failed", i+1, j+1)})
				out.Content = append(out.Content, r.Content...)
				continue
			}
			if len(items) >= 4096 {
				return nil, limit
			}
			raw, err := json.Marshal(r)
			remaining -= len(raw) + len(c.target)
			if err != nil || remaining < 0 {
				return nil, limit
			}
			data, _ := r.StructuredContent.(object)
			truncated = truncated || data["truncated"] == true || data["continued"] == true
			item := publicResult(r, true)
			if item.IsError {
				return nil, limit
			}
			items = append(items, object{"path": c.target, "result": item.StructuredContent})
			if len(c.filters) == 0 {
				if target.Type == "" || target.folder() || c.op == "cat" {
					out.Content = append(out.Content, &mcp.TextContent{Text: c.target + ":"})
				}
				out.Content = append(out.Content, r.Content...)
			} else if c.filters[0].args[0] != "jq" {
				for _, block := range r.Content {
					t, ok := block.(*mcp.TextContent)
					if !ok {
						return nil, incompatible
					}
					if body.Len() > 0 && !strings.HasSuffix(body.String(), "\n") {
						body.WriteByte('\n')
					}
					body.WriteString(t.Text)
				}
			}
		}
	}
	if out.IsError {
		return &out, nil
	}
	if len(c.filters) > 0 {
		out.Content = []mcp.Content{&mcp.TextContent{Text: body.String()}}
	}
	out.StructuredContent = object{"results": items, "truncated": truncated}
	return &out, nil
}
