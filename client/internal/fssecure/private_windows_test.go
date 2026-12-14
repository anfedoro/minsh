package fssecure

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func TestClientPlatformACL(t *testing.T) {
	name := filepath.Join(t.TempDir(), "example.toml")
	if err := WritePrivateFileExclusive(name, []byte("example")); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(name)
	if err != nil || !PrivateFile(name, info) {
		t.Fatal("new file is not private", err)
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;BA)(A;;FA;;;SY)(A;;GR;;;WD)(A;;FA;;;OW)")
	if err != nil {
		t.Fatal(err)
	}
	acl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err = windows.SetNamedSecurityInfo(name, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		t.Fatal(err)
	}
	if PrivateFile(name, info) {
		t.Fatal("accepted a file readable by everyone")
	}
}
