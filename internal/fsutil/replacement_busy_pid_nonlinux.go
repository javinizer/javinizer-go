//go:build !windows && !linux

package fsutil

import "time"

func replacementProcessStartTimePlatform(int) *time.Time { return nil }
