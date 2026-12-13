package filesystem

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	minsherrors "minsh/client/stdio/internal/errors"
	"minsh/client/stdio/internal/models"
)

// replaceFile is the rename primitive used by the atomic mutation helpers.
// It is a package variable so tests can inject failures, mirroring the Python
// tests that monkeypatch os.replace.
var replaceFile = func(root *os.Root, oldname, newname string) error { return root.Rename(oldname, newname) }

// Write creates or hash-guardedly replaces a UTF-8 file atomically.
func (s *Service) Write(req *models.WriteRequest) (*models.WriteResult, error) {
	if int64(len(req.Content)) > s.limits.MaxFileBytes {
		return nil, minsherrors.InvalidInputf("write content exceeds the file byte limit")
	}
	_, logical, err := s.safeMutationPath(req.Path)
	if err != nil {
		return nil, err
	}
	if err := validateHash(req.ExpectedSHA256); err != nil {
		return nil, err
	}
	info, statErr := s.anchor.Stat(logical)
	exists := statErr == nil
	var before *string
	if req.ExpectedSHA256 != nil {
		if !exists || !info.Mode().IsRegular() {
			return nil, minsherrors.Conflictf("Expected existing file is missing: %s", req.Path)
		}
		hash, err := s.hashFile(logical)
		if err != nil {
			return nil, err
		}
		if hash != *req.ExpectedSHA256 {
			return nil, minsherrors.Conflictf("SHA-256 conflict for '%s'", req.Path)
		}
		before = &hash
	}

	parent := filepath.Dir(logical)
	if _, err := s.anchor.Stat(parent); errors.Is(err, os.ErrNotExist) {
		if !req.CreateParents {
			return nil, minsherrors.NotFoundf("Parent directory does not exist: %s", req.Path)
		}
		if err := s.anchor.MkdirAll(parent, 0o755); err != nil {
			return nil, minsherrors.Workspacef("Cannot create parent directory: %v", err)
		}
		if err := s.rejectIndirection(filepath.Join(s.root, parent)); err != nil {
			return nil, err
		}
	}
	if err := s.rejectIndirection(filepath.Join(s.root, parent)); err != nil {
		return nil, err
	}
	if req.ExpectedSHA256 != nil {
		hash, err := s.hashFile(logical)
		if err != nil {
			return nil, err
		}
		if hash != *req.ExpectedSHA256 {
			return nil, minsherrors.Conflictf("SHA-256 conflict for '%s'", req.Path)
		}
	}

	data := []byte(req.Content)
	status := "created"
	if req.ExpectedSHA256 != nil {
		if err := s.atomicReplace(logical, data); err != nil {
			return nil, err
		}
		status = "replaced"
	} else {
		if err := s.atomicCreate(logical, data); err != nil {
			return nil, err
		}
	}
	after, err := s.hashFile(logical)
	if err != nil {
		return nil, err
	}
	return &models.WriteResult{
		Path:         s.resultPath(logical),
		BeforeSHA256: before,
		AfterSHA256:  after,
		BytesWritten: int64(len(data)),
		Status:       status,
	}, nil
}

// ApplyEdit applies one unique or all textual replacements using an expected hash.
func (s *Service) ApplyEdit(req *models.ApplyEditRequest) (*models.ApplyEditResult, error) {
	if req.OldText == "" {
		return nil, minsherrors.InvalidInputf("old_text must not be empty")
	}
	if err := validateHash(&req.ExpectedSHA256); err != nil {
		return nil, err
	}
	_, logical, err := s.safeMutationPath(req.Path)
	if err != nil {
		return nil, err
	}
	info, err := s.anchor.Stat(logical)
	if err != nil || !info.Mode().IsRegular() {
		return nil, minsherrors.NotFoundf("File not found: %s", req.Path)
	}
	raw, err := s.readBytes(logical)
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256(raw)
	before := hex.EncodeToString(digest[:])
	if before != req.ExpectedSHA256 {
		return nil, minsherrors.Conflictf("SHA-256 conflict for '%s'", req.Path)
	}
	text, err := decodeUTF8Strict(raw)
	if err != nil {
		return nil, minsherrors.InvalidInputf("File is not valid UTF-8: %s", req.Path)
	}
	count := strings.Count(text, req.OldText)
	if count == 0 {
		return nil, minsherrors.InvalidInputf("old_text was not found in '%s'", req.Path)
	}
	if count > 1 && !req.ReplaceAll {
		return nil, minsherrors.InvalidInputf("old_text occurs %d times; pass replace_all=true or provide more context", count)
	}
	first := strings.Index(text, req.OldText)
	replacementCount := 1
	if req.ReplaceAll {
		replacementCount = count
	}
	if growth := int64(len(req.NewText)) - int64(len(req.OldText)); growth > 0 && int64(replacementCount) > (s.limits.MaxFileBytes-int64(len(raw)))/growth {
		return nil, minsherrors.InvalidInputf("edit result exceeds the file byte limit")
	}
	var replaced string
	if req.ReplaceAll {
		replaced = strings.ReplaceAll(text, req.OldText, req.NewText)
	} else {
		replaced = strings.Replace(text, req.OldText, req.NewText, 1)
	}
	replacements := 1
	if req.ReplaceAll {
		replacements = count
	}
	startLine := strings.Count(text[:first], "\n") + 1
	var last int
	if req.ReplaceAll {
		last = strings.LastIndex(text, req.OldText)
	} else {
		last = first
	}
	var replacedPrefix string
	if req.ReplaceAll {
		replacedPrefix = strings.ReplaceAll(text[:last], req.OldText, req.NewText)
	} else {
		replacedPrefix = text[:first]
	}
	endLine := strings.Count(replacedPrefix+req.NewText, "\n") + 1

	if err := s.rejectIndirection(filepath.Join(s.root, filepath.Dir(logical))); err != nil {
		return nil, err
	}
	refreshed, err := s.hashFile(logical)
	if err != nil {
		return nil, err
	}
	if refreshed != req.ExpectedSHA256 {
		return nil, minsherrors.Conflictf("SHA-256 conflict for '%s'", req.Path)
	}
	if int64(len(replaced)) > s.limits.MaxFileBytes {
		return nil, minsherrors.InvalidInputf("edit result exceeds the file byte limit")
	}
	if err := s.atomicReplace(logical, []byte(replaced)); err != nil {
		return nil, err
	}
	after, err := s.hashFile(logical)
	if err != nil {
		return nil, err
	}
	return &models.ApplyEditResult{
		Path:         s.resultPath(logical),
		BeforeSHA256: before,
		AfterSHA256:  after,
		Replacements: replacements,
		StartLine:    startLine,
		EndLine:      endLine,
	}, nil
}

