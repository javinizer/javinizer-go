//go:build !windows

package config

import "syscall"

func currentProcessUmask() int {
	m := syscall.Umask(0)
	syscall.Umask(m)
	return m
}
