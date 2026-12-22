//go:build windows

package core

import (
	"os"
	"syscall"

	"github.com/javinizer/javinizer-go/internal/api/apperrors"
)

type fileIdentity struct {
	volumeSerialNumber uint32
	fileIndexHigh      uint32
	fileIndexLow       uint32
}

func getFileIdentity(info os.FileInfo) (fileIdentity, error) {
	return fileIdentity{}, apperrors.ErrInodeExtraction
}

func getFileIdentityFromFd(f *os.File) (fileIdentity, error) {
	var info syscall.ByHandleFileInformation
	err := syscall.GetFileInformationByHandle(syscall.Handle(f.Fd()), &info)
	if err != nil {
		return fileIdentity{}, err
	}
	return fileIdentity{
		volumeSerialNumber: info.VolumeSerialNumber,
		fileIndexHigh:      info.FileIndexHigh,
		fileIndexLow:       info.FileIndexLow,
	}, nil
}
