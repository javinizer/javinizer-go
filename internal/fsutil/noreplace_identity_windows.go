//go:build windows

package fsutil

func noClobberDirIdentity(string) string { return "" }
