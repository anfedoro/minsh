package identity

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

func TestIdentityLifecycleAndPythonJSON(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), "state", "device_identity.json"))
	endpoint := "https://mux.example.test"
	created, err := store.GetOrCreate(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(created.KeyID, "ed25519_") {
		t.Fatalf("unexpected key id: %q", created.KeyID)
	}
	if got, err := store.GetOrCreate(endpoint); err != nil || got.KeyID != created.KeyID {
		t.Fatalf("get-or-create did not converge: %v", err)
	}
	if got, err := store.GetOrCreate("https://other-mux.example.test"); err != nil || got.KeyID != created.KeyID {
		t.Fatalf("get-or-create did not return the existing identity: %v", err)
	}
	loaded, err := store.Read()
	if err != nil || loaded.KeyID != created.KeyID {
		t.Fatalf("read failed: %v", err)
	}
	data, err := os.ReadFile(store.Path)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]interface{}
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	if _, ok := fields["realm_id"]; ok {
		t.Fatal("nil realm_id must be omitted")
	}
	if _, ok := fields["connector_id"]; !ok {
		t.Fatal("connector_id must be present")
	}
	if mode := (mustStat(t, store.Path)).Mode().Perm(); mode != 0600 {
		t.Fatalf("file mode = %o", mode)
	}
	if mode := (mustStat(t, filepath.Dir(store.Path))).Mode().Perm(); mode != 0700 {
		t.Fatalf("directory mode = %o", mode)
	}
}

func TestPythonJSONSerializationVector(t *testing.T) {
	connector := "подключатель"
	realm := "日本"
	record, err := Generate("https://例え.test/<>&")
	if err != nil {
		t.Fatal(err)
	}
	record.ConnectorID = &connector
	record.RealmID = &realm
	path := filepath.Join(t.TempDir(), "device_identity.json")
	if err := atomicWrite(path, record); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	wantPrefix := `{"connector_id": "\u043f\u043e\u0434\u043a\u043b\u044e\u0447\u0430\u0442\u0435\u043b\u044c", "key_id": "`
	if !strings.HasPrefix(string(data), wantPrefix) || !strings.Contains(string(data), `"mux_endpoint": "https://\u4f8b\u3048.test/<>&"`) || !strings.Contains(string(data), `"realm_id": "\u65e5\u672c"}`+"\n") {
		t.Fatalf("persisted JSON is not Python-compatible: %q", data)
	}

	wantTranscript := `{"audience":"https://\u4f8b\u3048.test/<>&","challenge":"\u043c\u0438\u0440","connector_id":"\u043f\u043e\u0434\u043a\u043b\u044e\u0447\u0430\u0442\u0435\u043b\u044c","enrollment_id":"\u65e5\u672c","key_id":"key","mode":"\u6a21\u5f0f","protocol_version":"mcp-mux-enrollment-v1"}`
	if got := string(CanonicalEnrollmentTranscript("日本", "мир", "模式", "key", "https://例え.test/<>&", &connector)); got != wantTranscript {
		t.Fatalf("canonical transcript = %q, want %q", got, wantTranscript)
	}
	wantNilConnector := `{"audience":"audience","challenge":"challenge","connector_id":null,"enrollment_id":"enrollment","key_id":"key","mode":"mode","protocol_version":"mcp-mux-enrollment-v1"}`
	if got := string(CanonicalEnrollmentTranscript("enrollment", "challenge", "mode", "key", "audience", nil)); got != wantNilConnector {
		t.Fatalf("canonical transcript with nil connector = %q, want %q", got, wantNilConnector)
	}
}

func TestPendingPromotionPreservesRealmAndRemoves(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), "state", "device_identity.json"))
	endpoint := "https://mux.example.test"
	pending, err := store.GetOrCreatePending(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	reused, err := store.GetOrCreatePending(endpoint)
	if err != nil || reused.KeyID != pending.KeyID {
		t.Fatalf("pending did not converge: %v", err)
	}
	realm := "realm-a"
	if _, err = store.PromotePending(pending, "connector", &realm); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.Read(); got.ConnectorID == nil || *got.ConnectorID != "connector" || *got.RealmID != realm {
		t.Fatal("promotion fields were not persisted")
	}
	if err = store.RemovePending(endpoint, &pending.KeyID); err != nil {
		t.Fatal(err)
	}
	if got, err := store.ReadPending(endpoint); err != nil || got != nil {
		t.Fatalf("pending was not removed: %v", err)
	}
}

