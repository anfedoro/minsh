package filesystem

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	minsherrors "minsh/client/stdio/internal/errors"
	"minsh/client/stdio/internal/models"
)

// newTestService mirrors the Python conftest fixture: a service over a fresh
// temporary workspace with the same bounds as the Python test suite.
func newTestService(t *testing.T) (*Service, string) {
	t.Helper()
	root := t.TempDir()
	svc, err := New(root, Options{MaxReadBytes: 1024, MaxListEntries: 100, MaxSearchResults: 100})
	if err != nil {
		t.Fatalf("creating service: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	return svc, root
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("writing %s: %v", path, err)
	}
}

func sha256File(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestReadIsLineOrientedBoundedAndHashed(t *testing.T) {
	svc, root := newTestService(t)
	writeFile(t, filepath.Join(root, "notes.txt"), "zero\none\ntwo\n")

	result, err := svc.Read(&models.ReadRequest{Path: "notes.txt", OffsetLines: 1, LimitLines: ptrInt(2), MaxBytes: 7})
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if result.Path != "notes.txt" {
		t.Errorf("path = %q", result.Path)
	}
	if result.Content != "one\ntwo" {
		t.Errorf("content = %q", result.Content)
	}
	if result.StartLine != 2 || result.EndLine != 3 {
		t.Errorf("lines = %d..%d", result.StartLine, result.EndLine)
	}
	if result.SizeBytes != 13 {
		t.Errorf("size = %d", result.SizeBytes)
	}
	if result.SHA256 != sha256File(t, filepath.Join(root, "notes.txt")) {
		t.Errorf("sha256 mismatch")
	}
	if result.ReturnedBytes != 7 {
		t.Errorf("returned = %d", result.ReturnedBytes)
	}
	if !result.Truncated {
		t.Errorf("truncated = false")
	}
}

func TestReadReportsByteTruncation(t *testing.T) {
	svc, root := newTestService(t)
	writeFile(t, filepath.Join(root, "large.txt"), "abcdef\n")

	result, err := svc.Read(&models.ReadRequest{Path: "large.txt", MaxBytes: 3})
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if result.Content != "abc" || result.ReturnedBytes != 3 || !result.Truncated {
		t.Errorf("unexpected result: %+v", result)
	}
}

func TestPathsCannotEscapeWorkspace(t *testing.T) {
	for _, path := range []string{"../outside", "/etc/passwd", `C:\outside`, `\\server\share\file`} {
		svc, _ := newTestService(t)
		_, err := svc.Read(&models.ReadRequest{Path: path})
		var workspaceErr *minsherrors.WorkspaceError
		if !errors.As(err, &workspaceErr) {
			t.Errorf("path %q: expected WorkspaceError, got %v", path, err)
		}
	}
}

func TestListIsSortedHiddenAwareAndBounded(t *testing.T) {
	svc, root := newTestService(t)
	for _, name := range []string{"z.txt", "A.txt", ".hidden", "middle"} {
		writeFile(t, filepath.Join(root, name), name)
	}
	result, err := svc.List(&models.ListRequest{Limit: 2})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	var names []string
	for _, entry := range result.Entries {
		names = append(names, entry.Name)
		if entry.Name == ".hidden" {
			t.Errorf("hidden entry leaked: %q", entry.Name)
		}
	}
	if strings.Join(names, ",") != "A.txt,middle" {
		t.Errorf("names = %v", names)
	}
	if !result.Truncated {
		t.Errorf("truncated = false")
	}
}

func TestSearchIsBoundedAndReturnsWorkspaceRelativePaths(t *testing.T) {
	svc, root := newTestService(t)
	nested := filepath.Join(root, "nested")
	if err := os.Mkdir(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(nested, "match.txt"), "before\nneedle\nafter\n")
	writeFile(t, filepath.Join(root, "other.txt"), "needle\n")

	result, err := svc.Search(&models.SearchRequest{Pattern: "needle", Root: "nested", Context: 1, MaxResults: 1})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if result.Truncated {
		t.Error("the final match should complete the page")
	}
	if len(result.Matches) != 1 {
		t.Fatalf("matches = %d", len(result.Matches))
	}
	match := result.Matches[0]
	if match.Path != "nested/match.txt" || match.Line != 2 {
		t.Errorf("match = %+v", match)
	}
	if len(match.ContextBefore) != 1 || match.ContextBefore[0] != "before" {
		t.Errorf("context_before = %v", match.ContextBefore)
	}
	if len(match.ContextAfter) != 1 || match.ContextAfter[0] != "after" {
		t.Errorf("context_after = %v", match.ContextAfter)
	}
}

func TestSearchFiltersCaseAndInvalidRegex(t *testing.T) {
	svc, root := newTestService(t)
	writeFile(t, filepath.Join(root, "one.TXT"), "Needle\nother\n")
	writeFile(t, filepath.Join(root, "two.log"), "needle\n")

	result, err := svc.Search(&models.SearchRequest{
		Pattern: "needle", Include: []string{"*.TXT"}, Exclude: []string{"two.*"},
		CaseSensitive: false, MaxResults: 10,
	})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(result.Matches) != 1 || result.Matches[0].Path != "one.TXT" {
		t.Errorf("matches = %+v", result.Matches)
	}

	_, err = svc.Search(&models.SearchRequest{Pattern: "[", MaxResults: 10})
	var invalidErr *minsherrors.InvalidInputError
	if !errors.As(err, &invalidErr) {
		t.Fatalf("expected InvalidInputError, got %v", err)
	}
	if !strings.Contains(err.Error(), "Invalid regular expression") {
		t.Errorf("message = %q", err.Error())
	}
}

func TestWriteCreateIsAtomicAndDoesNotCreateParentsByDefault(t *testing.T) {
	svc, root := newTestService(t)
	if _, err := svc.Write(&models.WriteRequest{Path: "missing/file.txt", Content: "x"}); err == nil {
		t.Errorf("expected error for missing parent")
	}
	result, err := svc.Write(&models.WriteRequest{Path: "new/file.txt", Content: "hello", CreateParents: true})
	if err != nil {
		t.Fatalf("write: %v", err)
	}
	if result.Status != "created" {
		t.Errorf("status = %q", result.Status)
	}
	data, err := os.ReadFile(filepath.Join(root, "new", "file.txt"))
	if err != nil || string(data) != "hello" {
		t.Errorf("content = %q, err = %v", data, err)
	}
}

func TestWriteCreateIsExclusiveUnderCompetingWriters(t *testing.T) {
	svc, root := newTestService(t)
	const workers = 8
	success := make([]bool, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := svc.Write(&models.WriteRequest{Path: "race.txt", Content: "value-" + strconv.Itoa(i)})
			if err != nil {
				var conflictErr *minsherrors.ConflictError
				if !errors.As(err, &conflictErr) {
					t.Errorf("worker %d: unexpected error %v", i, err)
					return
				}
			}
			success[i] = err == nil
		}(i)
	}
	wg.Wait()
	winners := 0
	for _, ok := range success {
		if ok {
			winners++
		}
	}
	if winners != 1 {
		t.Errorf("winners = %d", winners)
	}
	data, err := os.ReadFile(filepath.Join(root, "race.txt"))
	if err != nil || !strings.HasPrefix(string(data), "value-") {
		t.Errorf("content = %q, err = %v", data, err)
	}
}

func TestWriteCreateFailureLeavesNoTarget(t *testing.T) {
	svc, root := newTestService(t)
	original := replaceFile
	replaceFile = func(_ *os.Root, _, _ string) error { return errors.New("simulated create failure") }
	defer func() { replaceFile = original }()

	_, err := svc.Write(&models.WriteRequest{Path: "new.txt", Content: "content"})
	var workspaceErr *minsherrors.WorkspaceError
	if !errors.As(err, &workspaceErr) {
		t.Fatalf("expected WorkspaceError, got %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(root, "new.txt")); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("target exists after failed create")
	}
	for _, entry := range readDirNames(t, root) {
		if strings.HasPrefix(entry, ".new.txt.") && strings.HasSuffix(entry, ".tmp") {
			t.Errorf("leftover temporary: %q", entry)
		}
	}
}

func TestWriteReplacementRequiresMatchingHash(t *testing.T) {
	svc, root := newTestService(t)
	filePath := filepath.Join(root, "file.txt")
	writeFile(t, filePath, "old")
	snapshot, err := svc.Read(&models.ReadRequest{Path: "file.txt", MaxBytes: 100})
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	writeFile(t, filePath, "changed")
	_, err = svc.Write(&models.WriteRequest{Path: "file.txt", Content: "new", ExpectedSHA256: ptrString(snapshot.SHA256)})
	var conflictErr *minsherrors.ConflictError
	if !errors.As(err, &conflictErr) {
		t.Fatalf("expected ConflictError, got %v", err)
	}
}

func TestWriteFailurePreservesExistingFile(t *testing.T) {
	svc, root := newTestService(t)
	filePath := filepath.Join(root, "file.txt")
	writeFile(t, filePath, "original")
	expected := sha256File(t, filePath)
	original := replaceFile
	replaceFile = func(_ *os.Root, _, _ string) error { return errors.New("simulated replacement failure") }
	defer func() { replaceFile = original }()

	_, err := svc.Write(&models.WriteRequest{Path: "file.txt", Content: "replacement", ExpectedSHA256: ptrString(expected)})
	var workspaceErr *minsherrors.WorkspaceError
	if !errors.As(err, &workspaceErr) {
		t.Fatalf("expected WorkspaceError, got %v", err)
	}
	data, err := os.ReadFile(filePath)
	if err != nil || string(data) != "original" {
		t.Errorf("content = %q, err = %v", data, err)
	}
}

func TestApplyEditMissingOldTextIsActionable(t *testing.T) {
	svc, root := newTestService(t)
	filePath := filepath.Join(root, "file.txt")
	writeFile(t, filePath, "hello")
	digest := sha256File(t, filePath)
	_, err := svc.ApplyEdit(&models.ApplyEditRequest{Path: "file.txt", ExpectedSHA256: digest, OldText: "missing", NewText: "x"})
	var invalidErr *minsherrors.InvalidInputError
	if !errors.As(err, &invalidErr) {
		t.Fatalf("expected InvalidInputError, got %v", err)
	}
	if !strings.Contains(err.Error(), "not found") {
		t.Errorf("message = %q", err.Error())
	}
}

func TestApplyEditRejectsAmbiguousMatchWithoutReplaceAll(t *testing.T) {
	svc, root := newTestService(t)
	filePath := filepath.Join(root, "file.txt")
	writeFile(t, filePath, "x\nx\n")
	digest := sha256File(t, filePath)
	_, err := svc.ApplyEdit(&models.ApplyEditRequest{Path: "file.txt", ExpectedSHA256: digest, OldText: "x", NewText: "y"})
	var invalidErr *minsherrors.InvalidInputError
	if !errors.As(err, &invalidErr) {
		t.Fatalf("expected InvalidInputError, got %v", err)
	}
	if !strings.Contains(err.Error(), "occurs 2 times") {
		t.Errorf("message = %q", err.Error())
	}
}

func TestApplyEditReplaceAllIsAtomicAndReportsLines(t *testing.T) {
	svc, root := newTestService(t)
	filePath := filepath.Join(root, "file.txt")
	writeFile(t, filePath, "x\nkeep\nx\n")
	digest := sha256File(t, filePath)
	result, err := svc.ApplyEdit(&models.ApplyEditRequest{Path: "file.txt", ExpectedSHA256: digest, OldText: "x", NewText: "y", ReplaceAll: true})
	if err != nil {
		t.Fatalf("apply_edit: %v", err)
	}
	if result.Replacements != 2 {
		t.Errorf("replacements = %d", result.Replacements)
	}
	data, err := os.ReadFile(filePath)
	if err != nil || string(data) != "y\nkeep\ny\n" {
		t.Errorf("content = %q, err = %v", data, err)
	}
	if result.StartLine != 1 || result.EndLine != 3 {
		t.Errorf("lines = %d..%d", result.StartLine, result.EndLine)
	}
}

func TestMutationThroughSymlinkIsRejected(t *testing.T) {
	svc, root := newTestService(t)
	target := filepath.Join(root, "target.txt")
	writeFile(t, target, "safe")
	link := filepath.Join(root, "link.txt")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	_, err := svc.Write(&models.WriteRequest{Path: "link.txt", Content: "unsafe", ExpectedSHA256: ptrString(sha256File(t, target))})
	var workspaceErr *minsherrors.WorkspaceError
	if !errors.As(err, &workspaceErr) {
		t.Fatalf("expected WorkspaceError, got %v", err)
	}
}

func TestReadSymlinkEscapeIsRejected(t *testing.T) {
	svc, root := newTestService(t)
	outside := filepath.Join(filepath.Dir(root), filepath.Base(root)+"-outside.txt")
	writeFile(t, outside, "outside")
	link := filepath.Join(root, "outside.txt")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	_, err := svc.Read(&models.ReadRequest{Path: "outside.txt"})
	var workspaceErr *minsherrors.WorkspaceError
	if !errors.As(err, &workspaceErr) {
		t.Fatalf("expected WorkspaceError, got %v", err)
	}
}

func TestReadSymlinkInsideWorkspaceIsAllowed(t *testing.T) {
	svc, root := newTestService(t)
	target := filepath.Join(root, "target.txt")
	writeFile(t, target, "inside")
	link := filepath.Join(root, "link.txt")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	result, err := svc.Read(&models.ReadRequest{Path: "link.txt", MaxBytes: 65536})
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if result.Path != "target.txt" {
		t.Errorf("path = %q", result.Path)
	}
	if result.Content != "inside" {
		t.Errorf("content = %q", result.Content)
	}
}

func TestReadBrokenSymlinkIsControlledError(t *testing.T) {
	svc, root := newTestService(t)
	link := filepath.Join(root, "broken.txt")
	if err := os.Symlink(filepath.Join(root, "missing.txt"), link); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	_, err := svc.Read(&models.ReadRequest{Path: "broken.txt"})
	var notFoundErr *minsherrors.NotFoundError
	if !errors.As(err, &notFoundErr) {
		t.Fatalf("expected NotFoundError, got %v", err)
	}
	if !strings.Contains(err.Error(), "File not found") {
		t.Errorf("message = %q", err.Error())
	}
}

func TestDirectorySymlinkIsResolvedForReadOperationsButNotWalked(t *testing.T) {
	svc, root := newTestService(t)
	targetDir := filepath.Join(root, "target-dir")
	if err := os.Mkdir(targetDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(targetDir, "inside.txt"), "needle")
	link := filepath.Join(root, "linked-dir")
	if err := os.Symlink(targetDir, link); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}

	listing, err := svc.List(&models.ListRequest{Path: "linked-dir", Limit: 100})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(listing.Entries) != 1 || listing.Entries[0].Name != "inside.txt" {
		t.Errorf("entries = %+v", listing.Entries)
	}
	walked, err := svc.Search(&models.SearchRequest{Pattern: "needle", Root: "linked-dir", MaxResults: 100})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(walked.Matches) != 1 || walked.Matches[0].Path != "target-dir/inside.txt" {
		t.Errorf("matches = %+v", walked.Matches)
	}

	outside := filepath.Join(filepath.Dir(root), filepath.Base(root)+"-outside-dir")
	if err := os.Mkdir(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(outside, "outside.txt"), "outside")
	outsideLink := filepath.Join(root, "outside-dir")
	if err := os.Symlink(outside, outsideLink); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	if _, err := svc.List(&models.ListRequest{Path: "outside-dir", Limit: 100}); err == nil {
		t.Errorf("expected list error for escaping directory symlink")
	}
	if _, err := svc.Search(&models.SearchRequest{Pattern: "outside", Root: "outside-dir", MaxResults: 100}); err == nil {
		t.Errorf("expected search error for escaping directory symlink")
	}
}

func readDirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir %s: %v", dir, err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

func ptrInt(v int) *int          { return &v }
func ptrString(v string) *string { return &v }

func TestTextScannerBudgetAndWorkers(t *testing.T) {
	svc, root := newTestService(t)
	svc.limits.MaxFileBytes = 16
	svc.limits.MaxSearchBytes = 48
	names := []string{"a", "b", "c"}
	for _, name := range names {
		writeFile(t, filepath.Join(root, name), strings.Repeat(name, 16))
	}
	workers := make(chan struct{}, 3)
	var scan TextScanner
	hits := scan.Scan(t.Context(), svc, names, []byte("b"), workers)
	if len(hits) != 3 || len(workers) != 0 || scan.used != 48 {
		t.Fatal("batch or budget mismatch")
	}
	for i, h := range hits {
		if h.Err != nil || (h.First >= 0) != (i == 1) || string(h.Data) != strings.Repeat(names[i], 16) {
			t.Fatal(i, h)
		}
	}
	exhausted := scan.Scan(t.Context(), svc, names, []byte("b"), workers)
	if len(exhausted) != 1 || !errors.Is(exhausted[0].Err, ErrSearchBudget) {
		t.Fatal(exhausted)
	}
}

func TestTextScannerSmallFileBatches(t *testing.T) {
	svc, root := newTestService(t)
	names := make([]string, SearchBatch+5)
	for i := range names {
		names[i] = strconv.Itoa(i)
		writeFile(t, filepath.Join(root, names[i]), names[i]+" hit")
	}
	for _, slots := range []int{0, SearchWidth - 1} {
		var scan TextScanner
		workers := make(chan struct{}, slots)
		for offset := 0; offset < len(names); {
			results := scan.Scan(t.Context(), svc, names[offset:], []byte("hit"), workers)
			if len(results) != min(SearchBatch, len(names)-offset) || len(workers) != 0 {
				t.Fatal("incomplete batch or leaked worker slot")
			}
			for i, r := range results {
				name := names[offset+i]
				if r.Err != nil || r.First != len(name)+1 || string(r.Data) != name+" hit" {
					t.Fatal("lost file order", name, r)
				}
			}
			offset += len(results)
		}
	}
}
