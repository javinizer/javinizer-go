//go:build freebsd || linux || netbsd || solaris

package fsutil

import (
	"os"
	"syscall"

	"github.com/spf13/afero"
)

func boundObjectIdentity(info os.FileInfo) (device, inode uint64, ok bool) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat == nil {
		return 0, 0, false
	}
	return stat.Dev, stat.Ino, true
}

// BoundObjectIdentity captures the kernel identity of the object info describes, for caller-side admission proofs (the verified composites' re-proofs, the workflow's deferred-source binding — see bound_identity_windows.go for the contract and the Windows handle route).
func BoundObjectIdentity(_ afero.Fs, _ string, info os.FileInfo) (device, inode uint64, ok bool) {
	return boundObjectIdentity(info)
}

func streamedHandleIdentity(_ afero.File, info os.FileInfo) (device, inode uint64, ok bool) {
	return boundObjectIdentity(info)
}
