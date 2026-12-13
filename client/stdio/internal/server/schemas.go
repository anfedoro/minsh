// Machine Shell v0 tool schemas. These schemas are owned by the Go contract.
package server

import "encoding/json"

var toolOrder = []string{
	"image.read",
	"pdf.info",
	"pdf.read_pages",
	"fs.read",
	"fs.list",
	"search.text",
	"fs.write",
	"fs.apply_edit",
	"proc.run",
}

var toolDescriptions = map[string]string{
	"pdf.info":       "Inspect a project PDF before reading it. Returns the total page count and page dimensions in PDF points (1/72 inch). Pages start at 1. Pass next_page as start_page for more dimensions. Input must fit max_file_bytes.",
	"pdf.read_pages": "Read 1 to 8 selected PDF pages in the requested order. Use pdf.info for page numbers. Text mode returns the embedded text layer, up to 2048 characters per page. For more, request that page alone with next_offset_chars as offset_chars. For scans or layout, set format=image to get one native PNG per returned page. max_side controls the longest side in pixels (default 1024, maximum 2048). If remaining_pages is present, request those pages next. If a single page exceeds 160 KiB, lower max_side.",
	"image.read":     "View a PNG or JPEG (including .jpg) as native MCP image content. Default original returns the exact file if it fits. For a preview set max_side (try 192 if too large). Omit max_side for original resolution. Resize preserves aspect ratio and never enlarges the image. Set format=png to return decoded pixels as PNG. Output limit 160 KiB, input limit 16 megapixels and max_file_bytes. Use pdf.read_pages for PDF. Other inputs require external conversion.",
	"fs.read":        "Read bounded UTF-8 text. Paths are project-relative or absolute inside the allowed temporary directory. When truncated, pass next_offset_bytes as offset_bytes with the same arguments for the next page. Stop whenever enough data is available. Compare sha256 across pages. Zero limits return no continuation. If Mux reports MESSAGE_TOO_LARGE, lower max_bytes.",
	"fs.list":        "List entries in deterministic name order. Paths are project-relative or absolute inside the allowed temporary directory. When truncated, pass next_offset as offset with the same directory and filters to continue. A zero limit returns no continuation. Directory changes may shift offsets. If Mux reports MESSAGE_TOO_LARGE, lower limit.",
	"search.text":    "Search project or allowed temporary text using RE2. When truncated with next_offset, pass it as offset with the same query to continue. Pages rescan the current tree. Truncation without next_offset means a scan limit was reached or max_results was zero. For a preview match, use fs.read at its path with offset_lines = line - 1 to read the full line. If Mux reports MESSAGE_TOO_LARGE, lower max_results or context.",
	"fs.write":       "Create or hash-guardedly replace a UTF-8 file atomically inside an allowed root.",
	"fs.apply_edit":  "Apply one optimistic-concurrency checked textual file edit atomically inside an allowed root.",
	"proc.run":       "Run one direct-argv process without a shell and return bounded output.",
}

var toolAnnotations = map[string]struct {
	ReadOnly, Destructive, Idempotent, OpenWorld bool
}{
	"pdf.info":       {ReadOnly: true, Idempotent: true},
	"pdf.read_pages": {ReadOnly: true, Idempotent: true},
	"image.read":     {ReadOnly: true, Idempotent: true},
	"fs.read": {
		ReadOnly:    true,
		Destructive: false,
		Idempotent:  true,
		OpenWorld:   false,
	},
	"fs.list": {
		ReadOnly:    true,
		Destructive: false,
		Idempotent:  true,
		OpenWorld:   false,
	},
	"search.text": {
		ReadOnly:    true,
		Destructive: false,
		Idempotent:  true,
		OpenWorld:   false,
	},
	"fs.write": {
		ReadOnly:    false,
		Destructive: true,
		Idempotent:  false,
		OpenWorld:   false,
	},
	"fs.apply_edit": {
		ReadOnly:    false,
		Destructive: true,
		Idempotent:  false,
		OpenWorld:   false,
	},
	"proc.run": {
		ReadOnly:    false,
		Destructive: true,
		Idempotent:  false,
		OpenWorld:   false,
	},
}

var fsreadInputSchema = json.RawMessage(`{"properties":{"path":{"title":"Path","type":"string"},"offset_lines":{"default":0,"title":"Offset Lines","type":"integer"},"limit_lines":{"anyOf":[{"type":"integer"},{"type":"null"}],"default":null,"title":"Limit Lines"},"max_bytes":{"default":65536,"title":"Max Bytes","type":"integer"},"offset_bytes":{"type":"integer","minimum":0,"description":"Zero-based byte offset in the file."}},"required":["path"],"type":"object","title":"fs_readArguments"}`)

