//go:build !windows

package fsutil

import (
	"fmt"
	"os"

	"github.com/spf13/afero"
)

// PublishNoReplace atomically (same-filesystem) publishes staged onto dst WITHOUT replacing an occupied destination: when dst is taken the publish fails with ErrPublishCollision and the existing bytes are never touched.
func PublishNoReplace(fs afero.Fs, src, dst string) error {
	if _, ok := fs.(*afero.OsFs); ok {
		if info, err := os.Lstat(src); err == nil && info.IsDir() {
			return vacateLinkObjectOsFs(src, dst)
		}
		return publishNoReplaceOSFS(src, dst)
	}
	return publishNoReplaceVirtual(fs, src, dst)
}

var (
	publishNoReplaceLink           = os.Link
	publishNoReplaceRemove         = os.Remove
	publishNoReplaceRollbackVerify = func(dst string, srcIdentity os.FileInfo) (bool, error) {
		if srcIdentity == nil {
			return false, os.ErrInvalid
		}
		dstInfo, derr := os.Lstat(dst)
		if derr != nil {
			return false, derr
		}
		return os.SameFile(srcIdentity, dstInfo), nil
	}
	publishNoReplaceRemoveBound = func(src string, before os.FileInfo) error {
		ok, verr := publishNoReplaceStagedVerify(src, before)
		if verr != nil {
			return verr
		}
		if !ok {
			return fmt.Errorf("no-replace staged source %s no longer names the verified inode: %w", src, ErrTakeAsideForeign)
		}
		ok2, verr2 := publishNoReplaceStagedVerify(src, before)
		if verr2 != nil {
			return verr2
		}
		if !ok2 {
			return fmt.Errorf("no-replace staged source %s changed identity between the bound proofs: %w", src, ErrTakeAsideForeign)
		}
		return publishNoReplaceRemove(src)
	}
	publishNoReplaceStagedVerify = func(src string, before os.FileInfo) (bool, error) {
		after, err := os.Lstat(src)
		if err != nil {
			return false, err
		}
		if !os.SameFile(before, after) {
			return false, nil
		}
		if after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
			return false, nil
		}
		return true, nil
	}
)

func publishNoReplaceFallback(src, dst string) error {
	srcIdentity, statErr := os.Lstat(src)
	if statErr != nil {
		return fmt.Errorf("no-replace publish %s -> %s: staged source unidentifiable: %w: %w", src, dst, ErrPublishNoReplaceLinkFailed, statErr)
	}
	if err := publishNoReplaceLink(src, dst); err != nil {
		if os.IsExist(err) {
			return publishCollision(dst)
		}
		if linkUnsupportedClass(err) {
			return fmt.Errorf("no-replace publish %s -> %s: %w; link(2): %w — hard-link operation refused at this source/destination pair; filesystem support or access policy may be responsible", src, dst, ErrPublishNoReplaceUnsupported, err)
		}
		return fmt.Errorf("no-replace publish %s -> %s: %w: %w", src, dst, ErrPublishNoReplaceLinkFailed, err)
	}
	verified, verr := publishNoReplaceStagedVerify(src, srcIdentity)
	switch {
	case verr == nil && verified:
	case verr != nil && os.IsNotExist(verr):
		return nil
	case verr != nil:
		return fmt.Errorf("no-replace publish %s -> %s: staged source reverify indeterminate (%w) — staged name left untouched: %w: %w", src, dst, verr, ErrPublishNoReplaceStagedUnverified, ErrPublishCompleted)
	default:
		return fmt.Errorf("no-replace publish %s -> %s: staged source no longer names the just-linked object (foreign swap or mutation in the link→cleanup window) — staged name left untouched: %w: %w", src, dst, ErrPublishNoReplaceStagedUnverified, ErrPublishCompleted)
	}
	if err := publishNoReplaceRemoveBound(src, srcIdentity); err != nil {
		linked, verr := publishNoReplaceRollbackVerify(dst, srcIdentity)
		switch {
		case verr != nil && os.IsNotExist(verr):
			return fmt.Errorf("no-replace publish %s -> %s: staged cleanup failed: %w", src, dst, err)
		case verr != nil:
			return fmt.Errorf("no-replace publish %s -> %s: staged cleanup failed: %w (AND the destination reverify was indeterminate: %w) — destination untouched: %w", src, dst, err, verr, ErrPublishNoReplaceRollbackUnverified)
		case !linked:
			return fmt.Errorf("no-replace publish %s -> %s: staged cleanup failed: %w (AND the destination no longer names the just-linked inode — foreign occupant preserved): %w", src, dst, err, ErrPublishNoReplaceRollbackUnverified)
		}
		if rbErr := publishNoReplaceRemove(dst); rbErr != nil {
			return fmt.Errorf("no-replace publish %s -> %s: staged cleanup failed: %v (AND publish rollback failed: %w): %w", src, dst, err, rbErr, ErrPublishCompleted)
		}
		return fmt.Errorf("no-replace publish %s -> %s: staged cleanup failed: %w", src, dst, err)
	}
	return nil
}
