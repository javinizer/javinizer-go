package history

import (
	"crypto/sha256"
	"io"
	"os"

	"github.com/spf13/afero"
)

type restoredDestIdentity struct {
	known  bool
	info   os.FileInfo
	sum    [32]byte
	hashed bool
}

func restoredDestIdentityFrom(info os.FileInfo) restoredDestIdentity {
	if info == nil {
		return restoredDestIdentity{}
	}
	return restoredDestIdentity{known: true, info: info}
}

func restoredDestIdentityFromContent(info os.FileInfo, sum [32]byte) restoredDestIdentity {
	id := restoredDestIdentityFrom(info)
	id.hashed = true
	id.sum = sum
	return id
}

func hashRestoredDestContent(fs afero.Fs, dest string) ([32]byte, error) {
	src, err := restoreOpenReplacementSource(fs, dest)
	if err != nil {
		return [32]byte{}, err
	}
	defer func() { _ = src.Close() }()
	h := sha256.New()
	buf := make([]byte, 256*1024)
	if _, err := io.CopyBuffer(h, src, buf); err != nil {
		return [32]byte{}, err
	}
	var sum [32]byte
	copy(sum[:], h.Sum(nil))
	return sum, nil
}

func destStillNamesRestoredObject(fs afero.Fs, dest string, id restoredDestIdentity) bool {
	if !id.known {
		return true
	}
	now, err := lstatRestoreSource(fs, dest)
	if err != nil || now == nil || now.Mode()&os.ModeSymlink != 0 || !now.Mode().IsRegular() {
		return false
	}
	if pubDev, pubIno, pubOK := restoreSourceIdentity(id.info); pubOK {
		if nowDev, nowIno, nowOK := restoreSourceIdentity(now); nowOK && (pubDev != nowDev || pubIno != nowIno) {
			return false
		}
	}
	if now.Size() != id.info.Size() || !now.ModTime().Equal(id.info.ModTime()) {
		return false
	}
	if id.hashed {
		cur, herr := hashRestoredDestContent(fs, dest)
		if herr != nil || cur != id.sum {
			return false
		}
	}
	return true
}

var restoredDestStillOurs = destStillNamesRestoredObject
