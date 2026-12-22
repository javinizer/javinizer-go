//go:build !windows

package localization

import "os"

func detectPlatformLocale() []string {
	return detectFromEnv(os.Getenv)
}
