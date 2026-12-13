package filesystem

import (
	"encoding/json"
	"unicode/utf8"
)

// Allow room for the MCP envelope, metadata and Mux framing. MINSH returns
// both structured JSON and an escaped, indented text rendering of each item.
const pageBudget = 176 * 1024

func pageCost(item any) int {
	pretty, err := json.MarshalIndent(item, "    ", "  ")
	if err != nil {
		panic(err) // Only JSON domain models are passed here.
	}
	quoted, err := json.Marshal(string(pretty))
	if err != nil {
		panic(err)
	}
	return 2*len(quoted) + 32
}

// runeBoundary moves a cut inside a valid UTF-8 rune to its first byte.
func runeBoundary(data []byte, cut int) int {
	if cut == len(data) || utf8.RuneStart(data[cut]) {
		return cut
	}
	for i := cut - 1; i >= max(0, cut-3); i-- {
		_, size := utf8.DecodeRune(data[i:])
		if i+size > cut {
			return i
		}
	}
	return cut
}
