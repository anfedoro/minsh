// Package shell implements MINSH commands without invoking a system shell.
package shell

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	syntax         = errors.New("invalid command or arguments")
	unavailable    = errors.New("object unavailable or access denied")
	limit          = errors.New("operation limit exceeded")
	changed        = errors.New("catalog or policy changed")
	incompatible   = errors.New("incompatible pipeline data")
	downstream     = errors.New("service unavailable or invalid response")
	unknownOutcome = errors.New("downstream tool response unavailable, outcome unknown. Check the effect before retrying")
)

type object = map[string]any

type command struct {
	op, target               string
	parts, args              []string
	input                    object
	filters                  []filter
	regex                    bool
	background, hidden, long bool
}

// Tokenize only the MINSH grammar. Quoted data never becomes syntax again.
func lex(line string) ([][]string, error) {
	if len(line) > 65536 || !utf8.ValidString(line) || strings.ContainsAny(line, "\x00\r\n") {
		return nil, syntax
	}
	stages := [][]string{nil}
	var word strings.Builder
	var quote rune
	escaped, active := false, false
	flush := func() {
		if active {
			i := len(stages) - 1
			stages[i] = append(stages[i], word.String())
			word.Reset()
			active = false
		}
	}
	for _, r := range line {
		switch {
		case escaped:
			word.WriteRune(r)
			escaped = false
		case r == '\\' && quote != '\'':
			escaped = true
			active = true
		case quote != 0:
			if quote == r {
				quote = 0
			} else {
				word.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote = r
			active = true
		case r == ' ' || r == '\t':
			flush()
		case r == '|':
			flush()
			if len(stages) >= 16 || len(stages[len(stages)-1]) == 0 {
				return nil, syntax
			}
			stages = append(stages, nil)
		case strings.ContainsRune(";&<>`$()", r):
			return nil, fmt.Errorf("unquoted special character '%c'. Enclose literal patterns in single quotes", r)
		case unicode.IsControl(r):
			return nil, syntax
		default:
			active = true
			word.WriteRune(r)
		}
	}
	flush()
	if escaped || quote != 0 {
		return nil, errors.New("unfinished quote or escape. Check matching quotes")
	}
	if len(stages[len(stages)-1]) == 0 {
		return nil, syntax
	}
	return stages, nil
}

func parse(line string) (command, error) {
	var c command
	stages, err := lex(line)
	if err != nil {
		return c, err
	}
	topic, err := helpTopic(stages)
	if err != nil {
		return c, err
	}
	if topic != "" {
		return command{op: "help", target: topic}, nil
	}
	if stages[0][0] == "nohup" {
		c.background = true
		stages[0] = stages[0][1:]
		if len(stages[0]) == 0 {
			return c, syntax
		}
	}
	if stages[0][0] == "echo" {
		if len(stages) < 2 || len(stages[0]) != 2 {
			return c, syntax
		}
		c.input, err = jsonObject(stages[0][1])
		if err != nil {
			return c, err
		}
		stages = stages[1:]
	}
	a := stages[0]
	if strings.HasPrefix(a[0], "/") {
		c.op = "tool"
	} else {
		c.op = a[0]
		a = a[1:]
		switch c.op {
		case "ls", "tree", "find", "grep", "cat", "kill":
		default:
			return c, syntax
		}
		if c.op == "grep" && len(a) > 0 && a[0] == "-E" {
			c.regex = true
			a = a[1:]
		}
		if c.op == "grep" && (len(a) == 0 || !strings.HasPrefix(a[0], "/")) {
			usage, _, _ := strings.Cut(topics["grep"], "\n")
			return c, errors.New(usage)
		}
		if c.op == "ls" && len(a) > 0 && strings.HasPrefix(a[0], "-") {
			switch a[0] {
			case "-a", "-l", "-la", "-al":
			default:
				return c, syntax
			}
			c.hidden = strings.Contains(a[0], "a")
			c.long = strings.Contains(a[0], "l")
			a = a[1:]
		}
	}
	if len(a) == 0 || len(a[0]) > 4096 || !strings.HasPrefix(a[0], "/") || strings.Contains(a[0], "\\") || strings.Contains(a[0], "//") {
		return c, syntax
	}
	c.target = strings.TrimSuffix(a[0], "/")
	if c.target == "" {
		c.target = "/"
	}
	if path.Clean(c.target) != c.target {
		return c, syntax
	}
	if c.target != "/" {
		c.parts = strings.Split(c.target[1:], "/")
		if len(c.parts) > 128 {
			return c, limit
		}
		for _, s := range c.parts {
			if !component(s) {
				return c, syntax
			}
		}
	}
	c.args = a[1:]
	if c.input != nil && (len(c.args) != 0 || c.long || c.hidden) {
		return c, syntax
	}
	c.filters, err = compileFilters(stages[1:])
	if err != nil {
		return c, err
	}
	if c.op == "kill" && (c.background || len(c.filters) != 0) {
		return c, syntax
	}
	return c, nil
}

func component(s string) bool {
	return s != "" && s != "." && s != ".." && utf8.ValidString(s) && !strings.ContainsAny(s, "/\\") && strings.IndexFunc(s, unicode.IsControl) < 0
}

// Decode tokens explicitly so a duplicate key cannot override an earlier value.
func readJSON(d *json.Decoder, depth int) (any, error) {
	if depth > 64 {
		return nil, limit
	}
	t, e := d.Token()
	if e != nil {
		return nil, syntax
	}
	switch t {
	case json.Delim('{'):
		v := object{}
		for d.More() {
			k, e := d.Token()
			key, ok := k.(string)
			if e != nil || !ok {
				return nil, syntax
			}
			if _, exists := v[key]; exists {
				return nil, syntax
			}
			x, e := readJSON(d, depth+1)
			if e != nil {
				return nil, e
			}
			v[key] = x
		}
		if end, e := d.Token(); e != nil || end != json.Delim('}') {
			return nil, syntax
		}
		return v, nil
	case json.Delim('['):
		var v = []any{}
		for d.More() {
			x, e := readJSON(d, depth+1)
			if e != nil {
				return nil, e
			}
			v = append(v, x)
		}
		if end, e := d.Token(); e != nil || end != json.Delim(']') {
			return nil, syntax
		}
		return v, nil
	}
	return t, nil
}

func jsonValue(s string) (any, error) {
	d := json.NewDecoder(strings.NewReader(s))
	d.UseNumber()
	v, e := readJSON(d, 0)
	if e != nil {
		return nil, e
	}
	if _, e = d.Token(); e != io.EOF {
		return nil, syntax
	}
	return v, nil
}
func jsonObject(s string) (object, error) {
	v, e := jsonValue(s)
	m, ok := v.(object)
	if e != nil || !ok {
		return nil, syntax
	}
	return m, nil
}
