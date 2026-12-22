package fsutil

import (
	"fmt"
	"os"

	"github.com/spf13/afero"
)

// SyncStagedMetadata prepares an owned native staging handle for a durable journal seal.
func SyncStagedMetadata(fs afero.Fs, file afero.File, source os.FileInfo) error {
	native, ok := osStagingHandle(fs, file)
	if !ok {
		return fmt.Errorf("durable staging requires a native file handle")
	}
	RestoreStagingOwnership(fs, file, source)
	if mode := source.Mode().Perm(); !nativeStagingModeMatches(native, mode) {
		if err := stagedHandleChmod(native, mode); err != nil {
			return err
		}
	}
	if err := stagedHandleChtimes(native.Fd(), source.ModTime(), source.ModTime()); err != nil {
		return err
	}
	return file.Sync()
}
