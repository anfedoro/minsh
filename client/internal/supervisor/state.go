package supervisor

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"minsh/client/internal/fssecure"
)

const StateMaxBytes = 64 * 1024

var metadataMaxLengths = map[string]int{"title": 256, "purpose": 2048, "createdAt": 64, "lastUsedAt": 64, "status": 64, "executionMode": 32, "lastOutcome": 4096, "reuse": 32, "threadId": 256, "kind": 128, "startedAt": 64}
var threadMetadataFields = map[string]bool{"title": true, "purpose": true, "createdAt": true, "lastUsedAt": true, "status": true, "executionMode": true, "lastOutcome": true, "reuse": true}
var jobMetadataFields = map[string]bool{"threadId": true, "kind": true, "startedAt": true, "purpose": true}

type StateError struct{ Code, Message string }

func (e *StateError) Error() string { return e.Message }

type StateStore struct{ mu sync.Mutex }

func ResolveStatePath(cwd string) (string, error) {
	if cwd == "" {
		return "", stateErr("SUPERVISOR_STATE_PATH_UNSAFE", "cwd must be a directory path.")
	}
	c, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		return "", stateErr("SUPERVISOR_STATE_PATH_UNSAFE", "cwd is not a usable directory.")
	}
	c, err = filepath.Abs(c)
	if err != nil {
		return "", stateErr("SUPERVISOR_STATE_PATH_UNSAFE", "cwd is not a usable directory.")
	}
	info, err := os.Stat(c)
	if err != nil || !info.IsDir() {
		return "", stateErr("SUPERVISOR_STATE_PATH_UNSAFE", "cwd must be a directory.")
	}
	out, err := exec.Command("git", "-C", c, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return "", stateErr("SUPERVISOR_STATE_PATH_UNSAFE", "cwd is not inside a Git repository.")
	}
	root, err := filepath.EvalSymlinks(strings.TrimSpace(string(out)))
	if err != nil {
		return "", stateErr("SUPERVISOR_STATE_PATH_UNSAFE", "repository root is not usable.")
	}
	root, _ = filepath.Abs(root)
	rel, err := filepath.Rel(root, c)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", stateErr("SUPERVISOR_STATE_PATH_UNSAFE", "cwd is outside the resolved repository root.")
	}
	dir, path := filepath.Join(root, ".supervisor"), filepath.Join(root, ".supervisor", "state.json")
	if err := checkFixedPath(root, dir, path); err != nil {
		return "", err
	}
	return path, nil
}

func (s *StateStore) Read(cwd string) (map[string]any, error) {
	path, err := ResolveStatePath(cwd)
	if err != nil {
		return nil, err
	}
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, stateErr("SUPERVISOR_STATE_READ_FAILED", "Supervisor State could not be read.")
	}
	if err := fssecure.RejectSymlinkPath(path); err != nil {
		return nil, stateErr("SUPERVISOR_STATE_PATH_UNSAFE", "Supervisor State path is unsafe.")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, stateErr("SUPERVISOR_STATE_READ_FAILED", "Supervisor State could not be read.")
	}
	if len(b) > StateMaxBytes {
		return nil, stateErr("SUPERVISOR_STATE_TOO_LARGE", "Supervisor State exceeds 64 KiB.")
	}
	return decodeState(b)
}

