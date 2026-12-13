package paths

import (
	"path/filepath"
	"testing"
)

func TestPlatformDirectoriesMatchPythonPlatformdirs(t *testing.T) {
	home := filepath.FromSlash("/Users/example")
	if got := platformConfigDir("darwin", "", "", home); got != filepath.Join(home, "Library", "Application Support") {
		t.Fatalf("darwin config dir = %q", got)
	}
	if got := platformConfigDir("windows", `C:\Users\example\AppData\Local`, "", home); got != `C:\Users\example\AppData\Local` {
		t.Fatalf("windows config dir = %q", got)
	}
	if got := platformStateDir("darwin", "", `C:\Users\example\AppData\Local`, home); got != filepath.Join(home, "Library", "Application Support", applicationName) {
		t.Fatalf("darwin state dir = %q", got)
	}
	if got := platformStateDir("linux", "/tmp/state", "", home); got != filepath.Join("/tmp/state", applicationName) {
		t.Fatalf("linux state dir = %q", got)
	}
}
