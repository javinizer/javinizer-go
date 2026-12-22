//go:build !windows

package workflow

import (
	"os"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type sysStatInfo struct {
	os.FileInfo
	sys any
}

func (s sysStatInfo) Sys() any { return s.sys }

func TestArtifactSourceIdentityStrongTupleComparator(t *testing.T) {
	base := wfMemFS(t, map[string]string{"/m.mp4": "video payload"})
	info, err := base.Stat("/m.mp4")
	require.NoError(t, err)
	admitted := artifactSourceIdentity{known: true, hasDevIno: true, dev: 0x2A, ino: 0x2B, size: info.Size(), modTime: info.ModTime()}
	same := sysStatInfo{info, &syscall.Stat_t{Dev: 0x2A, Ino: 0x2B}}
	assert.True(t, admitted.matches(base, "/m.mp4", same))
	assert.False(t, admitted.matches(base, "/m.mp4", sysStatInfo{info, &syscall.Stat_t{Dev: 0x2A, Ino: 0x2C}}))
	assert.False(t, admitted.matches(base, "/m.mp4", sysStatInfo{info, &syscall.Stat_t{Dev: 0x30, Ino: 0x2B}}))
	assert.False(t, admitted.matches(base, "/m.mp4", info))
	assert.True(t, artifactSourceIdentity{known: true, size: info.Size(), modTime: info.ModTime()}.matches(base, "/m.mp4", same))
	require.NoError(t, base.MkdirAll("/d", 0o755))
	dirInfo, err := base.Stat("/d")
	require.NoError(t, err)
	assert.False(t, admitted.matches(base, "/m.mp4", sysStatInfo{dirInfo, &syscall.Stat_t{Dev: 0x2A, Ino: 0x2B}}))
}
