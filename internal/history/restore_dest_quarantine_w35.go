package history

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/afero"
)

func removeRestoredDestQuarantined(fs afero.Fs, dest, phase string, id restoredDestIdentity) error {
	hold, err := quarantineRestoredDestForUnlink(fs, dest, phase, id)
	if err != nil {
		return err
	}
	return hold.RemoveVerified()
}

func quarantineRestoredDestForUnlink(fs afero.Fs, dest, phase string, id restoredDestIdentity) (*replacementBackupQuarantine, error) {
	absoluteDest, _ := filepath.Abs(dest)
	pre, lerr := lstatRestoreSource(fs, dest)
	switch {
	case lerr != nil:
		return nil, fmt.Errorf("%s cannot bind restored destination %s for the undo unlink: %w — nothing removed", phase, absoluteDest, lerr)
	case pre == nil || pre.Mode()&os.ModeSymlink != 0 || !pre.Mode().IsRegular():
		return nil, fmt.Errorf("%s refused the undo unlink of restored destination %s: the name no longer addresses the published regular file — foreign bytes preserved, nothing removed", phase, absoluteDest)
	}
	if id.known {
		if pubDev, pubIno, pubOK := restoreSourceIdentity(id.info); pubOK {
			if preDev, preIno, preOK := restoreSourceIdentity(pre); preOK && (pubDev != preDev || pubIno != preIno) {
				return nil, fmt.Errorf("%s refused the undo unlink of restored destination %s: a substituted object answers the name since the publish (dev/inode mismatch) — foreign bytes preserved, nothing removed", phase, absoluteDest)
			}
		}
		if pre.Size() != id.info.Size() || !pre.ModTime().Equal(id.info.ModTime()) {
			return nil, fmt.Errorf("%s refused the undo unlink of restored destination %s: the occupant metadata no longer matches the published restore object — foreign bytes preserved, nothing removed", phase, absoluteDest)
		}
	}
	if id.known && id.hashed {
		curSum, herr := hashRestoredDestContent(fs, dest)
		switch {
		case herr != nil:
			return nil, fmt.Errorf("%s cannot bind restored destination %s for the undo unlink: %w — nothing removed", phase, absoluteDest, herr)
		case curSum != id.sum:
			return nil, fmt.Errorf("%s refused the undo unlink of restored destination %s: the occupant content no longer matches the published restore bytes — foreign bytes preserved, nothing removed", phase, absoluteDest)
		}
	}
	return quarantineVerifiedBackup(fs, dest, phase, nil, pre)
}