var fsreadOutputSchema = json.RawMessage(`{"properties":{"path":{"title":"Path","type":"string"},"content":{"title":"Content","type":"string"},"start_line":{"title":"Start Line","type":"integer"},"end_line":{"title":"End Line","type":"integer"},"size_bytes":{"title":"Size Bytes","type":"integer"},"sha256":{"title":"Sha256","type":"string"},"returned_bytes":{"title":"Returned Bytes","type":"integer"},"truncated":{"title":"Truncated","type":"boolean"},"next_offset_bytes":{"type":"integer","minimum":0,"description":"When present, use this offset to request the next page."}},"required":["path","content","start_line","end_line","size_bytes","sha256","returned_bytes","truncated"],"type":"object","additionalProperties":false,"description":"Return a file snapshot and the selected line range.","title":"ReadResult"}`)

var fslistInputSchema = json.RawMessage(`{"properties":{"path":{"default":".","title":"Path","type":"string"},"show_hidden":{"default":false,"title":"Show Hidden","type":"boolean"},"limit":{"default":1000,"title":"Limit","type":"integer"},"offset":{"type":"integer","minimum":0,"description":"Number of matching entries to skip."}},"type":"object","title":"fs_listArguments"}`)

var fslistOutputSchema = json.RawMessage(`{"properties":{"path":{"title":"Path","type":"string"},"entries":{"items":{"$ref":"#/$defs/ListEntry"},"title":"Entries","type":"array"},"truncated":{"title":"Truncated","type":"boolean"},"next_offset":{"type":"integer","minimum":0,"description":"When present, use this offset to request the next page."}},"required":["path","entries","truncated"],"type":"object","$defs":{"ListEntry":{"additionalProperties":false,"description":"Describe the minimum metadata needed for one directory entry.","properties":{"name":{"title":"Name","type":"string"},"type":{"enum":["file","directory","symlink"],"title":"Type","type":"string"},"size_bytes":{"anyOf":[{"type":"integer"},{"type":"null"}],"default":null,"title":"Size Bytes"}},"required":["name","type"],"title":"ListEntry","type":"object"}},"additionalProperties":false,"description":"Return a deterministic bounded directory listing.","title":"ListResult"}`)

var searchtextInputSchema = json.RawMessage(`{"properties":{"pattern":{"title":"Pattern","type":"string"},"root":{"default":".","title":"Root","type":"string"},"include":{"anyOf":[{"items":{"type":"string"},"type":"array"},{"type":"null"}],"default":null,"title":"Include"},"exclude":{"anyOf":[{"items":{"type":"string"},"type":"array"},{"type":"null"}],"default":null,"title":"Exclude"},"case_sensitive":{"default":true,"title":"Case Sensitive","type":"boolean"},"context":{"default":0,"title":"Context","type":"integer"},"max_results":{"default":100,"title":"Max Results","type":"integer"},"offset":{"type":"integer","minimum":0,"description":"Number of matching entries to skip."}},"required":["pattern"],"type":"object","title":"search_textArguments"}`)

var searchtextOutputSchema = json.RawMessage(`{"properties":{"matches":{"items":{"$ref":"#/$defs/SearchMatch"},"title":"Matches","type":"array"},"truncated":{"title":"Truncated","type":"boolean"},"next_offset":{"type":"integer","minimum":0,"description":"When present, use this offset to request the next page."}},"required":["matches","truncated"],"type":"object","$defs":{"SearchMatch":{"additionalProperties":false,"description":"Return one workspace-relative text match and requested context.","properties":{"path":{"title":"Path","type":"string"},"line":{"title":"Line","type":"integer"},"text":{"title":"Text","type":"string"},"context_before":{"items":{"type":"string"},"title":"Context Before","type":"array"},"context_after":{"items":{"type":"string"},"title":"Context After","type":"array"},"preview":{"type":"boolean","description":"Text or context shortened to fit this page."}},"required":["path","line","text"],"title":"SearchMatch","type":"object"}},"additionalProperties":false,"description":"Return bounded search matches with explicit truncation state.","title":"SearchResult"}`)

var fswriteInputSchema = json.RawMessage(`{"properties":{"path":{"title":"Path","type":"string"},"content":{"title":"Content","type":"string"},"expected_sha256":{"anyOf":[{"type":"string"},{"type":"null"}],"default":null,"title":"Expected Sha256"},"create_parents":{"default":false,"title":"Create Parents","type":"boolean"}},"required":["path","content"],"type":"object","title":"fs_writeArguments"}`)

