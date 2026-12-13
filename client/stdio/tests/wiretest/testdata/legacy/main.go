// Exercise the original file provider protocol without publishing its tools
// on the unified client's production stdio or remote endpoints.
package main

import (
	"os"

	"minsh/client/stdio"
)

func main() {
	if len(os.Args) < 2 || os.Args[1] != "stdio" {
		os.Exit(2)
	}
	os.Args = os.Args[1:]
	stdio.Run()
}
