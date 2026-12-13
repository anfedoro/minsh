package server

import (
	"bytes"
	"fmt"
	"math"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// This file renders domain results into JSON documents that are byte
// compatible with pydantic_core.to_json from the Python implementation:
// stable field order, compact separators in the structured form, two-space
// indent in the text form, Python float repr, and raw UTF-8 without HTML
// escaping.

// renderResult produces the two JSON documents for one domain result:
// compact JSON for structuredContent and pretty JSON (indent=2) for the
// TextContent block. Both use the domain model field order.
func renderResult(v any) (compact, pretty []byte, err error) {
	compact, err = renderJSON(v, false)
	if err != nil {
		return nil, nil, err
	}
	pretty, err = renderJSON(v, true)
	if err != nil {
		return nil, nil, err
	}
	return compact, pretty, nil
}

// renderJSON renders one value as a JSON document.
func renderJSON(v any, pretty bool) ([]byte, error) {
	w := &jsonWriter{pretty: pretty}
	if err := w.value(v, 0); err != nil {
		return nil, err
	}
	return w.buf.Bytes(), nil
}

type jsonWriter struct {
	buf    bytes.Buffer
	pretty bool
}

func (w *jsonWriter) indent(depth int) {
	if w.pretty {
		w.buf.WriteString(strings.Repeat("  ", depth))
	}
}

// value renders one JSON value.
func (w *jsonWriter) value(v any, depth int) error {
	switch t := v.(type) {
	case nil:
		w.buf.WriteString("null")
	case string:
		w.string(t)
	case bool:
		if t {
			w.buf.WriteString("true")
		} else {
			w.buf.WriteString("false")
		}
	case int:
		w.buf.WriteString(strconv.Itoa(t))
	case int32:
		w.buf.WriteString(strconv.FormatInt(int64(t), 10))
	case int64:
		w.buf.WriteString(strconv.FormatInt(t, 10))
	case uint64:
		w.buf.WriteString(strconv.FormatUint(t, 10))
	case float64:
		w.buf.WriteString(pythonFloat(t))
	case float32:
		w.buf.WriteString(pythonFloat(float64(t)))
	default:
		rv := reflect.ValueOf(v)
		switch rv.Kind() {
		case reflect.Ptr, reflect.Interface:
			if rv.IsNil() {
				w.buf.WriteString("null")
			} else {
				return w.value(rv.Elem().Interface(), depth)
			}
		case reflect.Slice, reflect.Array:
			return w.array(rv, depth)
		case reflect.Struct:
			return w.object(rv, depth)
		case reflect.Map:
			return w.mapValue(rv, depth)
		default:
			return fmt.Errorf("render: unsupported type %T", v)
		}
	}
	return nil
}

// object renders a struct using its JSON tag names in declaration order.
func (w *jsonWriter) object(rv reflect.Value, depth int) error {
	t := rv.Type()
	numFields := 0
	for i := 0; i < t.NumField(); i++ {
		if fieldName(t.Field(i)) != "" && !omitEmpty(t.Field(i), rv.Field(i)) {
			numFields++
		}
	}
	if numFields == 0 {
		w.buf.WriteString("{}")
		return nil
	}
	if w.pretty {
		w.buf.WriteString("{\n")
	} else {
		w.buf.WriteByte('{')
	}
	written := 0
	for i := 0; i < t.NumField(); i++ {
		field := t.Field(i)
		name := fieldName(field)
		if name == "" || omitEmpty(field, rv.Field(i)) {
			continue
		}
		if written > 0 {
			w.buf.WriteByte(',')
			if w.pretty {
				w.buf.WriteByte('\n')
			}
		}
		if w.pretty {
			w.indent(depth + 1)
		}
		w.string(name)
		if w.pretty {
			w.buf.WriteString(": ")
		} else {
			w.buf.WriteByte(':')
		}
		if err := w.value(rv.Field(i).Interface(), depth+1); err != nil {
			return err
		}
		written++
	}
	if w.pretty {
		w.buf.WriteByte('\n')
		w.indent(depth)
	}
	w.buf.WriteByte('}')
	return nil
}

// array renders a slice or array. Empty arrays render as [] in both forms.
func (w *jsonWriter) array(rv reflect.Value, depth int) error {
	n := rv.Len()
	if n == 0 {
		w.buf.WriteString("[]")
		return nil
	}
	if w.pretty {
		w.buf.WriteString("[\n")
	} else {
		w.buf.WriteByte('[')
	}
	for i := 0; i < n; i++ {
		if i > 0 {
			w.buf.WriteByte(',')
			if w.pretty {
				w.buf.WriteByte('\n')
			}
		}
		if w.pretty {
			w.indent(depth + 1)
		}
		if err := w.value(rv.Index(i).Interface(), depth+1); err != nil {
			return err
		}
	}
	if w.pretty {
		w.buf.WriteByte('\n')
		w.indent(depth)
	}
	w.buf.WriteByte(']')
	return nil
}

// mapValue renders a map with sorted keys for deterministic output.
func (w *jsonWriter) mapValue(rv reflect.Value, depth int) error {
	keys := rv.MapKeys()
	sort.Slice(keys, func(i, j int) bool {
		return fmt.Sprint(keys[i].Interface()) < fmt.Sprint(keys[j].Interface())
	})
	if len(keys) == 0 {
		w.buf.WriteString("{}")
		return nil
	}
	if w.pretty {
		w.buf.WriteString("{\n")
	} else {
		w.buf.WriteByte('{')
	}
	for i, k := range keys {
		if i > 0 {
			w.buf.WriteByte(',')
			if w.pretty {
				w.buf.WriteByte('\n')
			}
		}
		if w.pretty {
			w.indent(depth + 1)
		}
		w.string(fmt.Sprint(k.Interface()))
		if w.pretty {
			w.buf.WriteString(": ")
		} else {
			w.buf.WriteByte(':')
		}
		if err := w.value(rv.MapIndex(k).Interface(), depth+1); err != nil {
			return err
		}
	}
	if w.pretty {
		w.buf.WriteByte('\n')
		w.indent(depth)
	}
	w.buf.WriteByte('}')
	return nil
}

// fieldName returns the JSON field name from a struct tag.
func fieldName(field reflect.StructField) string {
	tag := field.Tag.Get("json")
	if tag == "" {
		return ""
	}
	name, _, _ := strings.Cut(tag, ",")
	if name == "-" {
		return ""
	}
	return name
}

func omitEmpty(field reflect.StructField, value reflect.Value) bool {
	_, options, _ := strings.Cut(field.Tag.Get("json"), ",")
	if !strings.Contains(options, "omitempty") {
		return false
	}
	switch value.Kind() {
	case reflect.Array, reflect.Map, reflect.Slice, reflect.String:
		return value.Len() == 0
	case reflect.Bool:
		return !value.Bool()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return value.Int() == 0
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return value.Uint() == 0
	case reflect.Float32, reflect.Float64:
		return value.Float() == 0
	case reflect.Interface, reflect.Ptr:
		return value.IsNil()
	}
	return false
}

// string writes a JSON string with the exact escaping of the Python
// implementation: no HTML escaping, raw UTF-8 (including U+2028 and 0x7F),
// short escapes for the common controls, and \u00XX for the rest.
func (w *jsonWriter) string(s string) {
	w.buf.WriteByte('"')
	for i := 0; i < len(s); {
		b := s[i]
		switch {
		case b == '"':
			w.buf.WriteString(`\"`)
			i++
		case b == '\\':
			w.buf.WriteString(`\\`)
			i++
		case b == 0x08:
			w.buf.WriteString(`\b`)
			i++
		case b == 0x0C:
			w.buf.WriteString(`\f`)
			i++
		case b == 0x0A:
			w.buf.WriteString(`\n`)
			i++
		case b == 0x0D:
			w.buf.WriteString(`\r`)
			i++
		case b == 0x09:
			w.buf.WriteString(`\t`)
			i++
		case b < 0x20:
			fmt.Fprintf(&w.buf, `\u00%02x`, b)
			i++
		default:
			if b < 0x80 {
				w.buf.WriteByte(b)
				i++
			} else {
				_, size := utf8.DecodeRuneInString(s[i:])
				w.buf.WriteString(s[i : i+size])
				i += size
			}
		}
	}
	w.buf.WriteByte('"')
}

// pythonFloat formats a float64 exactly like pydantic_core.to_json from the
// Python implementation: shortest round-trip digits, fixed notation for
// -5 <= E <= 15 (E is the exponent of the first significant digit),
// otherwise scientific notation with a signed exponent and no zero padding.
// Zero renders as "0.0".
func pythonFloat(f float64) string {
	if f == 0 {
		if math.Signbit(f) {
			return "-0.0"
		}
		return "0.0"
	}
	s := strconv.FormatFloat(f, 'g', -1, 64)
	var digits string
	var exp int
	if i := strings.IndexByte(s, 'e'); i >= 0 {
		mant := s[:i]
		e, _ := strconv.Atoi(s[i+1:])
		dot := strings.IndexByte(mant, '.')
		if dot >= 0 {
			digits = mant[:dot] + mant[dot+1:]
			exp = e + dot - 1
		} else {
			digits = mant
			exp = e + len(mant) - 1
		}
	} else if i := strings.IndexByte(s, '.'); i >= 0 {
		intPart, frac := s[:i], s[i+1:]
		if intPart == "0" {
			j := 0
			for j < len(frac) && frac[j] == '0' {
				j++
			}
			digits = frac[j:]
			exp = -(j + 1)
		} else {
			digits = intPart + frac
			exp = len(intPart) - 1
		}
	} else {
		digits = s
		exp = len(s) - 1
	}
	if exp >= -5 && exp <= 15 {
		if exp >= 0 {
			if exp+1 >= len(digits) {
				return digits + strings.Repeat("0", exp+1-len(digits)) + ".0"
			}
			return digits[:exp+1] + "." + digits[exp+1:]
		}
		return "0." + strings.Repeat("0", -exp-1) + digits
	}
	mant := digits[:1]
	if len(digits) > 1 {
		mant += "." + digits[1:]
	}
	if exp < 0 {
		return mant + "e-" + strconv.Itoa(-exp)
	}
	return mant + "e+" + strconv.Itoa(exp)
}
