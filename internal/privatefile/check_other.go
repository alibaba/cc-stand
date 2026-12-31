//go:build !windows

// Package privatefile validates credential permissions after an Lstat type check.
package privatefile

import "os"

func Private(_ string, info os.FileInfo) bool   { return info.Mode().Perm()&0077 == 0 }
func OwnerRW(_ string, info os.FileInfo) bool   { return info.Mode().Perm() == 0600 }
func Protected(_ string, info os.FileInfo) bool { return info.Mode().Perm()&0022 == 0 }

func Create(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
}

func CreateTemp(dir string) (*os.File, error) { return os.CreateTemp(dir, ".tmp-*") }

// Unix uses the existing 0700 directory and 0600 file modes.
func ProtectManaged(_ string, _ bool) error { return nil }