func TestIdentityFailsClosedAndCrossChecksKeys(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), "state", "device_identity.json"))
	record, err := Generate("https://mux.example.test")
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Write(record); err != nil {
		t.Fatal(err)
	}
	record.PublicKey = EncodeBytes(make([]byte, 32))
	if err = store.Write(record); err == nil {
		t.Fatal("mismatched key material was accepted")
	}
	if err = os.WriteFile(store.Path, []byte("not json"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = store.Read(); err == nil {
		t.Fatal("malformed identity was accepted")
	}
	if err = os.WriteFile(store.Path, []byte(`{"mux_endpoint":"x"}`), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err = store.Read(); err == nil {
		t.Fatal("unsafe identity was accepted")
	}
}

func TestIdentityLockRejectsSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlink regression")
	}
	root := t.TempDir()
	store := NewStore(filepath.Join(root, "device_identity.json"))
	target := filepath.Join(root, "outside.lock")
	if err := os.WriteFile(target, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, store.lockPath); err != nil {
		t.Fatal(err)
	}
	if _, err := store.GetOrCreate("https://mux.example.test"); err == nil {
		t.Fatal("symlinked identity lock was accepted")
	}
}

func TestConcurrentFirstIdentityAcquisitionConverges(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), "device_identity.json"))
	const workers = 8
	results := make(chan *Record, workers)
	errorsCh := make(chan error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			record, err := store.GetOrCreate("https://mux.example.test")
			results <- record
			errorsCh <- err
		}()
	}
	wg.Wait()
	close(results)
	close(errorsCh)
	for err := range errorsCh {
		if err != nil {
			t.Fatalf("concurrent acquisition failed: %v", err)
		}
	}
	var keyID string
	for record := range results {
		if record == nil {
			t.Fatal("concurrent acquisition returned no identity")
		}
		if keyID == "" {
			keyID = record.KeyID
		} else if record.KeyID != keyID {
			t.Fatalf("concurrent acquisition diverged: %q != %q", record.KeyID, keyID)
		}
	}
}

func TestIdentityRejectsInvalidUTF8(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), "state", "device_identity.json"))
	record, err := Generate("https://mux.example.test")
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Write(record); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	invalidEndpoint := append([]byte("https://mux.example."), 0xff)
	invalidEndpoint = append(invalidEndpoint, []byte("test")...)
	data = bytes.Replace(data, []byte(record.MuxEndpoint), invalidEndpoint, 1)
	if err = os.WriteFile(store.Path, data, 0600); err != nil {
		t.Fatal(err)
	}

	_, err = store.Read()
	var identityErr *IdentityError
	if !errors.As(err, &identityErr) || identityErr.Message != "device identity file is invalid" {
		t.Fatalf("invalid UTF-8 identity error = %v, want IdentityError for invalid file", err)
	}
}

func TestIdentityFailsClosedWithoutEndpoint(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), "state", "device_identity.json"))
	record, err := Generate("https://mux.example.test")
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Write(record); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]interface{}
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	for _, endpoint := range []interface{}{"", nil} {
		fields["mux_endpoint"] = endpoint
		data, err = json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(store.Path, append(data, '\n'), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err = store.Read(); err == nil {
			t.Fatalf("identity with endpoint %v was accepted", endpoint)
		}
	}
}

func TestGetOrCreateRejectsEmptyEndpointBeforeCreation(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), "state", "device_identity.json"))

	for name, create := range map[string]func() (*Record, error){
		"active":  func() (*Record, error) { return store.GetOrCreate("") },
		"pending": func() (*Record, error) { return store.GetOrCreatePending("") },
	} {
		t.Run(name, func(t *testing.T) {
			record, err := create()
			var identityErr *IdentityError
			if record != nil || !errors.As(err, &identityErr) || identityErr.Message != "device identity endpoint is missing" {
				t.Fatalf("empty endpoint result = (%v, %v), want IdentityError", record, err)
			}
		})
	}
	if _, err := os.Stat(store.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("empty endpoint created active identity: %v", err)
	}
	if pending, err := store.ReadPending(""); err != nil || pending != nil {
		t.Fatalf("empty endpoint created pending identity: (%v, %v)", pending, err)
	}

	existing, err := store.GetOrCreate("https://mux.example.test")
	if err != nil {
		t.Fatal(err)
	}
	got, err := store.GetOrCreate("")
	if err != nil || got.KeyID != existing.KeyID {
		t.Fatalf("existing identity was not reused for empty endpoint: %v", err)
	}
}

func mustStat(t *testing.T, path string) os.FileInfo {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info
}