// writeTemporary writes data to a fresh same-directory hidden temporary file
// (".{name}.*.tmp"), fsyncs it, and returns its path.
func (s *Service) writeTemporary(target string, data []byte) (string, error) {
	dir := filepath.Dir(target)
	name := filepath.Base(target)
	temporaryPath := filepath.Join(dir, "."+name+"."+rand.Text()+".tmp")
	temporary, err := s.anchor.OpenFile(temporaryPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", minsherrors.Workspacef("Atomic write failed for '%s': %v", name, err)
	}
	written, writeErr := temporary.Write(data)
	syncErr := temporary.Sync()
	closeErr := temporary.Close()
	if writeErr == nil {
		writeErr = io.ErrShortWrite
		if written == len(data) {
			writeErr = nil
		}
	}
	if writeErr == nil && syncErr == nil && closeErr == nil {
		return temporaryPath, nil
	}
	s.unlinkQuiet(temporaryPath)
	if writeErr != nil {
		return "", minsherrors.Workspacef("Atomic write failed for '%s': %v", name, writeErr)
	}
	if syncErr != nil {
		return "", minsherrors.Workspacef("Atomic write failed for '%s': %v", name, syncErr)
	}
	return "", minsherrors.Workspacef("Atomic write failed for '%s': %v", name, closeErr)
}

// atomicReplace replaces an existing file from a fully written same-directory
// temporary file.
func (s *Service) atomicReplace(path string, data []byte) error {
	name := filepath.Base(path)
	temporary, err := s.writeTemporary(path, data)
	if err != nil {
		return err
	}
	defer s.unlinkQuiet(temporary)
	renameErr := replaceFile(s.anchor, temporary, path)
	if renameErr != nil {
		return minsherrors.Workspacef("Atomic write failed for '%s': %v", name, renameErr)
	}
	return nil
}

// atomicCreate creates a file without replacing a target that wins the name
// race. The temporary is fully written first, then O_EXCL reserves the target
// name before the atomic replacement, mirroring the Python implementation.
func (s *Service) atomicCreate(path string, data []byte) error {
	name := filepath.Base(path)
	temporary, err := s.writeTemporary(path, data)
	if err != nil {
		return err
	}
	reserved := false
	committed := false
	defer func() {
		s.unlinkQuiet(temporary)
		if reserved && !committed {
			s.unlinkQuiet(path)
		}
	}()
	descriptor, openErr := s.anchor.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o666)
	if openErr != nil {
		if errors.Is(openErr, os.ErrExist) {
			return minsherrors.Conflictf("File already exists: %s", name)
		}
		return minsherrors.Workspacef("Atomic create failed for '%s': %v", name, openErr)
	}
	reserved = true
	if closeErr := descriptor.Close(); closeErr != nil {
		return minsherrors.Workspacef("Atomic create failed for '%s': %v", name, closeErr)
	}
	if renameErr := replaceFile(s.anchor, temporary, path); renameErr != nil {
		return minsherrors.Workspacef("Atomic create failed for '%s': %v", name, renameErr)
	}
	committed = true
	return nil
}

// validateHash mirrors FilesystemService._validate_hash.
func validateHash(value *string) error {
	if value == nil {
		return nil
	}
	if !isSHA256Hex(*value) {
		return minsherrors.InvalidInputf("expected_sha256 must be a 64-character hexadecimal SHA-256")
	}
	return nil
}

func isSHA256Hex(value string) bool {
	if len(value) != 64 {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}

// readBytes reads only a bounded regular file through the pinned root.
func (s *Service) readBytes(path string) ([]byte, error) {
	data, _, err := s.readRegular(context.Background(), path, s.limits.MaxFileBytes)
	if err != nil {
		return nil, minsherrors.Workspacef("Cannot read workspace file: %s", path)
	}
	return data, nil
}

func (s *Service) hashFile(path string) (string, error) {
	data, err := s.readBytes(path)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:]), nil
}

// decodeUTF8Strict decodes raw bytes as strict UTF-8.
func decodeUTF8Strict(raw []byte) (string, error) {
	if !utf8.Valid(raw) {
		return "", errors.New("invalid utf-8")
	}
	return string(raw), nil
}

func (s *Service) unlinkQuiet(path string) {
	if path == "" {
		return
	}
	_ = s.anchor.Remove(path)
}
