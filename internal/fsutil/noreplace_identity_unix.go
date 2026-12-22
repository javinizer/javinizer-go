//go:build !windows

package fsutil

import (
	"fmt"
	"syscall"
)

func noClobberDirIdentity(path string) string {
	info, err := noClobberProbeStat(path)
	if err != nil {
		return ""
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return ""
	}
	return fmt.Sprintf("%x:%x", stat.Dev, stat.Ino)
}
