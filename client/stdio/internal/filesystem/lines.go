package filesystem

import "unicode/utf8"

// splitLinesKeepEnds splits data on "\n", "\r" and "\r\n" line boundaries,
// mirroring Python bytes.splitlines(keepends=True): line terminators are
// kept, and a trailing chunk without a terminator is returned as the final
// partial line.
func splitLinesKeepEnds(data []byte) [][]byte {
	parts := make([][]byte, 0)
	start := 0
	for i := 0; i < len(data); i++ {
		c := data[i]
		if c == '\n' {
			if start <= i {
				parts = append(parts, data[start:i+1])
				start = i + 1
			}
			// start > i: this "\n" was already consumed as the second byte of
			// a preceding "\r\n".
		} else if c == '\r' {
			end := i + 1
			if i+1 < len(data) && data[i+1] == '\n' {
				end = i + 2
			}
			parts = append(parts, data[start:end])
			start = end
		}
	}
	if start < len(data) {
		parts = append(parts, data[start:])
	}
	return parts
}

// strSplitLines splits a decoded string on the full Unicode line boundaries
// used by Python str.splitlines: \n, \r, \r\n, \v, \f, \x1c, \x1d, \x1e,
// \x85, \u2028 and \u2029.
func strSplitLines(s string) []string {
	lines := make([]string, 0)
	start := 0
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch r {
		case '\n':
			if start <= i {
				lines = append(lines, s[start:i])
			}
			// start > i: this "\n" was already consumed as part of "\r\n".
			i += size
			start = i
		case '\r':
			lines = append(lines, s[start:i])
			i += size
			start = i
			if i < len(s) && s[i] == '\n' {
				i++
				start = i
			}
		case '\v', '\f', 0x1c, 0x1d, 0x1e, 0x85, 0x2028, 0x2029:
			lines = append(lines, s[start:i])
			i += size
			start = i
		default:
			i += size
		}
	}
	if start < len(s) {
		lines = append(lines, s[start:])
	}
	return lines
}
