//go:build !windows

package fssecure

import "os"

func secureTemp(f *os.File) error { return f.Chmod(0600) }

// PrivateFile checks that group and other users have no permissions.
func PrivateFile(_ string, info os.FileInfo) bool { return info.Mode().Perm()&0077 == 0 }