func (s *StateStore) Projection(cwd, view string, ids []string, limit int, cursor string) (map[string]any, error) {
	if view == "" {
		view = "summary"
	}
	if view != "summary" && view != "detail" {
		return nil, stateErr("SUPERVISOR_STATE_INVALID", "view must be summary or detail.")
	}
	if limit < 1 || limit > 100 {
		return nil, stateErr("SUPERVISOR_STATE_INVALID", "limit must be between 1 and 100.")
	}
	if len(ids) > 100 {
		return nil, stateErr("SUPERVISOR_STATE_INVALID", "thread_ids must be a bounded list.")
	}
	for _, id := range ids {
		if err := validateID(id, "thread_id"); err != nil {
			return nil, err
		}
	}
	off, err := decodeCursor(cursor)
	if err != nil {
		return nil, err
	}
	st, err := s.Read(cwd)
	if err != nil {
		return nil, err
	}
	if st == nil {
		return map[string]any{"initialized": false, "revision": 0, "threads": []any{}, "activeJobs": []any{}, "nextCursor": nil}, nil
	}
	threads, _ := st["threads"].(map[string]any)
	jobs, _ := st["activeJobs"].(map[string]any)
	wanted := map[string]bool{}
	for _, id := range ids {
		wanted[id] = true
	}
	type item struct {
		kind, id string
		value    map[string]any
	}
	items := []item{}
	keys := make([]string, 0, len(threads))
	for k := range threads {
		if len(ids) == 0 || wanted[k] {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		if v, ok := threads[k].(map[string]any); ok {
			items = append(items, item{"thread", k, v})
		}
	}
	keys = keys[:0]
	for k := range jobs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if v, ok := jobs[k].(map[string]any); ok {
			items = append(items, item{"job", k, v})
		}
	}
	if off > len(items) {
		return nil, stateErr("SUPERVISOR_STATE_INVALID", "cursor is out of range.")
	}
	end := off + limit
	if end > len(items) {
		end = len(items)
	}
	result := map[string]any{"initialized": true, "revision": st["revision"], "threads": []any{}, "activeJobs": []any{}, "nextCursor": nil}
	for _, it := range items[off:end] {
		v := map[string]any{"id": it.id}
		if it.kind == "thread" && view == "summary" {
			for _, k := range []string{"title", "lastUsedAt", "status", "executionMode", "reuse"} {
				v[k] = it.value[k]
			}
		} else {
			for k, x := range it.value {
				v[k] = x
			}
		}
		if it.kind == "thread" {
			result["threads"] = append(result["threads"].([]any), v)
		} else {
			result["activeJobs"] = append(result["activeJobs"].([]any), v)
		}
	}
	if end < len(items) {
		result["nextCursor"] = encodeCursor(end)
	}
	return result, nil
}

