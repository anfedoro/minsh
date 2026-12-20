//go:build !windows

package update

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"minsh/client/internal/paths"
)

func TestVerifiedSwitch(t *testing.T) {
	// Exec must replace only the disposable test subprocess.
	if os.Getenv("MINSH_TEST_REEXEC") == "1" {
		plan, code := stageFixture(t, os.Getenv("MINSH_TEST_DIR"), false)
		if code != "restarting" {
			t.Fatal(code)
		}
		t.Fatal(plan.Activate())
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "minsh")
	if err := os.WriteFile(bin, []byte("original"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		corrupt bool
		want    string
	}{{true, "checksum"}, {false, "config"}} {
		t.Setenv("MINSH_TEST_REJECT", "1")
		if _, code := stageFixture(t, dir, test.corrupt); code != test.want {
			t.Fatal(code)
		}
		if entries, _ := os.ReadDir(dir); len(entries) != 1 {
			t.Fatal("temporary download retained")
		}
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestVerifiedSwitch$")
	cmd.Env = append(os.Environ(), "MINSH_TEST_REEXEC=1", "MINSH_TEST_DIR="+dir, "MINSH_TEST_REJECT=0")
	if out, err := cmd.CombinedOutput(); err != nil || string(out) != "restarted\n" {
		t.Fatalf("%v %s", err, out)
	}
	if data, err := os.ReadFile(bin + ".previous-0.1.0"); err != nil || string(data) != "original" {
		t.Fatal("backup missing")
	}
	if _, code := stageFixture(t, dir, false); code != "backup" {
		t.Fatal(code)
	}
}

func stageFixture(t *testing.T, dir string, corrupt bool) (*Plan, string) {
	t.Helper()
	data := []byte(`#!/bin/sh
case "$1" in
--version) echo "minsh 1.4.0 (source fixture)" ;;
--config) test "$2" = "custom profile" && test "$3" = "--state-dir" && test "$4" = "custom state" && test "$5" = config && test "$6" = validate && test "$MINSH_TEST_REJECT" != 1 ;;
*) echo restarted ;;
esac
`)
	s, f := fixture(t, "1.4.0", data)
	r, code := s.lookup(t.Context())
	if code != "" {
		t.Fatal(code)
	}
	if corrupt {
		f[releases+r.version+"/"+asset()] = []byte("corrupt")
	}
	return s.stage(t.Context(), paths.Paths{ConfigPath: "custom profile", StateDir: "custom state"}, filepath.Join(dir, "minsh"), "0.1.0", r)
}
