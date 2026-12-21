package shell

import (
	"context"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"minsh/client/internal/model"
	"minsh/client/stdio/internal/filesystem"
	"minsh/client/stdio/internal/models"
)

type volume struct {
	model.Mount
	grant     map[string]string
	inherited *observedCatalog
	admission *uint64
	fs        *filesystem.Service
	svc       *service
}

func (v *volume) allowed(action string) bool { return slices.Contains(v.Permissions, action) }

func mediaKind(name string) string {
	switch strings.ToLower(path.Ext(name)) {
	case ".pdf":
		return "pdf"
	case ".jpeg", ".jpg", ".png":
		return "image"
	}
	return "read"
}

type node struct {
	Name        string   `json:"name"`
	Path        string   `json:"path"`
	Type        string   `json:"type"`
	Description string   `json:"description,omitempty"`
	Actions     []string `json:"actions,omitempty"`
	Size        *int64   `json:"size,omitempty"`
	Modified    string   `json:"modified,omitempty"`
	Online      bool     `json:"online,omitempty"`
}

func entry(dir, name, kind, desc string) node {
	n := node{Name: name, Path: path.Join(dir, name), Type: kind, Description: desc}
	n.Online = kind == "host"
	switch kind {
	case "directory", "service", "host", "job":
		n.Actions = []string{"list"}
	case "tool":
		n.Actions = []string{"read", "help", "execute"}
	case "documentation", "file":
		n.Actions = []string{"read"}
	}
	return n
}

func (v *volume) list(ctx context.Context, dir, rel string, long bool) ([]node, error) {
	if !v.can("list", rel) || v.Excluded(rel) {
		return nil, unavailable
	}
	entries, e := v.fs.Entries(ctx, rel)
	if e != nil {
		return nil, unavailable
	}
	excluded := v.ChildExclusions(rel)
	out := make([]node, 0, len(entries))
	for _, d := range entries {
		child := path.Join(rel, d.Name())
		if !component(d.Name()) || excluded(d.Name()) || !v.can("list", child) {
			continue
		}
		kind := "file"
		switch {
		case d.Type()&os.ModeSymlink != 0:
			kind = "link"
		case d.IsDir():
			kind = "directory"
		case !d.Type().IsRegular():
			continue
		}
		n := entry(dir, d.Name(), kind, "")
		if kind == "file" && !v.can(mediaKind(d.Name()), child) {
			n.Actions = nil
		}
		if long && kind != "link" {
			if info, err := v.fs.Metadata(path.Join(rel, d.Name())); err == nil {
				size := info.Size()
				n.Size = &size
				n.Modified = info.ModTime().UTC().Format("2006-01-02T15:04:05Z")
			}
		}
		out = append(out, n)
	}
	return out, nil
}

func (v *volume) cat(ctx context.Context, target, rel string, o options) (*result, error) {
	kind := mediaKind(rel)
	if v.Excluded(rel) || !v.can(kind, rel) {
		return nil, unavailable
	}
	switch kind {
	case "image":
		im, e := v.fs.ReadImage(ctx, rel, "original", o.side)
		if e != nil {
			return nil, unavailable
		}
		return &result{Content: []mcp.Content{&mcp.ImageContent{Data: im.Data, MIMEType: im.MIMEType}}, StructuredContent: im}, nil
	case "pdf":
		if len(o.pages) == 0 {
			info, e := v.fs.PDFInfo(ctx, rel, o.start, 64)
			if _, ok := e.(*filesystem.PageRangeError); ok {
				return nil, e
			}
			if e != nil {
				return nil, unavailable
			}
			return structured(info), nil
		}
		pages, e := v.fs.PDFReadPages(ctx, rel, o.format, o.pages, o.side, o.offset)
		if _, ok := e.(*filesystem.PageRangeError); ok {
			return nil, e
		}
		if e != nil {
			return nil, unavailable
		}
		metadata := object{
			"page_count":      pages.PageCount,
			"pages":           pages.Pages,
			"format":          pages.Format,
			"remaining_pages": pages.RemainingPages,
			"truncated":       len(pages.RemainingPages) > 0,
		}
		r := &result{StructuredContent: metadata}
		for _, page := range pages.Pages {
			if page.NextOffset != 0 {
				metadata["truncated"] = true
			}
			if page.Text != nil {
				r.Content = append(r.Content, &mcp.TextContent{Text: *page.Text})
			} else {
				r.Content = append(r.Content, &mcp.ImageContent{Data: page.PNG, MIMEType: "image/png"})
			}
		}
		return r, nil
	}
	req := &models.ReadRequest{Path: rel, OffsetBytes: o.offset, MaxBytes: maxText}
	if o.lineCount != 0 {
		req.OffsetLines = o.firstLine - 1
		req.LimitLines = &o.lineCount
	}
	data, e := v.fs.ReadWithContext(ctx, req)
	if e != nil || strings.ContainsRune(data.Content, 0) || strings.HasPrefix(data.Content, "%PDF-") {
		return nil, unavailable
	}
	more := data.Truncated && !data.LineLimitReached
	return text(data.Content, object{"path": target, "start_line": data.StartLine, "end_line": data.EndLine, "truncated": more, "next_offset_bytes": data.NextOffsetBytes}), nil
}
