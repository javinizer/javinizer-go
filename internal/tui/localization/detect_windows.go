//go:build windows

package localization

import (
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	kernel32                     = windows.NewLazySystemDLL("kernel32.dll")
	procGetUserDefaultLocaleName = kernel32.NewProc("GetUserDefaultLocaleName")
)

const localeNameMaxLen = 85

func getUserDefaultLocaleName() string {
	buf := make([]uint16, localeNameMaxLen)
	r1, _, _ := procGetUserDefaultLocaleName.Call(
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(localeNameMaxLen),
	)
	if r1 == 0 {
		return ""
	}
	return windows.UTF16ToString(buf)
}

func detectPlatformLocale() []string {
	if envTags := detectFromEnv(os.Getenv); len(envTags) > 0 {
		return envTags
	}
	if name := getUserDefaultLocaleName(); name != "" {
		return []string{name}
	}
	return nil
}
