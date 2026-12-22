//go:build darwin || linux

package updater

import "strings"

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

const swapWaitMaxIters = 150
