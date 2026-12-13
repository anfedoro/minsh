package filesystem

import "unicode/utf8"

// decodeUTF8Replace decodes bytes as UTF-8 with Python's errors="replace"
// semantics: each invalid start byte, and each byte of an overlong, surrogate
// or out-of-range sequence, becomes U+FFFD; a continuation byte that does not
// continue a valid start byte is re-examined on its own; an incomplete
// sequence at the end becomes a single U+FFFD.
func decodeUTF8Replace(data []byte) string {
	var out []rune
	for i := 0; i < len(data); {
		b := data[i]
		switch {
		case b < 0x80:
			out = append(out, rune(b))
			i++
		case b < 0xC2:
			// 0x80-0xBF: invalid start byte; 0xC0-0xC1: overlong starts, never valid.
			out = append(out, utf8.RuneError)
			i++
		case b <= 0xF4:
			r, n := utf8.DecodeRune(data[i:])
			if r == utf8.RuneError && n == 1 {
				if i+utf8.RuneLen(rune(b)) > len(data) {
					// Incomplete sequence at end of input.
					out = append(out, utf8.RuneError)
					i = len(data)
				} else {
					// Invalid continuation byte: replace the start byte only and
					// re-examine the following byte. Out-of-range and surrogate
					// sequences fall in here byte by byte, matching Python.
					out = append(out, utf8.RuneError)
					i++
				}
				break
			}
			out = append(out, r)
			i += n
		default:
			// 0xF5-0xFF: invalid start bytes.
			out = append(out, utf8.RuneError)
			i++
		}
	}
	return string(out)
}
