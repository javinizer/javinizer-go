//go:build !windows

package main

import "syscall"

func applyUmask(mask int) (oldMask int, applied bool) {
	return syscall.Umask(mask), true
}
