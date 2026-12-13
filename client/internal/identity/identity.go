// Package identity stores the long-lived Ed25519 installation identity.
package identity

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"unicode/utf8"

	"minsh/client/internal/fssecure"
)

const (
	privateKeySize = ed25519.SeedSize
	publicKeySize  = ed25519.PublicKeySize
)

// IdentityError indicates that identity state could not be trusted.
type IdentityError struct{ Message string }

func (e *IdentityError) Error() string { return e.Message }

func invalid(message string) error { return &IdentityError{Message: message} }

// Record is the JSON-compatible persisted installation identity.
type Record struct {
	MuxEndpoint string  `json:"mux_endpoint"`
	KeyID       string  `json:"key_id"`
	PrivateKey  string  `json:"private_key"`
	PublicKey   string  `json:"public_key"`
	ConnectorID *string `json:"connector_id"`
	RealmID     *string `json:"realm_id,omitempty"`
}

// EncodeBytes returns unpadded URL-safe base64.
func EncodeBytes(value []byte) string { return base64.RawURLEncoding.EncodeToString(value) }

// DecodeBytes strictly decodes one unpadded URL-safe base64 field.
func DecodeBytes(value string, expectedLength int) ([]byte, error) {
	return decodeBytes(value, expectedLength)
}

func decodeBytes(value string, expected int) ([]byte, error) {
	if value == "" || strings.Contains(value, "=") || len(value)%4 == 1 {
		return nil, invalid("device identity contains invalid key material")
	}
	for _, c := range value {
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return nil, invalid("device identity contains invalid key material")
		}
	}
	b, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil || len(b) != expected || EncodeBytes(b) != value {
		return nil, invalid("device identity contains invalid key material")
	}
	return b, nil
}

// KeyIDForPublicKey derives the server-compatible opaque key identifier.
func KeyIDForPublicKey(publicKey []byte) string {
	digest := sha256.Sum256(publicKey)
	return "ed25519_" + hex.EncodeToString(digest[:])
}

// Generate creates a fresh identity without touching disk.
func Generate(muxEndpoint string) (*Record, error) {
	if muxEndpoint == "" {
		return nil, invalid("device identity endpoint is missing")
	}
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate device identity: %w", err)
	}
	return &Record{MuxEndpoint: muxEndpoint, KeyID: KeyIDForPublicKey(publicKey), PrivateKey: EncodeBytes(privateKey.Seed()), PublicKey: EncodeBytes(publicKey)}, nil
}

// GenerateDeviceIdentity is the descriptive alias for Generate.
func GenerateDeviceIdentity(muxEndpoint string) (*Record, error) { return Generate(muxEndpoint) }

// PrivateKeyFromIdentity validates a record and returns its Ed25519 private key.
func PrivateKeyFromIdentity(record *Record) (ed25519.PrivateKey, error) {
	return record.Validate()
}

// Validate checks private/public/key-id consistency and returns the private key.
func (r *Record) Validate() (ed25519.PrivateKey, error) {
	if r == nil {
		return nil, invalid("device identity is missing")
	}
	if r.MuxEndpoint == "" {
		return nil, invalid("device identity endpoint is missing")
	}
	privateBytes, err := decodeBytes(r.PrivateKey, privateKeySize)
	if err != nil {
		return nil, err
	}
	publicBytes, err := decodeBytes(r.PublicKey, publicKeySize)
	if err != nil {
		return nil, err
	}
	privateKey := ed25519.NewKeyFromSeed(privateBytes)
	if !strings.HasPrefix(r.KeyID, "ed25519_") || !sameBytes(privateKey.Public().(ed25519.PublicKey), publicBytes) || KeyIDForPublicKey(publicBytes) != r.KeyID {
		return nil, invalid("device identity key material does not match")
	}
	return privateKey, nil
}

func sameBytes(a, b []byte) bool { return len(a) == len(b) && string(a) == string(b) }

// CanonicalEnrollmentTranscript serializes the versioned enrollment transcript.
func CanonicalEnrollmentTranscript(enrollmentID, challenge, mode, keyID, audience string, connectorID *string) []byte {
	payload := struct {
		Audience        string  `json:"audience"`
		Challenge       string  `json:"challenge"`
		ConnectorID     *string `json:"connector_id"`
		EnrollmentID    string  `json:"enrollment_id"`
		KeyID           string  `json:"key_id"`
		Mode            string  `json:"mode"`
		ProtocolVersion string  `json:"protocol_version"`
	}{audience, challenge, connectorID, enrollmentID, keyID, mode, "mcp-mux-enrollment-v1"}
	// A map is used solely to match Python's sort_keys=True output.
	ordered := map[string]interface{}{"audience": payload.Audience, "challenge": payload.Challenge, "connector_id": payload.ConnectorID, "enrollment_id": payload.EnrollmentID, "key_id": payload.KeyID, "mode": payload.Mode, "protocol_version": payload.ProtocolVersion}
	return canonicalJSONCompact(ordered)
}

