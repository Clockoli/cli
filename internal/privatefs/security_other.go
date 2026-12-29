//go:build !windows

// Package privatefs checks native private directories without changing
// pre-existing caller permissions.
package privatefs

import "os"

func Perm(_ string, info os.FileInfo) os.FileMode  { return info.Mode().Perm() }
func Mkdir(path string, mode os.FileMode) error    { return os.Mkdir(path, mode) }
func MkdirAll(path string, mode os.FileMode) error { return os.MkdirAll(path, mode) }
func SyncDirectory(f *os.File) error               { return f.Sync() }
func Replace(from, to string) error                { return os.Rename(from, to) }
