package fsutil

import (
	"errors"
	"fmt"
	"os"

	"github.com/spf13/afero"
)

// ErrRestoreSourceRefused identifies a restore refusal caused by an unsafe source object.
var ErrRestoreSourceRefused = errors.New("restore source refused")

// RestoreSourceRefusedError describes a restore source refusal while preserving ErrRestoreSourceRefused via errors.Is.
type RestoreSourceRefusedError struct {
	Backup string
	Reason string
}

// Error returns a formatted description of the restore source refusal.
func (e *RestoreSourceRefusedError) Error() string {
	return fmt.Sprintf("restore source %s refused: %s", e.Backup, e.Reason)
}

// Unwrap returns ErrRestoreSourceRefused.
func (e *RestoreSourceRefusedError) Unwrap() error { return ErrRestoreSourceRefused }

// LstatIfPossible returns Lstat metadata when fs supports afero.Lstater and falls back to Stat otherwise.
func LstatIfPossible(fs afero.Fs, path string) (os.FileInfo, error) {
	if ls, ok := fs.(afero.Lstater); ok {
		info, _, err := ls.LstatIfPossible(path)
		return info, err
	}
	return fs.Stat(path)
}

// OpenRestoreSourceNoFollow opens path read-only without following a final-component symlink.
func OpenRestoreSourceNoFollow(fsys afero.Fs, path string, refuse func(path, reason string) error) (afero.File, error) {
	f, err := OpenReadOnlyNoFollow(fsys, path)
	if errors.Is(err, ErrOpenNoFollowSymlink) {
		return nil, refuse(path, "backup became a symlink before open")
	}
	return f, err
}

// OpenVerifiedRegularFileSpec configures Lstat + no-follow open + fstat identity verification.
type OpenVerifiedRegularFileSpec struct {
	FS                  afero.Fs
	Path                string
	OpenFn              func(afero.Fs, string) (afero.File, error)
	RecheckSymlinkOnErr bool
	KindLabel           string
	OpenErrPrefix       string
	StatErrPrefix       string
	Refuse              func(path, reason string) error
}

// OpenVerifiedRegularFile validates that spec.Path is a regular non-symlink file, opens it via spec.OpenFn,
// and verifies that the opened handle matches the Lstat object.
func OpenVerifiedRegularFile(spec OpenVerifiedRegularFileSpec) (afero.File, os.FileInfo, os.FileInfo, error) {
	sourceInfo, err := LstatIfPossible(spec.FS, spec.Path)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("%s: %w", spec.OpenErrPrefix, err)
	}
	if sourceInfo == nil {
		return nil, nil, nil, spec.Refuse(spec.Path, "filesystem returned no file information")
	}
	if sourceInfo.Mode()&os.ModeSymlink != 0 {
		return nil, nil, nil, spec.Refuse(spec.Path, spec.KindLabel+" is a symlink")
	}
	if !sourceInfo.Mode().IsRegular() {
		return nil, nil, nil, spec.Refuse(spec.Path, fmt.Sprintf("%s is not a regular file (mode %s)", spec.KindLabel, sourceInfo.Mode()))
	}

	src, err := spec.OpenFn(spec.FS, spec.Path)
	if err != nil {
		if spec.RecheckSymlinkOnErr {
			if currentInfo, lerr := LstatIfPossible(spec.FS, spec.Path); lerr == nil && currentInfo != nil && currentInfo.Mode()&os.ModeSymlink != 0 {
				return nil, nil, nil, spec.Refuse(spec.Path, spec.KindLabel+" became a symlink before open")
			}
		}
		return nil, nil, nil, fmt.Errorf("%s: %w", spec.OpenErrPrefix, err)
	}

	openedInfo, err := src.Stat()
	if err != nil {
		_ = src.Close()
		return nil, nil, nil, fmt.Errorf("%s: %w", spec.StatErrPrefix, err)
	}
	if openedInfo == nil || openedInfo.Mode()&os.ModeSymlink != 0 || !openedInfo.Mode().IsRegular() {
		_ = src.Close()
		return nil, nil, nil, spec.Refuse(spec.Path, "opened object is not a regular file")
	}
	if sourceDev, sourceIno, sourceOK := StatIdentity(sourceInfo); sourceOK {
		if openedDev, openedIno, openedOK := StatIdentity(openedInfo); openedOK && (sourceDev != openedDev || sourceIno != openedIno) {
			_ = src.Close()
			return nil, nil, nil, spec.Refuse(spec.Path, "opened object differs from the Lstat object")
		}
	}
	return src, sourceInfo, openedInfo, nil
}
