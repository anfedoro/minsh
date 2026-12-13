// Package version provides the release identity embedded in the client.
package version

import "strings"

// Release is replaced for release builds with -ldflags -X.
var Release = "dev"

// SourceSHA256 identifies the exact input archive for a packaged client.
var SourceSHA256 = ""

func Identity() string {
	if SourceSHA256 == "" {
		return Current() + " (source local)"
	}
	return Current() + " (source sha256:" + SourceSHA256 + ")"
}

// Current returns a safe non-empty build version.
func Current() string {
	if value := strings.TrimSpace(Release); value != "" {
		return value
	}
	return "dev"
}
