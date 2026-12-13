package version

import "testing"

func TestIdentitySeparatesSourceAndProtocolVersion(t *testing.T) {
	oldRelease, oldSource := Release, SourceSHA256
	t.Cleanup(func() { Release, SourceSHA256 = oldRelease, oldSource })
	Release, SourceSHA256 = "1.2.3", ""
	if Identity() != "1.2.3 (source local)" {
		t.Fatal(Identity())
	}
	SourceSHA256 = "abc"
	if Identity() != "1.2.3 (source sha256:abc)" || Current() != "1.2.3" {
		t.Fatal(Identity())
	}
}

func TestCurrentUsesDevDefaultAndBuildOverride(t *testing.T) {
	original := Release
	defer func() { Release = original }()

	Release = "dev"
	if got := Current(); got != "dev" {
		t.Fatalf("Current() = %q, want dev", got)
	}
	Release = "  1.2.3  "
	if got := Current(); got != "1.2.3" {
		t.Fatalf("Current() = %q, want trimmed build version", got)
	}
	Release = ""
	if got := Current(); got != "dev" {
		t.Fatalf("Current() = %q, want safe dev fallback", got)
	}
}
