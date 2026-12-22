//go:build !linux && !windows && !darwin

package fsutil

import "testing"

func forceVerifiedTakeFallbackLeg(t *testing.T) { t.Helper() }
