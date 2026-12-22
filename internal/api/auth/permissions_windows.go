//go:build windows

package auth

import "github.com/spf13/afero"

func enforceCredentialFilePermissions(_ afero.Fs, _ string) error {
	return nil
}
