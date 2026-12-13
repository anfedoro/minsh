// Package credentials provides private, atomic persistence for one tunnel
// credential record.
package credentials

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"minsh/client/internal/fssecure"
	"minsh/client/internal/paths"
)

const defaultCredentialFilename = "credentials.json"

// CredentialError reports credentials that cannot safely be used.
type CredentialError struct {
	Message string
	Err     error
}

func (e *CredentialError) Error() string {
	if e.Err == nil {
		return e.Message
	}
	return fmt.Sprintf("%s: %v", e.Message, e.Err)
}

func (e *CredentialError) Unwrap() error { return e.Err }

// CredentialRecord is the complete persisted credential state for one tunnel.
type CredentialRecord struct {
	MuxEndpoint string  `json:"mux_endpoint"`
	ConnectorID string  `json:"connector_id"`
	TunnelID    string  `json:"tunnel_id"`
	AccessToken string  `json:"access_token"`
	RealmID     *string `json:"realm_id,omitempty"`
}

// Validate checks the fields required for a usable complete record.
func (r CredentialRecord) Validate() error {
	fields := []struct {
		name  string
		value string
	}{
		{"mux_endpoint", r.MuxEndpoint},
		{"connector_id", r.ConnectorID},
		{"tunnel_id", r.TunnelID},
		{"access_token", r.AccessToken},
	}
	for _, field := range fields {
		if field.value == "" {
			return fmt.Errorf("%s must not be empty", field.name)
		}
	}
	if r.RealmID != nil && *r.RealmID == "" {
		return errors.New("realm_id must not be empty when present")
	}
	return nil
}

// CredentialStore stores one complete record at Path.
type CredentialStore struct {
	Path string
}

// NewCredentialStore creates a store. An empty path selects the platform state
// directory used by minsh-client.
func NewCredentialStore(path string) *CredentialStore {
	if path == "" {
		path = DefaultCredentialPath()
	}
	return &CredentialStore{Path: path}
}

// DefaultCredentialPath returns the default credentials.json path.
func DefaultCredentialPath() string {
	return paths.Default().CredentialsPath
}

// Read returns nil only when the credential file is absent.
func (s *CredentialStore) Read() (*CredentialRecord, error) {
	if err := fssecure.RejectSymlinkPath(s.Path); err != nil {
		return nil, &CredentialError{Message: "credential path is unsafe", Err: err}
	}
	data, err := os.ReadFile(s.Path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, &CredentialError{Message: "credential file cannot be read", Err: err}
	}
	if !utf8.Valid(data) {
		return nil, &CredentialError{Message: "credential file is invalid", Err: errors.New("invalid UTF-8")}
	}
	if err := ensurePrivateParent(filepath.Dir(s.Path)); err != nil {
		return nil, err
	}
	if !isWindows() {
		info, err := os.Stat(s.Path)
		if err != nil {
			return nil, &CredentialError{Message: "credential file cannot be inspected", Err: err}
		}
		if info.Mode().Perm()&0077 != 0 {
			return nil, &CredentialError{Message: "credential file permissions are too broad"}
		}
	}
	var record CredentialRecord
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	if err := decoder.Decode(&record); err != nil {
		return nil, &CredentialError{Message: "credential file is invalid", Err: err}
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return nil, &CredentialError{Message: "credential file is invalid", Err: errors.New("trailing JSON data")}
		}
		return nil, &CredentialError{Message: "credential file is invalid", Err: err}
	}
	if err := record.Validate(); err != nil {
		return nil, &CredentialError{Message: "credential file is invalid", Err: err}
	}
	return &record, nil
}

// Write atomically replaces the complete credential record.
func (s *CredentialStore) Write(record CredentialRecord) error {
	if err := record.Validate(); err != nil {
		return &CredentialError{Message: "credentials are invalid", Err: err}
	}
	parent := filepath.Dir(s.Path)
	if err := ensurePrivateParent(parent); err != nil {
		return err
	}
	if err := fssecure.RejectSymlinkPath(s.Path); err != nil {
		return &CredentialError{Message: "credential path is unsafe", Err: err}
	}
	payload := marshalPythonRecord(record)
	temporary, err := fssecure.CreatePrivateTemp(parent, ".credentials.*")
	if err != nil {
		return &CredentialError{Message: "credential temporary file cannot be created", Err: err}
	}
	temporaryPath := temporary.Name()
	removeTemporary := true
	defer func() {
		_ = temporary.Close()
		if removeTemporary {
			_ = os.Remove(temporaryPath)
		}
	}()
	if err := temporary.Chmod(0600); err != nil && !isWindows() {
		return &CredentialError{Message: "credential temporary file cannot be secured", Err: err}
	}
	if _, err := temporary.Write(payload); err != nil {
		return &CredentialError{Message: "credentials cannot be written", Err: err}
	}
	if err := fssecure.FinalizePrivateTemp(temporary, s.Path); err != nil {
		return &CredentialError{Message: "credential file cannot be replaced", Err: err}
	}
	removeTemporary = false
	return nil
}

// marshalPythonRecord matches json.dumps(record.model_dump(mode="json"), sort_keys=True).
func marshalPythonRecord(record CredentialRecord) []byte {
	fields := []struct {
		key   string
		value string
	}{
		{"access_token", record.AccessToken},
		{"connector_id", record.ConnectorID},
		{"mux_endpoint", record.MuxEndpoint},
	}
	if record.RealmID != nil {
		fields = append(fields, struct {
			key   string
			value string
		}{"realm_id", *record.RealmID})
	}
	fields = append(fields, struct {
		key   string
		value string
	}{"tunnel_id", record.TunnelID})

	payload := []byte{'{'}
	for i, field := range fields {
		if i > 0 {
			payload = append(payload, ',', ' ')
		}
		payload = appendPythonJSONString(payload, field.key)
		payload = append(payload, ':', ' ')
		payload = appendPythonJSONString(payload, field.value)
	}
	return append(payload, '}', '\n')
}

func appendPythonJSONString(dst []byte, value string) []byte {
	const hex = "0123456789abcdef"

	dst = append(dst, '"')
	for _, r := range value {
		switch r {
		case '"':
			dst = append(dst, '\\', '"')
		case '\\':
			dst = append(dst, '\\', '\\')
		case '\b':
			dst = append(dst, '\\', 'b')
		case '\f':
			dst = append(dst, '\\', 'f')
		case '\n':
			dst = append(dst, '\\', 'n')
		case '\r':
			dst = append(dst, '\\', 'r')
		case '\t':
			dst = append(dst, '\\', 't')
		default:
			switch {
			case r < 0x20:
				dst = append(dst, '\\', 'u', '0', '0', hex[r>>4], hex[r&0xf])
			case r < 0x80:
				dst = append(dst, byte(r))
			case r <= 0xffff:
				dst = appendUnicodeEscape(dst, uint16(r), hex)
			default:
				r -= 0x10000
				dst = appendUnicodeEscape(dst, uint16(0xd800+(r>>10)), hex)
				dst = appendUnicodeEscape(dst, uint16(0xdc00+(r&0x3ff)), hex)
			}
		}
	}
	return append(dst, '"')
}

func appendUnicodeEscape(dst []byte, value uint16, hex string) []byte {
	return append(dst, '\\', 'u', hex[value>>12], hex[(value>>8)&0xf], hex[(value>>4)&0xf], hex[value&0xf])
}

func ensurePrivateParent(path string) error {
	if err := fssecure.PreparePrivateDir(path); err != nil {
		return &CredentialError{Message: "credential directory cannot be secured", Err: err}
	}
	return nil
}

func isWindows() bool { return os.PathSeparator == '\\' }
