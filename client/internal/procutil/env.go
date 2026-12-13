package procutil

import (
	"os"
	"runtime"
	"sort"
	"strings"
)

// SafeEnvironment returns a deterministic child environment. Only the
// platform-specific MCP baseline is inherited; arbitrary parent variables are not.
func SafeEnvironment(overrides map[string]string) []string {
	allowed := map[string]bool{"PATH": true}
	if runtime.GOOS == "windows" {
		for _, key := range []string{
			"APPDATA", "HOMEDRIVE", "HOMEPATH", "LOCALAPPDATA", "PATHEXT",
			"PROCESSOR_ARCHITECTURE", "SYSTEMDRIVE", "SYSTEMROOT", "TEMP",
			"USERNAME", "USERPROFILE",
		} {
			allowed[key] = true
		}
	} else {
		allowed["HOME"] = true
		allowed["LOGNAME"] = true
		allowed["USER"] = true
		allowed["SHELL"] = true
		allowed["TERM"] = true
	}
	values := make(map[string]string)
	for _, item := range os.Environ() {
		key, value, ok := strings.Cut(item, "=")
		if ok && allowed[key] && !strings.HasPrefix(value, "()") {
			values[key] = value
		}
	}
	for key, value := range overrides {
		if key != "" && !strings.Contains(key, "=") {
			values[key] = value
		}
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	result := make([]string, 0, len(keys))
	for _, key := range keys {
		result = append(result, key+"="+values[key])
	}
	return result
}
