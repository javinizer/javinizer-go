package fsutil

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/spf13/afero"
)

// CopyFileFs copies a file within the afero filesystem, creating destination directories as needed.
func CopyFileFs(fs afero.Fs, src, dst string) error {
	_, err := CopyFileFsDestReplaced(fs, src, dst)
	return err
}

func prepareCopyOrMoveDest(fs afero.Fs, src, dst string) (bool, error) {
	if err := fs.MkdirAll(filepath.Dir(dst), config.DirPerm); err != nil {
		return false, fmt.Errorf("failed to create destination directory: %w", err)
	}
	return filepath.Clean(src) == filepath.Clean(dst), nil
}

// CopyFileFsDestReplaced is CopyFileFs extended with the PUBLISH-BOUND replacement signal (PR #249 codex P2): destReplaced reports whether the staged replace-publish actually displaced an OCCUPIED destination whose object does not alias the source's own inode — an alias entry (hardlink twin of the source) names no foreign bytes, so displacing it is deliberately NOT a replacement.
func CopyFileFsDestReplaced(fs afero.Fs, src, dst string) (destReplaced bool, err error) {
	if same, err := prepareCopyOrMoveDest(fs, src, dst); err != nil || same {
		return false, err
	}
	return copyFileDataFsDestReplaced(fs, src, dst)
}

// MoveFileFsDestReplaced moves src to dst and reports whether an existing destination was replaced.
func MoveFileFsDestReplaced(fs afero.Fs, src, dst string) (destReplaced bool, err error) {
	if same, err := prepareCopyOrMoveDest(fs, src, dst); err != nil || same {
		return false, err
	}

	srcInfo := publishProbeIdentity(fs, src)
	occupied := publishDisplacesForeign(fs, dst, srcInfo)
	err = fs.Rename(src, dst)
	if err == nil {
		return occupied, nil
	}

	if !isCrossDeviceError(err) {
		return false, fmt.Errorf("failed to move file: %w", err)
	}

	return crossDeviceMoveFsDestReplaced(fs, src, dst)
}

func publishProbeIdentity(fs afero.Fs, name string) os.FileInfo {
	info, _ := asideLstat(fs, name)
	return info
}

func publishDisplacesForeign(fs afero.Fs, dst string, srcInfo os.FileInfo) bool {
	info := publishProbeIdentity(fs, dst)
	if info == nil {
		return false
	}
	if srcInfo != nil && os.SameFile(info, srcInfo) {
		return false
	}
	return true
}

func crossDeviceMoveFsDestReplaced(fs afero.Fs, src, dst string) (bool, error) {
	replaced, err := copyFileDataFsDestReplaced(fs, src, dst)
	if err != nil {
		return replaced, fmt.Errorf("failed to copy file across devices: %w", err)
	}

	if err := fs.Remove(src); err != nil {
		return replaced, fmt.Errorf("%w: failed to remove source after cross-device copy: %w", ErrPublishCompleted, err)
	}

	return replaced, nil
}

func copyFileDataFsDestReplaced(fs afero.Fs, src, dst string) (bool, error) {
	srcFile, err := fs.Open(src)
	if err != nil {
		return false, fmt.Errorf("failed to open source: %w", err)
	}
	defer func() { _ = srcFile.Close() }()

	srcInfo, _ := srcFile.Stat()

	staged, handle, sErr := CreateExclusiveStagingFileModeBestEffort(fs, dst, ".mvstg", noreplaceOrdinal.Add(1), stagingFileMode())
	if sErr != nil {
		return false, fmt.Errorf("failed to create destination: %w", sErr)
	}

	if _, err := io.Copy(handle, srcFile); err != nil {
		DiscardFailedExclusiveStaging(fs, staged, handle)
		return false, fmt.Errorf("failed to copy data: %w", err)
	}

	stagedIdentity := stagingIdentity(handle)

	displacedOccupant := false
	p := StagedPublish{
		FS: fs,
		Publish: func(pfs afero.Fs, stagedName, dest string) error {
			occupied := publishDisplacesForeign(pfs, dest, srcInfo)
			pubErr := ReplaceFile(pfs, stagedName, dest)
			if pubErr == nil && occupied {
				displacedOccupant = true
			}
			return pubErr
		},
		Staged:         staged,
		Handle:         handle,
		Dest:           dst,
		Suffix:         ".mvstg",
		NextOrdinal:    nextNoReplaceOrdinal,
		ModeBestEffort: true,
	}
	if err := PublishStagedBound(p); err != nil {
		discardStagedAfterFailedPublish(fs, staged, stagedIdentity, err)
		return displacedOccupant, fmt.Errorf("failed to rename temp file to destination: %w", err)
	}

	return displacedOccupant, nil
}
