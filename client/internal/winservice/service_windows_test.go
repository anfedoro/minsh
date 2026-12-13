//go:build windows

package winservice

import "testing"

func TestQuoteWindowsCommandLineArguments(t *testing.T) {
	tests := []struct{ input, want string }{
		{"", `""`},
		{"C:\\Program Files\\MCP\\client.exe", `"C:\Program Files\MCP\client.exe"`},
		{`C:\\path with space\\`, `"C:\\path with space\\\\"`},
		{`say "hello"`, `"say \"hello\""`},
		{"simple", "simple"},
	}
	for _, test := range tests {
		if got := quote(test.input); got != test.want {
			t.Errorf("quote(%q) = %q, want %q", test.input, got, test.want)
		}
	}
}