var fswriteOutputSchema = json.RawMessage(`{"properties":{"path":{"title":"Path","type":"string"},"before_sha256":{"anyOf":[{"type":"string"},{"type":"null"}],"title":"Before Sha256"},"after_sha256":{"title":"After Sha256","type":"string"},"bytes_written":{"title":"Bytes Written","type":"integer"},"status":{"enum":["created","replaced"],"title":"Status","type":"string"}},"required":["path","before_sha256","after_sha256","bytes_written","status"],"type":"object","additionalProperties":false,"description":"Return hashes and byte count for one atomic file mutation.","title":"WriteResult"}`)

var fsapplyeditInputSchema = json.RawMessage(`{"properties":{"path":{"title":"Path","type":"string"},"expected_sha256":{"title":"Expected Sha256","type":"string"},"old_text":{"title":"Old Text","type":"string"},"new_text":{"title":"New Text","type":"string"},"replace_all":{"default":false,"title":"Replace All","type":"boolean"}},"required":["path","expected_sha256","old_text","new_text"],"type":"object","title":"fs_apply_editArguments"}`)

var fsapplyeditOutputSchema = json.RawMessage(`{"properties":{"path":{"title":"Path","type":"string"},"before_sha256":{"title":"Before Sha256","type":"string"},"after_sha256":{"title":"After Sha256","type":"string"},"replacements":{"title":"Replacements","type":"integer"},"start_line":{"title":"Start Line","type":"integer"},"end_line":{"title":"End Line","type":"integer"}},"required":["path","before_sha256","after_sha256","replacements","start_line","end_line"],"type":"object","additionalProperties":false,"description":"Return hashes, replacement count, and changed line range.","title":"ApplyEditResult"}`)

var procrunInputSchema = json.RawMessage(`{"properties":{"argv":{"items":{"type":"string"},"title":"Argv","type":"array"},"cwd":{"default":".","title":"Cwd","type":"string"},"env":{"anyOf":[{"additionalProperties":{"type":"string"},"type":"object"},{"type":"null"}],"default":null,"title":"Env"},"stdin":{"anyOf":[{"type":"string"},{"type":"null"}],"default":null,"title":"Stdin"},"timeout":{"anyOf":[{"type":"number"},{"type":"null"}],"default":null,"title":"Timeout"},"stdout_limit":{"default":1048576,"title":"Stdout Limit","type":"integer"},"stderr_limit":{"default":1048576,"title":"Stderr Limit","type":"integer"}},"required":["argv"],"type":"object","title":"proc_runArguments"}`)

var procrunOutputSchema = json.RawMessage(`{"properties":{"stdout":{"title":"Stdout","type":"string"},"stderr":{"title":"Stderr","type":"string"},"exit_code":{"anyOf":[{"type":"integer"},{"type":"null"}],"title":"Exit Code"},"outcome":{"enum":["exit","timeout"],"title":"Outcome","type":"string"},"duration_ms":{"title":"Duration Ms","type":"number"},"stdout_bytes":{"title":"Stdout Bytes","type":"integer"},"stderr_bytes":{"title":"Stderr Bytes","type":"integer"},"stdout_truncated":{"title":"Stdout Truncated","type":"boolean"},"stderr_truncated":{"title":"Stderr Truncated","type":"boolean"}},"required":["stdout","stderr","exit_code","outcome","duration_ms","stdout_bytes","stderr_bytes","stdout_truncated","stderr_truncated"],"type":"object","additionalProperties":false,"description":"Return one bounded process result with platform-neutral outcome names.","title":"ProcessResult"}`)

var telemetrySchema = map[string]any{"additionalProperties": false, "type": "object", "properties": map[string]any{
	"duration_ms": map[string]any{"type": "number"}, "entries_visited": map[string]any{"type": "integer"},
	"entries_returned": map[string]any{"type": "integer"}, "files_visited": map[string]any{"type": "integer"},
	"files_scanned": map[string]any{"type": "integer"}, "bytes_scanned": map[string]any{"type": "integer"},
	"lines_scanned": map[string]any{"type": "integer"}, "matches_returned": map[string]any{"type": "integer"},
	"stdout_bytes": map[string]any{"type": "integer"}, "stderr_bytes": map[string]any{"type": "integer"},
}}

// withRequiredProject extends a built-in tool schema for per-call project selection.
func withRequiredProject(raw json.RawMessage) json.RawMessage {
	var schema map[string]any
	if err := json.Unmarshal(raw, &schema); err != nil {
		panic(err)
	}
	props := schema["properties"].(map[string]any)
	props["project"] = map[string]any{
		"type": "string", "minLength": 1,
		"description": "Existing project directory below the configured access root, relative to that root or absolute on this host. File paths are relative to this project.",
	}
	required, _ := schema["required"].([]any)
	schema["required"] = append(required, "project")
	data, err := json.Marshal(schema)
	if err != nil {
		panic(err)
	}
	return data
}

