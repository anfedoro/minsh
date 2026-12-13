package credentials

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func testRecord(token string) CredentialRecord {
	return CredentialRecord{MuxEndpoint: "https://mux.example.test", ConnectorID: "connector", TunnelID: "tunnel", AccessToken: token}
}

func TestRoundTripAndPythonJSONFormat(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "credentials.json")
	store := NewCredentialStore(path)
	want := testRecord("tök<>& 😀")
	if err := store.Write(want); err != nil {
		t.Fatal(err)
	}
	got, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(*got, want) {
		t.Fatalf("record = %#v, want %#v", *got, want)
	}
	data, _ := os.ReadFile(path)
	if string(data) != `{"access_token": "t\u00f6k<>& \ud83d\ude00", "connector_id": "connector", "mux_endpoint": "https://mux.example.test", "tunnel_id": "tunnel"}`+"\n" {
		t.Fatalf("JSON = %q", data)
	}
	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	if _, ok := fields["realm_id"]; ok {
		t.Fatal("nil realm_id was persisted")
	}
}

func TestPythonJSONFormatWithRealm(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credentials.json")
	if err := NewCredentialStore(path).Write(CredentialRecord{
		MuxEndpoint: "u", ConnectorID: "c", TunnelID: "t", AccessToken: "a", RealmID: stringPtr("r<é😀"),
	}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"access_token": "a", "connector_id": "c", "mux_endpoint": "u", "realm_id": "r<\u00e9\ud83d\ude00", "tunnel_id": "t"}` + "\n"
	if string(data) != want {
		t.Fatalf("JSON = %q, want %q", data, want)
	}
}

func TestAbsentAndMalformedReads(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credentials.json")
	store := NewCredentialStore(path)
	got, err := store.Read()
	if err != nil || got != nil {
		t.Fatalf("absent read = %#v, %v", got, err)
	}
	if err := os.WriteFile(path, []byte(`{"access_token":"secret"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Read(); err == nil {
		t.Fatal("malformed record accepted")
	}
	if err := os.WriteFile(path, []byte(`{"access_token":"secret","connector_id":"c","mux_endpoint":"u","tunnel_id":"t","extra":1}`), 0600); err != nil {
		t.Fatal(err)
	}
	got, err = store.Read()
	if err != nil {
		t.Fatalf("unknown field rejected: %v", err)
	}
	if got.AccessToken != "secret" || got.ConnectorID != "c" || got.MuxEndpoint != "u" || got.TunnelID != "t" {
		t.Fatalf("record with unknown field = %#v", got)
	}
	if err := store.Write(*got); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != `{"access_token": "secret", "connector_id": "c", "mux_endpoint": "u", "tunnel_id": "t"}`+"\n" {
		t.Fatalf("unknown field persisted: %q", data)
	}
}

func TestInvalidUTF8ReadFailsClosed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credentials.json")
	data := append([]byte(`{"access_token":"se`), 0xff)
	data = append(data, []byte(`cret","connector_id":"c","mux_endpoint":"u","tunnel_id":"t"}`)...)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}

	if _, err := NewCredentialStore(path).Read(); err == nil {
		t.Fatal("invalid UTF-8 credential file was accepted")
	} else if !strings.Contains(err.Error(), "credential file is invalid") {
		t.Fatalf("error = %v, want invalid-file failure", err)
	}
}

func TestPrivateAtomicWriteAndCompleteReplacement(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "credentials.json")
	store := NewCredentialStore(path)
	if err := store.Write(testRecord("old")); err != nil {
		t.Fatal(err)
	}
	if err := store.Write(CredentialRecord{MuxEndpoint: "https://mux.example.test", ConnectorID: "new", TunnelID: "new-tunnel", AccessToken: "new", RealmID: stringPtr("realm")}); err != nil {
		t.Fatal(err)
	}
	got, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	if got.ConnectorID != "new" || got.AccessToken != "new" || got.RealmID == nil || *got.RealmID != "realm" {
		t.Fatalf("replacement = %#v", got)
	}
	if runtime.GOOS != "windows" {
		if mode := os.FileMode(mustStat(t, path).Mode().Perm()); mode != 0600 {
			t.Fatalf("file mode = %o", mode)
		}
		if mode := os.FileMode(mustStat(t, filepath.Dir(path)).Mode().Perm()); mode != 0700 {
			t.Fatalf("directory mode = %o", mode)
		}
	}
	if matches, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".credentials.*")); len(matches) != 0 {
		t.Fatalf("temporary files remain: %v", matches)
	}
}

func TestWorldWritableParentFailsClosed(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission behavior does not apply on Windows")
	}
	path := filepath.Join(t.TempDir(), "state", "credentials.json")
	if err := os.MkdirAll(filepath.Dir(path), 0777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Dir(path), 0777); err != nil {
		t.Fatal(err)
	}
	if err := NewCredentialStore(path).Write(testRecord("secret")); err == nil {
		t.Fatal("world-writable credential parent was accepted")
	}
	if mode := os.FileMode(mustStat(t, filepath.Dir(path)).Mode().Perm()); mode != 0777 {
		t.Fatalf("directory mode changed to %o", mode)
	}
}

func TestWorldWritableParentIsRejected(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission behavior does not apply on Windows")
	}
	path := filepath.Join(t.TempDir(), "state", "credentials.json")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Dir(path), 0777); err != nil {
		t.Fatal(err)
	}

	if err := NewCredentialStore(path).Write(testRecord("secret")); err == nil {
		t.Fatal("world-writable credential parent was accepted")
	}
}

func stringPtr(value string) *string { return &value }

func mustStat(t *testing.T, path string) os.FileInfo {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info
}
