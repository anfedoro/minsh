package shell

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
)

var optionName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]{0,63}$`)

func namesInOrder(args object) []string { return slices.Sorted(maps.Keys(args)) }

// Show one optional, bounded projection of a declared result array. Never
// follow external references or guess a field from a tool's description.
func projectionExample(data []byte) string {
	var root jsonschema.Schema
	if json.Unmarshal(data, &root) != nil || root.Type != "object" || root.Ref != "" {
		return ""
	}
	for _, key := range root.Required {
		list := root.Properties[key]
		if list == nil || list.Type != "array" || list.Ref != "" || !optionName.MatchString(key) || strings.Contains(key, "-") {
			continue
		}
		item := list.Items
		if item != nil && strings.HasPrefix(item.Ref, "#/$defs/") {
			name := strings.TrimPrefix(item.Ref, "#/$defs/")
			if !optionName.MatchString(name) {
				continue
			}
			item = root.Defs[name]
		}
		if item == nil || item.Ref != "" || item.Type != "object" {
			continue
		}
		for _, field := range []string{"name", "path", "id", "title"} {
			f := item.Properties[field]
			if f != nil && f.Ref == "" && (f.Type == "string" || f.Type == "integer") && slices.Contains(item.Required, field) {
				return fmt.Sprintf("\nTo save context when you only need %s values, append | jq '.%s[].%s' | head -3 (first 3 lines). Change -3 to the requested count. jq supports field paths, [] and zero-based indexes.", field, key, field)
			}
		}
	}
	return ""
}

// Never reflect user arguments or arbitrary schema text into an error.
func optionError(key string, field *jsonschema.Schema) error {
	if field == nil || !optionName.MatchString(key) {
		return unknownArgument
	}
	kind := field.Type
	if kind == "" {
		kind = "value"
	}
	hint := ""
	switch kind {
	case "array":
		hint = " Use a single-quoted JSON array."
		if field.Items != nil && field.Items.Type == "string" {
			kind = "array of strings"
			hint = " Use a single-quoted JSON array."
			if len(field.Items.Enum) == 0 {
				hint += " Example: '[\"value\"]'."
			} else if v, ok := field.Items.Enum[0].(string); ok && optionName.MatchString(v) {
				hint += fmt.Sprintf(" Example: '[%q]'.", v)
			}
		}
	case "object":
		hint = " Use a single-quoted JSON object."
	case "boolean":
		hint = " Use true or false."
	}
	return fmt.Errorf("invalid --%s. Expected a JSON %s.%s Check --help for constraints", key, kind, hint)
}

// Construct a small candidate, then validate the entire object. Never fetch
// external examples or use a provider's default credentials as sample data.
func sampleField(s *jsonschema.Schema, depth int) (any, bool) {
	if s == nil || depth > 3 || s.WriteOnly {
		return nil, false
	}
	if len(s.Enum) > 0 {
		return s.Enum[0], true
	}
	switch s.Type {
	case "string":
		return "example", true
	case "integer", "number":
		if s.Minimum != nil {
			return *s.Minimum, true
		}
		return 1, true
	case "boolean":
		return false, true
	case "array":
		item, ok := sampleField(s.Items, depth+1)
		return []any{item}, ok
	case "object":
		if len(s.Required) > 8 {
			return nil, false
		}
		obj := object{}
		for _, key := range s.Required {
			val, ok := sampleField(s.Properties[key], depth+1)
			if !ok {
				return nil, false
			}
			obj[key] = val
		}
		return obj, true
	}
	return nil, false
}

func example(s *jsonschema.Schema, target string) string {
	if len(target) > 512 || strings.ContainsAny(target, "'\r\n") {
		return ""
	}
	resolved, err := s.Resolve(nil)
	if err != nil {
		return ""
	}
	v, ok := sampleField(s, 0)
	args, objectOK := v.(object)
	if !ok || !objectOK {
		return ""
	}
	// Include one optional array when possible to demonstrate CLI quoting.
	for _, k := range slices.Sorted(maps.Keys(s.Properties)) {
		f := s.Properties[k]
		if _, required := args[k]; required || f == nil || (f.Type != "array" && len(args) > 0) {
			continue
		}
		if val, ok := sampleField(f, 1); ok {
			args[k] = val
			if resolved.Validate(args) == nil {
				break
			}
			delete(args, k)
			break
		}
	}
	if resolved.Validate(args) != nil {
		return ""
	}
	b, err := json.Marshal(args)
	if err != nil || len(b) > 512 {
		return ""
	}
	// Keep apostrophes inside the quoted JSON token as JSON escapes.
	return fmt.Sprintf("EXAMPLE (sample values only)\n  '%s' '%s'\n", target, strings.ReplaceAll(string(b), "'", "\\u0027"))
}
