//go:build windows

package workflow

import "os"

const artifactSweepKeyReadFlags = 0

var secureArtifactSweepSecret func(path string, info os.FileInfo) error
