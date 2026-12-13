package supervisor

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestPolicyEndpointJSONAndReload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "policy.toml")
	e := New(path)
	if err := e.Start(); err != nil {
		t.Fatal(err)
	}
	if err := e.Submit([]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"supervisor_policy_get","arguments":{}}}`)); err != nil {
		t.Fatal(err)
	}
	var response map[string]any
	if err := json.Unmarshal(<-e.Outputs(), &response); err != nil {
		t.Fatal(err)
	}
	result := response["result"].(map[string]any)["structuredContent"].(map[string]any)
	if result["version"] != "1.3" || result["policy_type"] != "coding" {
		t.Fatalf("metadata = %#v", result)
	}
	original, _ := os.ReadFile(path)
	generated := string(original)
	for _, forbidden := range []string{"supervisor_policy_get", "explorer", "implementer", "verifier", "reviewer", "mux_jobs_start", "Supervisor State", "NO EXPLICIT USER EXECUTION APPROVAL"} {
		if strings.Contains(generated, forbidden) {
			t.Fatalf("generated coding policy contains generic guidance %q: %s", forbidden, generated)
		}
	}
	if err := os.WriteFile(path, []byte("version = \"1.2\"\npolicy_type = \"work\"\npolicy = \"reloaded\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := e.Submit([]byte(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"supervisor_policy_get"}}`)); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(<-e.Outputs(), &response); err != nil {
		t.Fatal(err)
	}
	reloaded := response["result"].(map[string]any)["structuredContent"].(map[string]any)
	if reloaded["policy"] != "reloaded" {
		t.Fatalf("policy = %#v", reloaded["policy"])
	}
	if string(original) == string(mustRead(t, path)) {
		t.Fatal("reload fixture was not changed")
	}
}

