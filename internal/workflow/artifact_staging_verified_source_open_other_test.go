//go:build !windows

package workflow

import "github.com/spf13/afero"

func openSwapPinnedSource(fs afero.Fs, name string) (afero.File, error) { return fs.Open(name) }