func withTelemetryInput(raw json.RawMessage) json.RawMessage {
	var schema map[string]any
	if json.Unmarshal(raw, &schema) != nil {
		return raw
	}
	props, _ := schema["properties"].(map[string]any)
	if props == nil {
		props = map[string]any{}
		schema["properties"] = props
	}
	props["telemetry"] = map[string]any{"default": false, "type": "boolean"}
	b, err := json.Marshal(schema)
	if err != nil {
		return raw
	}
	return b
}

func withTelemetryOutput(raw json.RawMessage, process bool) json.RawMessage {
	return withTelemetry(raw, process)
}

func withTelemetry(raw json.RawMessage, process bool) json.RawMessage {
	var schema map[string]any
	if err := json.Unmarshal(raw, &schema); err != nil {
		return raw
	}
	props, _ := schema["properties"].(map[string]any)
	if props == nil {
		props = map[string]any{}
		schema["properties"] = props
	}
	props["telemetry"] = map[string]any{"default": false, "type": "boolean"}
	if process {
		delete(props, "duration_ms")
		delete(props, "stdout_bytes")
		delete(props, "stderr_bytes")
		if required, ok := schema["required"].([]any); ok {
			filtered := make([]any, 0, len(required))
			for _, value := range required {
				if value != "duration_ms" && value != "stdout_bytes" && value != "stderr_bytes" {
					filtered = append(filtered, value)
				}
			}
			schema["required"] = filtered
		}
	}
	if _, ok := schema["additionalProperties"]; ok { /* preserve output strictness */
	}
	if raw, ok := schema["properties"].(map[string]any); ok {
		_ = raw
	}
	if process || schema["title"] != nil {
		props["telemetry"] = map[string]any{"$ref": "#/$defs/Telemetry"}
		defs, _ := schema["$defs"].(map[string]any)
		if defs == nil {
			defs = map[string]any{}
			schema["$defs"] = defs
		}
		defs["Telemetry"] = telemetrySchema
	}
	b, err := json.Marshal(schema)
	if err != nil {
		return raw
	}
	return b
}

var imageInputSchema = json.RawMessage(`{"type":"object","properties":{"path":{"type":"string","description":"Project-relative PNG or JPEG file, or an allowed absolute temporary path."},"format":{"type":"string","enum":["original","png"],"default":"original"},"max_side":{"type":"integer","minimum":1,"description":"Fit within this many pixels on the longest side, preserving aspect ratio. Omit for full resolution."}},"required":["path"]}`)
var imageOutputSchema = json.RawMessage(`{"type":"object","title":"ImageResult","properties":{"mime_type":{"type":"string"},"width":{"type":"integer"},"height":{"type":"integer"}},"required":["mime_type","width","height"],"additionalProperties":false}`)

var pdfInfoInputSchema = json.RawMessage(`{
  "type":"object","required":["path"],"properties":{
    "path":{"type":"string","description":"Project-relative PDF file or an allowed absolute temporary path."},
    "start_page":{"type":"integer","minimum":1,"default":1},
    "limit":{"type":"integer","minimum":1,"maximum":64,"default":32}
  }
}`)
var pdfInfoOutputSchema = json.RawMessage(`{
  "type":"object","title":"PDFInfo","additionalProperties":false,"required":["page_count","pages"],"properties":{
    "page_count":{"type":"integer"},"next_page":{"type":"integer"},
    "pages":{"type":"array","items":{"type":"object","required":["page","width_pt","height_pt"],"properties":{
      "page":{"type":"integer"},"width_pt":{"type":"number"},"height_pt":{"type":"number"}
    }}}
  }
}`)
var pdfPagesInputSchema = json.RawMessage(`{
  "type":"object","required":["path","pages"],"properties":{
    "path":{"type":"string","description":"Project-relative PDF file or an allowed absolute temporary path."},
    "pages":{"type":"array","minItems":1,"maxItems":8,"items":{"type":"integer","minimum":1}},
    "format":{"type":"string","enum":["text","image"],"default":"text"},
    "max_side":{"type":"integer","minimum":1,"maximum":2048,"description":"Image mode only. Longest side in pixels, default 1024."},
    "offset_chars":{"type":"integer","minimum":0,"description":"Single text page only. Pass its next_offset_chars to continue."}
  }
}`)
var pdfPagesOutputSchema = json.RawMessage(`{
  "type":"object","title":"PDFPages","additionalProperties":false,"required":["format","pages"],"properties":{
    "format":{"enum":["text","image"]},"remaining_pages":{"type":"array","items":{"type":"integer"}},
    "pages":{"type":"array","items":{"type":"object","required":["page"],"properties":{
      "page":{"type":"integer"},"text":{"type":"string"},"next_offset_chars":{"type":"integer"},
      "width":{"type":"integer"},"height":{"type":"integer"}
    }}}
  }
}`)
