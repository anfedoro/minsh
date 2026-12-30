// Package shell implements MINSH commands without invoking a system shell.
package shell

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	toolFailure    = errors.New("downstream tool returned an error")
	invalidGlob    = errors.New("invalid glob in path")
	unknownOutcome = errors.New("downstream tool response unavailable, outcome unknown. Check the effect before retrying")
)

type object = map[string]any

type command struct {
	op, target               string
	parts, args              []string
	paths                    []pathOperand
	input                    object
	filters                  []filter
	regex                    bool
	pipeJSON                 bool
	flags, include           string
	before, after            int
	reader                   []string
	each                     []string
	background, hidden, long bool
}

// Only path operands of ls, cat and grep consume glob metadata. All commands
// receive the original literal values, including quoted metacharacters.
type pipelineTokens struct {
	stages           [][]string
	patterns         map[[2]int]string
	asJSON, pipeJSON bool
}

// Tokenize only the MINSH grammar. Quoted data never becomes syntax again.
func lex(line string) ([]pipelineTokens, error) {
	if len(line) > 65536 || !utf8.ValidString(line) || strings.ContainsAny(line, "\x00\r\n") {
		return nil, syntax
	}
	var commands []pipelineTokens
	var patterns map[[2]int]string
	stages := [][]string{nil}
	var word, pattern strings.Builder
	var glob, redirected, lastJSON bool
	literal := func(r rune) {
		word.WriteRune(r)
		if strings.ContainsRune("*?[]-^", r) {
			pattern.WriteByte('\\')
		}
		pattern.WriteRune(r)
	}
	var quote rune
	escaped, active, quoted := false, false, false
	help, endOptions := false, false
	flush := func() {
		if active {
			i := len(stages) - 1
			arg := word.String()
			lastJSON = !quoted && arg == "--json"
			if i == 0 && len(stages[i]) > 0 && !quoted && !endOptions {
				help = help || arg == "--help"
				endOptions = arg == "--"
			}
			if glob {
				if patterns == nil {
					patterns = make(map[[2]int]string)
				}
				patterns[[2]int{i, len(stages[i])}] = pattern.String()
			}
			pattern.Reset()
			glob = false
			stages[i] = append(stages[i], arg)
			quoted = false
			word.Reset()
			active = false
		}
	}
	// A grep result may be requested as JSON before a pipe or semicolon.
	// Preserve quoted and escaped patterns, and never consume provider arguments.
	grepJSON := func() bool {
		a := stages[0]
		if !lastJSON || len(stages) != 1 || len(a) < 4 || a[0] != "grep" {
			return false
		}
		stages[0] = a[:len(a)-1]
		return true
	}
	var asJSON, pipeJSON bool
	finish := func() error {
		if len(stages[len(stages)-1]) == 0 {
			return syntax
		}
		if len(commands) >= 16 {
			return limit
		}
		name := stages[0][0]
		if help && name != "help" && (name != "nohup" || len(stages[0]) == 2) && (topics[name] != "" || strings.HasPrefix(name, "/")) {
			last := stages[0][len(stages[0])-1]
			stages[0] = []string{name, "--help"}
			if last == "--json" {
				stages[0] = append(stages[0], last)
			}
		}
		commands = append(commands, pipelineTokens{stages: stages, patterns: patterns, asJSON: asJSON, pipeJSON: pipeJSON})
		asJSON, pipeJSON = false, false
		patterns = nil
		stages = [][]string{nil}
		help, endOptions = false, false
		return nil
	}
	const discard = "2>/dev/null"
	skip := 0
	for pos, r := range line {
		if pos < skip {
			continue
		}
		if redirected {
			if r == ' ' || r == '\t' {
				continue
			}
			if r != ';' && r != '|' && !(pos > skip && strings.TrimRight(line[pos:], " \t") == "--json") {
				return nil, syntax
			}
			redirected = false
		}
		switch {
		case escaped:
			literal(r)
			escaped = false
		case r == '\\' && quote != '\'':
			quoted = true
			escaped = true
			active = true
		case quote != 0:
			if quote == r {
				quote = 0
			} else {
				literal(r)
			}
		case r == '\'' || r == '"':
			quoted = true
			quote = r
			active = true
		case r == ' ' || r == '\t':
			flush()
		case r == '2' && !active && strings.HasPrefix(line[pos:], discard):
			// Compatibility only. No stream is redirected and errors are retained.
			skip = pos + len(discard)
			if len(stages[len(stages)-1]) == 0 {
				return nil, syntax
			}
			redirected = true
		case r == '|':
			flush()
			if len(stages) == 1 {
				pipeJSON = grepJSON()
			}
			if len(stages) >= 16 || len(stages[len(stages)-1]) == 0 {
				return nil, syntax
			}
			stages = append(stages, nil)
		case r == ';':
			flush()
			asJSON = grepJSON()
			if err := finish(); err != nil {
				return nil, err
			}
		case r == '&' && strings.HasPrefix(line[pos:], "&&"):
			return nil, errors.New("use ; between independent commands. MINSH stops on the first error")
		case r == '>' && strings.HasPrefix(line[pos:], ">&1"):
			return nil, errors.New("omit 2>&1. MINSH returns errors directly")
		case strings.ContainsRune("&<>`$()", r):
			return nil, fmt.Errorf("unquoted special character '%c'. Enclose literal patterns in single quotes", r)
		case unicode.IsControl(r):
			return nil, syntax
		default:
			active = true
			glob = glob || strings.ContainsRune("*?[", r)
			pattern.WriteRune(r)
			word.WriteRune(r)
		}
	}
	flush()
	if escaped || quote != 0 {
		return nil, errors.New("unfinished quote or escape. Check matching quotes")
	}
	if len(commands) == 0 || len(stages) > 1 || len(stages[0]) > 0 {
		if err := finish(); err != nil {
			return nil, err
		}
	}
	return commands, nil
}

func parse(line string) (command, error) {
	commands, err := lex(line)
	if err != nil {
		return command{}, err
	}
	if len(commands) != 1 {
		return command{}, syntax
	}
	return parseStages(commands[0])
}

func parseStages(tokens pipelineTokens) (command, error) {
	stages := tokens.stages
	c := command{pipeJSON: tokens.pipeJSON}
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
	if stages[0][0] == "echo" && len(stages) == 1 && !c.background {
		return command{op: "echo", target: strings.Join(stages[0][1:], " ")}, nil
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
		a, err = c.operands(a)
		if err != nil {
			return c, err
		}
	}
	if len(a) == 0 {
		return c, syntax
	}
	stage := len(tokens.stages) - len(stages)
	first := len(stages[0]) - len(a)
	if c.background && stage == 0 {
		first++ // nohup was removed from stages, but not from glob positions.
	}
	if c.op == "grep" {
		if err := c.grepArguments(a, tokens.patterns, stage, first); err != nil {
			return c, err
		}
	} else {
		if err := c.setPath(a[0]); err != nil {
			return c, err
		}
		c.args = a[1:]
		if c.op == "ls" || c.op == "cat" || c.op == "tree" && strings.Contains(c.flags, "R") {
			if err := c.pathArguments(a, tokens.patterns, stage, first); err != nil {
				return c, err
			}
		}
	}
	if c.input != nil && (len(c.args) != 0 || c.long || c.hidden || c.reader != nil || c.each != nil) {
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
