//go:build windows

package main

func applyUmask(_ int) (oldMask int, applied bool) {
	return 0, false
}