func canonicalJSON(values map[string]interface{}) []byte {
	return canonicalJSONWithSeparators(values, true)
}

func canonicalJSONCompact(values map[string]interface{}) []byte {
	return canonicalJSONWithSeparators(values, false)
}

func canonicalJSONWithSeparators(values map[string]interface{}, spaces bool) []byte {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteByte('{')
	for i, key := range keys {
		if i > 0 && spaces {
			b.WriteString(", ")
		} else if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(pythonJSONString(key))
		if spaces {
			b.WriteString(": ")
		} else {
			b.WriteByte(':')
		}
		b.WriteString(pythonJSONValue(values[key]))
	}
	b.WriteByte('}')
	return []byte(b.String())
}

func pythonJSONValue(value interface{}) string {
	switch value := value.(type) {
	case string:
		return pythonJSONString(value)
	case *string:
		if value == nil {
			return "null"
		}
		return pythonJSONString(*value)
	default:
		encoded, _ := json.Marshal(value)
		return string(encoded)
	}
}

func pythonJSONString(value string) string {
	const hexDigits = "0123456789abcdef"
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range value {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 {
				b.WriteString(`\u00`)
				b.WriteByte(hexDigits[r>>4])
				b.WriteByte(hexDigits[r&0xf])
			} else if r <= 0x7f {
				b.WriteRune(r)
			} else if r <= 0xffff {
				b.WriteString(`\u`)
				for shift := uint(12); ; shift -= 4 {
					b.WriteByte(hexDigits[(r>>shift)&0xf])
					if shift == 0 {
						break
					}
				}
			} else {
				r -= 0x10000
				for _, unit := range []rune{0xd800 + (r >> 10), 0xdc00 + (r & 0x3ff)} {
					b.WriteString(`\u`)
					for shift := uint(12); ; shift -= 4 {
						b.WriteByte(hexDigits[(unit>>shift)&0xf])
						if shift == 0 {
							break
						}
					}
				}
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

// Store persists one active identity and endpoint-keyed pending identities.
type Store struct {
	Path     string
	lockPath string
}

func NewStore(path string) *Store { return &Store{Path: path, lockPath: path + ".lock"} }

func (s *Store) ensureParent() error {
	parent := filepath.Dir(s.Path)
	if err := fssecure.PreparePrivateDir(parent); err != nil {
		return invalid("device identity directory cannot be secured")
	}
	if runtime.GOOS != "windows" {
		if info, err := os.Stat(parent); err == nil && info.Mode().Perm()&0077 != 0 {
			return invalid("device identity directory permissions are too broad")
		}
	}
	return nil
}

func checkPrivate(path string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.Mode().Perm()&0077 != 0 {
		return invalid("device identity file permissions are too broad")
	}
	return nil
}

func (s *Store) Read() (*Record, error) { return s.readPath(s.Path) }

func (s *Store) readPath(path string) (*Record, error) {
	if err := fssecure.RejectSymlinkPath(path); err != nil {
		return nil, invalid("device identity path is unsafe")
	}
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, invalid("device identity file is invalid")
	}
	if err := s.ensureParent(); err != nil {
		return nil, err
	}
	if err := checkPrivate(path); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, invalid("device identity file is invalid")
	}
	if !utf8.Valid(data) {
		return nil, invalid("device identity file is invalid")
	}
	var record Record
	if err := json.Unmarshal(data, &record); err != nil {
		return nil, invalid("device identity file is invalid")
	}
	if _, err := record.Validate(); err != nil {
		return nil, err
	}
	return &record, nil
}

func (s *Store) Write(record *Record) error {
	if _, err := record.Validate(); err != nil {
		return err
	}
	if err := s.ensureParent(); err != nil {
		return err
	}
	return withLock(s.lockPath, func() error { return atomicWrite(s.Path, record) })
}

func (s *Store) GetOrCreate(endpoint string) (*Record, error) {
	if err := s.ensureParent(); err != nil {
		return nil, err
	}
	var result *Record
	err := withLock(s.lockPath, func() error {
		existing, err := s.readPath(s.Path)
		if err != nil {
			return err
		}
		if existing != nil {
			result = existing
			return nil
		}
		if endpoint == "" {
			return invalid("device identity endpoint is missing")
		}
		result, err = Generate(endpoint)
		if err != nil {
			return err
		}
		return atomicWrite(s.Path, result)
	})
	return result, err
}

func (s *Store) pendingPath(endpoint string) string {
	digest := sha256.Sum256([]byte(endpoint))
	return filepath.Join(filepath.Dir(s.Path), filepath.Base(s.Path[:len(s.Path)-len(filepath.Ext(s.Path))])+".pending."+hex.EncodeToString(digest[:])+filepath.Ext(s.Path))
}

func (s *Store) GetOrCreatePending(endpoint string) (*Record, error) {
	if err := s.ensureParent(); err != nil {
		return nil, err
	}
	var result *Record
	err := withLock(s.lockPath, func() error {
		var err error
		result, err = s.readPath(s.pendingPath(endpoint))
		if err != nil {
			return err
		}
		if result != nil {
			if result.MuxEndpoint != endpoint {
				return invalid("pending device identity endpoint mismatch")
			}
			return nil
		}
		if endpoint == "" {
			return invalid("device identity endpoint is missing")
		}
		result, err = Generate(endpoint)
		if err != nil {
			return err
		}
		return atomicWrite(s.pendingPath(endpoint), result)
	})
	return result, err
}
func (s *Store) ReadPending(endpoint string) (*Record, error) {
	if err := s.ensureParent(); err != nil {
		return nil, err
	}
	return s.readPath(s.pendingPath(endpoint))
}

func (s *Store) PromotePending(record *Record, connectorID string, realmID *string) (*Record, error) {
	if record == nil {
		return nil, invalid("device identity is missing")
	}
	if _, err := record.Validate(); err != nil {
		return nil, err
	}
	if err := s.ensureParent(); err != nil {
		return nil, err
	}
	var promoted Record
	err := withLock(s.lockPath, func() error {
		pending, err := s.readPath(s.pendingPath(record.MuxEndpoint))
		if err != nil {
			return err
		}
		if pending == nil || pending.KeyID != record.KeyID || pending.PublicKey != record.PublicKey || pending.PrivateKey != record.PrivateKey {
			return invalid("pending device identity is missing or changed")
		}
		promoted = *pending
		promoted.ConnectorID = &connectorID
		if realmID != nil {
			promoted.RealmID = realmID
		}
		return atomicWrite(s.Path, &promoted)
	})
	return &promoted, err
}

func (s *Store) RemovePending(endpoint string, expectedKeyID *string) error {
	if err := s.ensureParent(); err != nil {
		return err
	}
	return withLock(s.lockPath, func() error {
		path := s.pendingPath(endpoint)
		pending, err := s.readPath(path)
		if err != nil || pending == nil {
			return err
		}
		if expectedKeyID != nil && pending.KeyID != *expectedKeyID {
			return invalid("pending device identity does not match promotion")
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return fssecure.SyncDirectory(filepath.Dir(path))
	})
}

func atomicWrite(path string, record *Record) error {
	if err := fssecure.RejectSymlinkPath(path); err != nil {
		return err
	}
	values := map[string]interface{}{
		"connector_id": record.ConnectorID,
		"key_id":       record.KeyID,
		"mux_endpoint": record.MuxEndpoint,
		"private_key":  record.PrivateKey,
		"public_key":   record.PublicKey,
	}
	if record.RealmID != nil {
		values["realm_id"] = record.RealmID
	}
	data := append(canonicalJSON(values), '\n')
	return fssecure.WritePrivateFile(path, data)
}

func withLock(path string, fn func() error) error {
	if err := fssecure.RejectSymlinkPath(path); err != nil {
		return err
	}
	f, err := openLockFile(path)
	if err != nil {
		return err
	}
	defer f.Close()
	pathInfo, err := os.Lstat(path)
	fileInfo, statErr := f.Stat()
	if err != nil || statErr != nil || !pathInfo.Mode().IsRegular() || !os.SameFile(pathInfo, fileInfo) {
		return errors.New("identity lock path changed during acquisition")
	}
	if runtime.GOOS != "windows" {
		if err = f.Chmod(0600); err != nil {
			return err
		}
	}
	unlock, err := lockFile(f)
	if err != nil {
		return err
	}
	defer unlock()
	return fn()
}
