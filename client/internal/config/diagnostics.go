package config

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/BurntSushi/toml"
)

// Parser messages and LastKey may contain credentials, environment names,
// or entire input lines. Return only positions and fixed descriptions.
func tomlDiagnostic(data []byte, err error) error {
	var syntax toml.ParseError
	if errors.As(err, &syntax) {
		offset := min(max(syntax.Position.Start, 0), len(data))
		// The lexer includes whitespace before a trailing token in its span.
		if strings.HasPrefix(syntax.Message, "expected a top-level item") {
			for offset < len(data) && (data[offset] == ' ' || data[offset] == '\t') {
				offset++
			}
		}
		start := bytes.LastIndexByte(data[:offset], '\n') + 1
		line := bytes.Count(data[:offset], []byte{'\n'}) + 1
		column := utf8.RuneCount(data[start:offset]) + 1
		return fmt.Errorf("invalid client TOML at line %d, column %d: %s", line, column, syntaxHint(syntax.Message))
	}

	// BurntSushi returns a plain error for mismatches with Go field types.
	// Keep its numeric line and translate only known schema types.
	var line int
	message := err.Error()
	where := ""
	if n, _ := fmt.Sscanf(message, "toml: line %d", &line); n == 1 && line > 0 {
		where = fmt.Sprintf(" at line %d", line)
	}
	hint := "check the field type and table structure"
	if _, typ, ok := strings.Cut(message, "destination has type "); ok {
		switch typ {
		case "slice":
			hint = "expected an array in square brackets"
		case "string":
			hint = "expected a quoted string"
		case "bool":
			hint = "expected true or false without quotes"
		case "int", "int64":
			hint = "expected an integer"
		}
	}
	return fmt.Errorf("invalid client TOML%s: %s", where, hint)
}

func syntaxHint(msg string) string {
	switch {
	case strings.Contains(msg, "already been defined"):
		return "duplicate key or table"
	case strings.Contains(msg, "escape") || strings.Contains(msg, "hexadecimal"):
		return "invalid string escape; use single quotes around literal Windows paths"
	case strings.Contains(msg, "array terminator"):
		return "expected a comma or closing ] in the array"
	case strings.Contains(msg, "end of table"):
		return "check the closing brackets of the table header"
	case strings.Contains(msg, "expected '.' or '='") || strings.Contains(msg, "key separator"):
		return "expected a key followed by =; check for a stray bracket"
	case strings.Contains(msg, "strings cannot contain newlines") || strings.HasPrefix(msg, `unexpected EOF; expected '"`) || strings.HasPrefix(msg, `unexpected EOF; expected "'`):
		return "unterminated string"
	case strings.HasPrefix(msg, "expected a top-level item"):
		return "unexpected text after the value; check for a stray bracket or missing newline"
	case strings.HasPrefix(msg, "unexpected EOF"):
		return "unexpected end of file; check for a missing value, closing quote or bracket"
	case strings.Contains(msg, "expected value"):
		return "expected a TOML value; put string values in quotes"
	case strings.Contains(msg, "UTF-8"):
		return "invalid UTF-8"
	default:
		return "check TOML syntax near this position"
	}
}
