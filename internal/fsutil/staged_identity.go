package fsutil

import (
	"errors"
	"fmt"
	"os"

	"github.com/spf13/afero"
)

// ErrStagedIdentityMismatch classifies a publish-time proof failure (wave-29, codex P1, PR#215): the O_EXCL-created staged NAME no longer addresses the inode this process staged — a directory writer renamed the staging name away and planted a foreign object (typically a symlink) on it inside the stage→publish window.
var ErrStagedIdentityMismatch = errors.New("staged name no longer names the exclusively staged inode")

// VerifyStagedIdentity proves — at publish time, immediately before a path-based publish — that the staged PATH still names the inode the caller's OPEN staging HANDLE addresses.
func VerifyStagedIdentity(fs afero.Fs, staged string, fh afero.File) error {
	_, err := stagedIdentityProof(fs, staged, fh)
	return err
}

func stagedIdentityProof(fs afero.Fs, staged string, fh afero.File) (os.FileInfo, error) {
	if _, ok := osStagingHandle(fs, fh); !ok {
		return nil, nil
	}
	handleInfo, err := fh.Stat()
	if err != nil {
		return nil, fmt.Errorf("staged identity proof for %s: %w", staged, err)
	}
	nameInfo, lerr := os.Lstat(staged)
	if lerr != nil {
		return nil, fmt.Errorf("staged identity proof for %s: %w", staged, lerr)
	}
	if !os.SameFile(handleInfo, nameInfo) {
		return nil, fmt.Errorf("%w: %s", ErrStagedIdentityMismatch, staged)
	}
	return handleInfo, nil
}
