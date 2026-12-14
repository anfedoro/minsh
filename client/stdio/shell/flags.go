package shell

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Parse flags only before the virtual path. Once an operand begins, its
// contents (including a leading dash in a grep pattern) are data.
func (c *command) operands(a []string) ([]string, error) {
	switch c.op {
	case "find":
		for i := 1; i < len(a); i += 2 {
			if a[i] != "-exec" {
				continue
			}
			if len(a) < i+4 || a[len(a)-1] != ";" {
				return nil, errors.New("use find PATH -exec grep {} PATTERN \\;")
			}
			c.each = a[i+1 : len(a)-1]
			if _, err := eachTransform(c.each); err != nil {
				return nil, err
			}
			a = a[:i]
			break
		}
		return a, nil
	case "kill":
		return a, nil
	case "head", "tail", "wc", "sed", "diff":
		if len(a) == 0 || c.input != nil {
			return nil, syntax
		}
		c.reader = append([]string{c.op}, a[:len(a)-1]...)
		if c.op == "diff" {
			if len(a) != 2 {
				return nil, syntax
			}
			c.reader = []string{"diff", a[1]}
			return a[:1], nil
		}
		return a[len(a)-1:], nil
	case "ls", "tree", "grep", "cat":
	default:
		return nil, syntax
	}
	allowed := map[string]string{"ls": "alhRtS", "tree": "ad", "cat": "n", "grep": "Ernivcl"}[c.op]
	usage := syntax
	if c.op == "grep" {
		msg, _, _ := strings.Cut(topics["grep"], "\n")
		usage = errors.New(msg)
	}
	depth := ""
	for len(a) > 0 && strings.HasPrefix(a[0], "-") {
		arg := a[0]
		a = a[1:]
		if arg == "--" {
			break
		}
		if c.op == "tree" && arg == "-L" {
			if len(a) == 0 || depth != "" {
				return nil, syntax
			}
			depth, a = a[0], a[1:]
			continue
		}
		if c.op == "grep" && len(arg) >= 2 && strings.ContainsAny(arg[1:2], "ABC") {
			s := arg[2:]
			if s == "" && len(a) > 0 {
				s, a = a[0], a[1:]
			}
			n, err := number(s)
			if err != nil || n > 1000 {
				return nil, usage
			}
			if arg[1] != 'A' {
				c.before = n
			}
			if arg[1] != 'B' {
				c.after = n
			}
			continue
		}
		if len(arg) < 2 {
			return nil, usage
		}
		for _, f := range arg[1:] {
			if !strings.ContainsRune(allowed, f) || strings.ContainsRune(c.flags, f) {
				return nil, usage
			}
			c.flags += string(f)
		}
	}
	if c.op == "grep" {
		c.regex = strings.Contains(c.flags, "E")
		if len(a) > 2 && !slices.Contains([]string{"--limit", "--cursor", "--depth", "-limit", "-cursor", "-depth"}, a[2]) {
			return nil, usage
		}
		if len(a) < 1 || strings.Contains(c.flags, "c") && strings.Contains(c.flags, "l") {
			return nil, usage
		}
		if !strings.HasPrefix(a[0], "/") {
			if len(a) < 2 || !strings.HasPrefix(a[1], "/") {
				return nil, usage
			}
			a[0], a[1] = a[1], a[0]
		}
	} else if c.op == "tree" {
		if depth != "" {
			a = append(a, "--depth", depth)
		}
		c.hidden = strings.Contains(c.flags, "a")
	} else if c.op == "ls" {
		c.hidden = strings.Contains(c.flags, "a")
		c.long = strings.Contains(c.flags, "l")
		if strings.Contains(c.flags, "R") {
			c.op = "tree"
		}
	} else if strings.Contains(c.flags, "n") {
		c.reader = []string{"cat", "-n"}
	}
	return a, nil
}

func sortNodes(nodes []node, flags string) {
	size := func(n node) int64 {
		if n.Size == nil {
			return -1
		}
		return *n.Size
	}
	slices.SortFunc(nodes, func(a, b node) int {
		if strings.Contains(flags, "S") && size(a) != size(b) {
			return cmp.Compare(size(b), size(a))
		}
		if strings.Contains(flags, "t") && a.Modified != b.Modified {
			return strings.Compare(b.Modified, a.Modified)
		}
		return strings.Compare(a.Name, b.Name)
	})
}

func displaySize(n int64, human bool) string {
	if !human || n < 1024 {
		return strconv.FormatInt(n, 10)
	}
	f := float64(n)
	for _, unit := range "KMGTPE" {
		f /= 1024
		if f < 1024 {
			return fmt.Sprintf("%.1f%c", f, unit)
		}
	}
	return strconv.FormatInt(n, 10)
}

type findTest struct {
	op          string
	value, unit int64
}

func findNumber(s string, size bool) (findTest, error) {
	t := findTest{unit: 1}
	if s == "" {
		return t, syntax
	}
	if s[0] == '+' || s[0] == '-' {
		t.op, s = s[:1], s[1:]
	}
	if size && len(s) > 0 {
		t.unit = 512
		if u := map[byte]int64{'c': 1, 'b': 512, 'k': 1024, 'M': 1 << 20, 'G': 1 << 30}[s[len(s)-1]]; u != 0 {
			t.unit = u
			s = s[:len(s)-1]
		}
	}
	n, err := strconv.ParseUint(s, 10, 60)
	if err != nil {
		return t, errors.New("use -size [+|-]N[c|b|k|M|G] or -mtime [+|-]DAYS")
	}
	t.value = int64(n)
	return t, nil
}
func (t findTest) matches(n int64) bool {
	switch t.op {
	case "+":
		return n > t.value
	case "-":
		return n < t.value
	default:
		return n == t.value
	}
}
func (o options) matchesInfo(n node) bool {
	if o.size != "" {
		t, _ := findNumber(o.size, true)
		if n.Size == nil || !t.matches((*n.Size+t.unit-1)/t.unit) {
			return false
		}
	}
	if o.age != "" {
		t, _ := findNumber(o.age, false)
		modified, err := time.Parse(time.RFC3339, n.Modified)
		if err != nil || !t.matches(int64(time.Since(modified)/(24*time.Hour))) {
			return false
		}
	}
	return true
}