func TestPolicyProfilesAndInitializeInstructions(t *testing.T) {
	dir := t.TempDir()
	defaultPath := filepath.Join(dir, "default.toml")
	researchPath := filepath.Join(dir, "research.toml")
	if err := os.WriteFile(defaultPath, []byte("version = \"1.2\"\npolicy_type = \"coding\"\npolicy = \"default\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(researchPath, []byte("version = \"1.2\"\npolicy_type = \"research\"\npolicy = \"research\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	e := NewWithProfiles(defaultPath, map[string]string{"research": researchPath})
	init := e.handle(map[string]any{"id": 1, "method": "initialize"})["result"].(map[string]any)
	instructions := init["instructions"].(string)
	if _, ok := init["capabilities"].(map[string]any)["tools"]; !ok {
		t.Fatalf("initialize capabilities = %#v", init["capabilities"])
	}
	for _, required := range []string{
		"mutating execution, commit, push, and deploy",
		"Material scope changes require renewed approval",
		"Preserve pre-existing user changes",
		"Agent claims are not authoritative evidence",
		"Higher-priority instructions override",
		"Invalid or unavailable policy means no mutating execution",
		"task-appropriate policy profile",
	} {
		if !strings.Contains(instructions, required) {
			t.Fatalf("initialize instructions missing %q: %q", required, instructions)
		}
	}
	if strings.Contains(instructions, "explorer") || strings.Contains(instructions, "implementer") || strings.Contains(instructions, "verifier") || strings.Contains(instructions, "reviewer") || strings.Contains(instructions, "supervisor_policy_get") {
		t.Fatalf("initialize instructions contain coding orchestration: %q", instructions)
	}
	list := e.callTool(map[string]any{"name": PolicyListTool, "arguments": map[string]any{}})
	profiles := list["structuredContent"].(map[string]any)["profiles"].([]string)
	if len(profiles) != 2 || profiles[0] != "default" || profiles[1] != "research" {
		t.Fatalf("profiles = %#v", profiles)
	}
	defaultPolicy := e.callTool(map[string]any{"name": PolicyTool, "arguments": map[string]any{"policy_type": "default"}})
	if defaultPolicy["structuredContent"].(map[string]any)["policy"] != "default" {
		t.Fatalf("default policy = %#v", defaultPolicy)
	}
	named := e.callTool(map[string]any{"name": PolicyTool, "arguments": map[string]any{"policy_type": "research"}})
	if named["structuredContent"].(map[string]any)["policy_type"] != "research" {
		t.Fatalf("named policy = %#v", named)
	}
	for _, profile := range []string{"missing", ""} {
		bad := e.callTool(map[string]any{"name": PolicyTool, "arguments": map[string]any{"policy_type": profile}})
		if bad["structuredContent"].(map[string]any)["error"] != "SUPERVISOR_POLICY_INVALID" {
			t.Fatalf("profile %q result = %#v", profile, bad)
		}
	}
	mismatchPath := filepath.Join(dir, "mismatch.toml")
	if err := os.WriteFile(mismatchPath, []byte("version = \"1.2\"\npolicy_type = \"coding\"\npolicy = \"wrong\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	mismatch := NewWithProfiles(defaultPath, map[string]string{"research": mismatchPath}).callTool(map[string]any{"name": PolicyTool, "arguments": map[string]any{"policy_type": "research"}})
	if mismatch["structuredContent"].(map[string]any)["error"] != "SUPERVISOR_POLICY_INVALID" {
		t.Fatalf("mismatch result = %#v", mismatch)
	}
	duplicateDefault := NewWithProfiles(defaultPath, map[string]string{"default": researchPath, "research": researchPath}).callTool(map[string]any{"name": PolicyListTool, "arguments": map[string]any{}})
	duplicateProfiles := duplicateDefault["structuredContent"].(map[string]any)["profiles"].([]string)
	if len(duplicateProfiles) != 2 || duplicateProfiles[0] != "default" || duplicateProfiles[1] != "research" {
		t.Fatalf("duplicate default profiles = %#v", duplicateProfiles)
	}
}

func TestStateFixedPathRevisionAndProjection(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "repo")
	if err := os.Mkdir(repo, 0700); err != nil {
		t.Fatal(err)
	}
	if err := runGit(repo, "init", "-q"); err != nil {
		t.Fatal(err)
	}
	s := &StateStore{}
	created, err := s.Update(repo, 0, "upsert_thread", "thread-1", "", map[string]any{"title": "first"})
	if err != nil {
		t.Fatal(err)
	}
	if created["revision"] != 1 {
		t.Fatalf("revision = %#v", created["revision"])
	}
	if _, err := s.Update(repo, 0, "remove_job", "", "job-1", nil); err == nil || err.(*StateError).Code != "SUPERVISOR_STATE_CONFLICT" {
		t.Fatalf("error = %v", err)
	}
	page, err := s.Projection(repo, "summary", nil, 1, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(page["threads"].([]any)) != 1 {
		t.Fatalf("projection = %#v", page)
	}
}

func TestStateUpdateDescriptorAndArgumentValidation(t *testing.T) {
	var update map[string]any
	for _, raw := range toolDescriptors() {
		tool := raw.(map[string]any)
		if tool["name"] == StateUpdateTool {
			update = tool
		}
	}
	if update == nil {
		t.Fatal("state update descriptor missing")
	}
	schema := update["inputSchema"].(map[string]any)
	if got := schema["required"].([]string); len(got) != 3 || got[0] != "cwd" || got[1] != "expected_revision" || got[2] != "operation" {
		t.Fatalf("required = %#v", got)
	}
	props := schema["properties"].(map[string]any)
	if props["operation"].(map[string]any)["enum"].([]string)[0] != "upsert_thread" || props["thread_id"].(map[string]any)["maxLength"] != 256 {
		t.Fatalf("properties = %#v", props)
	}
	e := &Endpoint{}
	for name, args := range map[string]map[string]any{
		"missing":    {"cwd": "/tmp", "operation": "remove_job"},
		"wrong type": {"cwd": "/tmp", "expected_revision": "0", "operation": "remove_job"},
		"unknown":    {"cwd": "/tmp", "expected_revision": float64(0), "operation": "remove_job", "extra": true},
	} {
		result := e.callTool(map[string]any{"name": StateUpdateTool, "arguments": args})
		if result["isError"] != true || result["structuredContent"].(map[string]any)["error"] != "SUPERVISOR_STATE_INVALID" {
			t.Fatalf("%s result = %#v", name, result)
		}
	}
}

func TestStateMetadataBoundsAndSchemaCompatibility(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "repo")
	if err := os.Mkdir(repo, 0700); err != nil {
		t.Fatal(err)
	}
	if err := runGit(repo, "init", "-q"); err != nil {
		t.Fatal(err)
	}
	s := &StateStore{}
	tooLong := strings.Repeat("x", 257)
	if _, err := s.Update(repo, 0, "upsert_thread", "thread-1", "", map[string]any{"title": tooLong}); err == nil || err.(*StateError).Code != "SUPERVISOR_STATE_INVALID" {
		t.Fatalf("title error = %v", err)
	}
	if _, err := s.Update(repo, 0, "upsert_thread", "thread-1", "", map[string]any{"executionMode": "other"}); err == nil || err.(*StateError).Code != "SUPERVISOR_STATE_INVALID" {
		t.Fatalf("mode error = %v", err)
	}
	created, err := s.Update(repo, 0, "upsert_thread", "thread-1", "", map[string]any{"title": "ok"})
	if err != nil {
		t.Fatal(err)
	}
	page, err := s.Projection(repo, "detail", nil, 100, "")
	if err != nil || page["revision"] != float64(created["revision"].(int)) {
		t.Fatalf("projection = %#v, err = %v", page, err)
	}
	if _, err := s.Update(repo, 1, "upsert_job", "job-1", "", map[string]any{"purpose": "job"}); err == nil {
		t.Fatal("wrong job id should be rejected")
	}
	if _, err := s.Update(repo, 1, "upsert_job", "", "job-1", map[string]any{"purpose": "job"}); err != nil {
		t.Fatal(err)
	}
}

func TestStateCursorMatchesPythonVectors(t *testing.T) {
	for _, test := range []struct {
		offset  int
		encoded string
	}{
		{0, "eyJvZmZzZXQiOjB9"},
		{1, "eyJvZmZzZXQiOjF9"},
		{42, "eyJvZmZzZXQiOjQyfQ=="},
	} {
		if got := encodeCursor(test.offset); got != test.encoded {
			t.Errorf("encodeCursor(%d) = %q, want %q", test.offset, got, test.encoded)
		}
		if got, err := decodeCursor(test.encoded); err != nil || got != test.offset {
			t.Errorf("decodeCursor(%q) = %d, %v", test.encoded, got, err)
		}
		if got, err := decodeCursor(strings.TrimRight(test.encoded, "=")); err != nil || got != test.offset {
			t.Errorf("decodeCursor(raw %q) = %d, %v", strings.TrimRight(test.encoded, "="), got, err)
		}
	}
}

func TestStateReadRejectsMalformedArguments(t *testing.T) {
	for name, args := range map[string]map[string]any{
		"missing cwd":         {"limit": float64(1)},
		"invalid view":        {"cwd": "/tmp", "view": float64(1)},
		"invalid ids":         {"cwd": "/tmp", "thread_ids": []any{float64(1)}},
		"invalid limit":       {"cwd": "/tmp", "limit": 1.5},
		"invalid cursor type": {"cwd": "/tmp", "cursor": float64(1)},
		"empty cursor":        {"cwd": "/tmp", "cursor": ""},
	} {
		result := (&Endpoint{}).callTool(map[string]any{"name": StateTool, "arguments": args})
		if result["isError"] != true {
			t.Fatalf("%s result = %#v", name, result)
		}
		errorCode := result["structuredContent"].(map[string]any)["error"]
		if errorCode != "SUPERVISOR_STATE_INVALID" && errorCode != "SUPERVISOR_STATE_INVALID_CURSOR" {
			t.Fatalf("%s error = %#v", name, result)
		}
	}
}

func runGit(dir string, args ...string) error {
	a := append([]string{"-C", dir}, args...)
	return execCommand("git", a...)
}
func execCommand(name string, args ...string) error { return exec.Command(name, args...).Run() }
func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