func (s *StateStore) Update(cwd string, expected int, operation, threadID, jobID string, metadata map[string]any) (map[string]any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if expected < 0 {
		return nil, stateErr("SUPERVISOR_STATE_INVALID", "expected_revision must be a non-negative integer.")
	}
	path, err := ResolveStatePath(cwd)
	if err != nil {
		return nil, err
	}
	if err := fssecure.PreparePrivateDir(filepath.Dir(path)); err != nil {
		return nil, stateErr("SUPERVISOR_STATE_PATH_UNSAFE", "Supervisor State directory is unsafe.")
	}
	lockPath := filepath.Join(filepath.Dir(path), "state.json.lock")
	if err := fssecure.RejectSymlinkPath(lockPath); err != nil {
		return nil, stateErr("SUPERVISOR_STATE_PATH_UNSAFE", "Supervisor State lock path is unsafe.")
	}
	var result map[string]any
	err = withStateLock(lockPath, func() error {
		current, err := s.Read(cwd)
		if err != nil {
			return err
		}
		if current == nil {
			if expected != 0 {
				return stateErr("SUPERVISOR_STATE_CONFLICT", "expected_revision does not match current revision.")
			}
			current = emptyState()
		}
		if n, ok := current["revision"].(float64); ok && int(n) != expected || current["revision"] == nil {
			return stateErr("SUPERVISOR_STATE_CONFLICT", "expected_revision does not match current revision.")
		}
		threads := current["threads"].(map[string]any)
		jobs := current["activeJobs"].(map[string]any)
		switch operation {
		case "upsert_thread":
			if err := validateID(threadID, "thread_id"); err != nil {
				return err
			}
			old, _ := threads[threadID].(map[string]any)
			v, err := merge(old, metadata, true, threadID)
			if err != nil {
				return err
			}
			threads[threadID] = v
		case "upsert_job":
			if err := validateID(jobID, "job_id"); err != nil {
				return err
			}
			old, _ := jobs[jobID].(map[string]any)
			v, err := merge(old, metadata, false, jobID)
			if err != nil {
				return err
			}
			jobs[jobID] = v
		case "remove_job":
			if err := validateID(jobID, "job_id"); err != nil {
				return err
			}
			delete(jobs, jobID)
		default:
			return stateErr("SUPERVISOR_STATE_INVALID", "Unsupported Supervisor State operation.")
		}
		current["revision"] = expected + 1
		current["updatedAt"] = time.Now().UTC().Format(time.RFC3339Nano)
		b, _ := json.Marshal(current)
		if len(b) > StateMaxBytes {
			return stateErr("SUPERVISOR_STATE_TOO_LARGE", "Supervisor State exceeds 64 KiB.")
		}
		if err = fssecure.WritePrivateFile(path, b); err != nil {
			return stateErr("SUPERVISOR_STATE_WRITE_FAILED", "Supervisor State could not be written.")
		}
		result = current
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func emptyState() map[string]any {
	return map[string]any{"schemaVersion": 1, "revision": 0, "updatedAt": time.Now().UTC().Format(time.RFC3339Nano), "threads": map[string]any{}, "activeJobs": map[string]any{}}
}
func merge(old, meta map[string]any, thread bool, id string) (map[string]any, error) {
	if meta == nil {
		return nil, stateErr("SUPERVISOR_STATE_INVALID", "metadata must be an object.")
	}
	allowed := threadMetadataFields
	if !thread {
		allowed = jobMetadataFields
	}
	v := map[string]any{}
	for k, x := range old {
		v[k] = x
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if len(v) == 0 {
		if thread {
			v["title"] = id
			v["createdAt"] = now
			v["lastUsedAt"] = now
			v["status"] = "active"
			v["executionMode"] = "direct"
			v["reuse"] = "continue"
		} else {
			v["startedAt"] = now
		}
	}
	for k, x := range meta {
		if !allowed[k] {
			return nil, stateErr("SUPERVISOR_STATE_INVALID", "Unknown Supervisor State metadata field.")
		}
		if str, ok := x.(string); !ok || strings.TrimSpace(str) == "" || len(str) > metadataMaxLengths[k] {
			return nil, stateErr("SUPERVISOR_STATE_INVALID", k+" must be a bounded non-empty string.")
		}
		v[k] = x
	}
	if thread && (v["executionMode"] != "direct" && v["executionMode"] != "harness" || v["reuse"] != "continue" && v["reuse"] != "new-thread") {
		return nil, stateErr("SUPERVISOR_STATE_INVALID", "invalid thread execution mode or reuse.")
	}
	return v, nil
}
func decodeState(b []byte) (map[string]any, error) {
	var st map[string]any
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, stateErr("SUPERVISOR_STATE_INVALID", "Supervisor State is not valid JSON.")
	}
	if len(st) != 5 || st["schemaVersion"] != float64(1) || st["threads"] == nil || st["activeJobs"] == nil || st["updatedAt"] == nil {
		return nil, stateErr("SUPERVISOR_STATE_INVALID", "Unsupported Supervisor State schema.")
	}
	revision, ok := st["revision"].(float64)
	if !ok || revision < 0 || revision != float64(int64(revision)) {
		return nil, stateErr("SUPERVISOR_STATE_INVALID", "Supervisor State revision is invalid.")
	}
	if updated, ok := st["updatedAt"].(string); !ok || strings.TrimSpace(updated) == "" {
		return nil, stateErr("SUPERVISOR_STATE_INVALID", "Supervisor State updatedAt is invalid.")
	}
	threads, ok := st["threads"].(map[string]any)
	if !ok {
		return nil, stateErr("SUPERVISOR_STATE_INVALID", "Supervisor State collections are invalid.")
	}
	jobs, ok := st["activeJobs"].(map[string]any)
	if !ok {
		return nil, stateErr("SUPERVISOR_STATE_INVALID", "Supervisor State collections are invalid.")
	}
	for id, value := range threads {
		if err := validateID(id, "thread_id"); err != nil {
			return nil, err
		}
		metadata, ok := value.(map[string]any)
		if !ok {
			return nil, stateErr("SUPERVISOR_STATE_INVALID", "Invalid thread metadata.")
		}
		for field, item := range metadata {
			if !threadMetadataFields[field] {
				return nil, stateErr("SUPERVISOR_STATE_INVALID", "Invalid thread metadata.")
			}
			if str, ok := item.(string); !ok || strings.TrimSpace(str) == "" || len(str) > metadataMaxLengths[field] {
				return nil, stateErr("SUPERVISOR_STATE_INVALID", "Invalid thread metadata.")
			}
		}
		if metadata["executionMode"] != "direct" && metadata["executionMode"] != "harness" {
			return nil, stateErr("SUPERVISOR_STATE_INVALID", "executionMode must be direct or harness.")
		}
		if metadata["reuse"] != "continue" && metadata["reuse"] != "new-thread" {
			return nil, stateErr("SUPERVISOR_STATE_INVALID", "reuse must be continue or new-thread.")
		}
	}
	for id, value := range jobs {
		if err := validateID(id, "job_id"); err != nil {
			return nil, err
		}
		metadata, ok := value.(map[string]any)
		if !ok {
			return nil, stateErr("SUPERVISOR_STATE_INVALID", "Invalid job metadata.")
		}
		for field, item := range metadata {
			if !jobMetadataFields[field] {
				return nil, stateErr("SUPERVISOR_STATE_INVALID", "Invalid job metadata.")
			}
			if str, ok := item.(string); !ok || strings.TrimSpace(str) == "" || len(str) > metadataMaxLengths[field] {
				return nil, stateErr("SUPERVISOR_STATE_INVALID", "Invalid job metadata.")
			}
		}
	}
	return st, nil
}
func checkFixedPath(root, dir, path string) error {
	if i, e := os.Lstat(dir); e == nil && (i.Mode()&os.ModeSymlink != 0 || !i.IsDir()) {
		return stateErr("SUPERVISOR_STATE_PATH_UNSAFE", ".supervisor must be a real directory.")
	}
	if i, e := os.Lstat(path); e == nil && (i.Mode()&os.ModeSymlink != 0 || !i.Mode().IsRegular()) {
		return stateErr("SUPERVISOR_STATE_PATH_UNSAFE", "state.json must be a regular file.")
	}
	return nil
}
func validateID(v, field string) error {
	if strings.TrimSpace(v) == "" || len(v) > 256 {
		return stateErr("SUPERVISOR_STATE_INVALID", field+" must be a non-empty string.")
	}
	return nil
}
func stateErr(c, m string) error { return &StateError{Code: c, Message: m} }
func encodeCursor(n int) string {
	b, _ := json.Marshal(map[string]int{"offset": n})
	return base64.URLEncoding.EncodeToString(b)
}
func decodeCursor(v string) (int, error) {
	if v == "" {
		return 0, nil
	}
	if len(v) > 128 {
		return 0, stateErr("SUPERVISOR_STATE_INVALID_CURSOR", "cursor is invalid.")
	}
	b, e := base64.URLEncoding.DecodeString(v)
	if e != nil {
		b, e = base64.RawURLEncoding.DecodeString(v)
	}
	if e != nil {
		return 0, stateErr("SUPERVISOR_STATE_INVALID_CURSOR", "cursor is invalid.")
	}
	var payload map[string]json.RawMessage
	if e = json.Unmarshal(b, &payload); e != nil || len(payload) != 1 {
		return 0, stateErr("SUPERVISOR_STATE_INVALID_CURSOR", "cursor is invalid.")
	}
	raw, ok := payload["offset"]
	if !ok {
		return 0, stateErr("SUPERVISOR_STATE_INVALID_CURSOR", "cursor is invalid.")
	}
	var n int
	if e = json.Unmarshal(raw, &n); e != nil || n < 0 {
		return 0, stateErr("SUPERVISOR_STATE_INVALID_CURSOR", "cursor is invalid.")
	}
	return n, nil
}
