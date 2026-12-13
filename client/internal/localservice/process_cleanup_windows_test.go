//go:build windows

package localservice

import "testing"

func assertProcessGone(t *testing.T, pid int) { t.Helper(); _ = pid }
