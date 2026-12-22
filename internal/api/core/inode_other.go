//go:build !unix && !darwin && !linux && !freebsd && !netbsd && !openbsd && !windows

package core

import (
	"os"

	"github.com/javinizer/javinizer-go/internal/api/apperrors"
)

type fileIdentity struct{}

func getFileIdentity(info os.FileInfo) (fileIdentity, error) {
	return fileIdentity{}, apperrors.ErrInodeExtraction
}

func getFileIdentityFromFd(f *os.File) (fileIdentity, error) {
	return fileIdentity{}, apperrors.ErrInodeExtraction
}
