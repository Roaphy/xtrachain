//go:build !windows

package main

import (
	"os"
	"syscall"
)

// uidOf is the owner of a file, so a root-created password record can be handed
// back to the account that owns the state directory.
func uidOf(info os.FileInfo) int {
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		return int(stat.Uid)
	}
	return -1
}

func gidOf(info os.FileInfo) int {
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		return int(stat.Gid)
	}
	return -1
}
