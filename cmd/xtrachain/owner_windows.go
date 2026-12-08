//go:build windows

package main

import "os"

// Windows has no uid/gid, and the package only installs on Linux: -1 leaves the
// ownership unchanged if this ever builds there.
func uidOf(os.FileInfo) int { return -1 }

func gidOf(os.FileInfo) int { return -1 }
