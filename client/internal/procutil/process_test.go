package procutil

import (
	"os"
	"runtime"
	"strings"
	"testing"
)

func TestSafeEnvironmentExcludesParentSentinelAndAppliesOverrides(t *testing.T) {
	const sentinel = "PROCUTIL_PARENT_SENTINEL"
	if err := os.Setenv(sentinel, "parent"); err != nil {
		t.Fatal(err)
	}
	defer os.Unsetenv(sentinel)
	env := SafeEnvironment(map[string]string{"PROCUTIL_CHILD_SENTINEL": "child"})
	joined := "\n" + joinEnv(env) + "\n"
	if containsEnv(joined, sentinel) {
		t.Fatalf("parent sentinel leaked: %q", joined)
	}
	if !containsEnv(joined, "PROCUTIL_CHILD_SENTINEL=child") {
		t.Fatalf("override missing: %q", joined)
	}
}

func TestSafeEnvironmentUsesPlatformAllowlist(t *testing.T) {
	allowed := []string{"PATH"}
	denied := []string{"PROCUTIL_DENIED_PARENT"}
	if runtime.GOOS == "windows" {
		allowed = append(allowed, "APPDATA", "HOMEDRIVE", "HOMEPATH", "LOCALAPPDATA", "PATHEXT", "PROCESSOR_ARCHITECTURE", "SYSTEMDRIVE", "SYSTEMROOT", "TEMP", "USERNAME", "USERPROFILE")
		denied = append(denied, "HOME", "LOGNAME", "SHELL", "TERM", "USER")
	} else {
		allowed = append(allowed, "HOME", "LOGNAME", "SHELL", "TERM", "USER")
		denied = append(denied, "APPDATA", "HOMEDRIVE", "HOMEPATH", "LOCALAPPDATA", "PATHEXT", "PROCESSOR_ARCHITECTURE", "SYSTEMDRIVE", "SYSTEMROOT", "TEMP", "USERNAME", "USERPROFILE")
	}

	for _, key := range append(append([]string{}, allowed...), denied...) {
		t.Setenv(key, "parent")
	}
	env := SafeEnvironment(nil)
	seen := map[string]bool{}
	for _, item := range env {
		key, _, ok := strings.Cut(item, "=")
		if !ok || !containsString(allowed, key) {
			t.Errorf("unexpected inherited variable %q", item)
		}
		seen[key] = true
	}
	for _, key := range allowed {
		if !containsEnv(joinEnv(env), key+"=parent") {
			t.Errorf("allowed variable %q was omitted", key)
		}
		if !seen[key] {
			t.Errorf("allowlist variable %q was not present in output", key)
		}
	}
	for _, key := range denied {
		if containsEnv(joinEnv(env), key+"=parent") {
			t.Errorf("denied variable %q was inherited", key)
		}
	}
}

func TestSafeEnvironmentSkipsFunctionLikeInheritedValues(t *testing.T) {
	allowed := []string{"PATH"}
	if runtime.GOOS == "windows" {
		allowed = append(allowed, "APPDATA", "HOMEDRIVE", "HOMEPATH", "LOCALAPPDATA", "PATHEXT", "PROCESSOR_ARCHITECTURE", "SYSTEMDRIVE", "SYSTEMROOT", "TEMP", "USERNAME", "USERPROFILE")
	} else {
		allowed = append(allowed, "HOME", "LOGNAME", "SHELL", "TERM", "USER")
	}
	for _, key := range allowed {
		t.Setenv(key, "()malicious")
	}

	env := SafeEnvironment(map[string]string{"PROCUTIL_EXPLICIT_FUNCTION": "()configured"})
	joined := joinEnv(env)
	for _, key := range allowed {
		if containsEnv(joined, key+"=()malicious") {
			t.Errorf("function-like inherited value was retained for %q", key)
		}
	}
	if !containsEnv(joined, "PROCUTIL_EXPLICIT_FUNCTION=()configured") {
		t.Fatalf("explicit function-like override missing: %q", joined)
	}
}

func TestSafeEnvironmentAcceptsExplicitOverridesButRejectsMalformedKeys(t *testing.T) {
	env := SafeEnvironment(map[string]string{
		"PROCUTIL_EXPLICIT_OVERRIDE": "child",
		"PATH":                       "explicit-path",
		"":                           "empty-key",
		"PROCUTIL_BAD=KEY":           "bad-key",
	})
	joined := joinEnv(env)
	if !containsEnv(joined, "PROCUTIL_EXPLICIT_OVERRIDE=child") {
		t.Fatalf("explicit override missing: %q", joined)
	}
	if !containsEnv(joined, "PATH=explicit-path") {
		t.Fatalf("explicit baseline override missing: %q", joined)
	}
	if containsEnv(joined, "=empty-key") || containsEnv(joined, "PROCUTIL_BAD=KEY=bad-key") {
		t.Fatalf("malformed override accepted: %q", joined)
	}
}

func joinEnv(values []string) string {
	result := ""
	for _, value := range values {
		result += value + "\n"
	}
	return result
}
func containsEnv(values, key string) bool {
	for _, value := range splitLines(values) {
		if len(value) >= len(key) && value[:len(key)] == key {
			return true
		}
	}
	return false
}
func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}
func splitLines(value string) []string {
	result := []string{}
	start := 0
	for i := 0; i < len(value); i++ {
		if value[i] == '\n' {
			result = append(result, value[start:i])
			start = i + 1
		}
	}
	return result
}
