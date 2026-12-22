//go:build linux

package fsutil

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

func makeW21ProcStat(comm, field22 string) string {
	fields := make([]string, 20)
	for i := range fields {
		fields[i] = "0"
	}
	fields[0], fields[19] = "S", field22
	return "123 (" + comm + ") " + strings.Join(fields, " ")
}

func stubLinuxProc(t *testing.T, read func(string) ([]byte, error), clock int64) {
	t.Helper()
	oldRead, oldClock := replacementReadProcFile, replacementLinuxClockTicks
	if read != nil {
		replacementReadProcFile = read
	}
	replacementLinuxClockTicks = func() int64 { return clock }
	t.Cleanup(func() {
		replacementReadProcFile = oldRead
		replacementLinuxClockTicks = oldClock
	})
}

func TestReplacementBusyW20_LinuxProcessStartTimeConversion(t *testing.T) {
	stat := makeW21ProcStat("poster", "250")
	stubLinuxProc(t, func(p string) ([]byte, error) {
		switch p {
		case "/proc/123/stat":
			return []byte(stat), nil
		case "/proc/stat":
			return []byte("cpu 1 2 3\nbtime 1000\n"), nil
		default:
			return nil, errors.New("unexpected proc path")
		}
	}, 100)
	start := replacementProcessStartTimePlatform(123)
	require.NotNil(t, start)
	require.Equal(t, time.Unix(1002, 500*int64(time.Millisecond)), *start)
}

func TestReplacementBusyW20_LinuxProcessStartTimeFailureFallsBack(t *testing.T) {
	validStat, validBoot := []byte(makeW21ProcStat("poster", "250")), []byte("btime 1000\n")
	overflowStat := []byte(makeW21ProcStat("poster", fmt.Sprint(int64(^uint64(0)>>1))))
	oldRead, oldClock := replacementReadProcFile, replacementLinuxClockTicks
	t.Cleanup(func() { replacementReadProcFile, replacementLinuxClockTicks = oldRead, oldClock })
	for _, tc := range []struct {
		name  string
		read  func(string) ([]byte, error)
		clock int64
	}{
		{"pid stat read error", func(string) ([]byte, error) { return nil, errors.New("stat unavailable") }, 100},
		{"pid stat parse error", func(p string) ([]byte, error) {
			if p == "/proc/123/stat" {
				return []byte("malformed"), nil
			}
			return validBoot, nil
		}, 100},
		{"boot read error", func(p string) ([]byte, error) {
			if p == "/proc/123/stat" {
				return validStat, nil
			}
			return nil, errors.New("boot unavailable")
		}, 100},
		{"boot parse error", func(p string) ([]byte, error) {
			if p == "/proc/123/stat" {
				return validStat, nil
			}
			return []byte("btime not-a-number\n"), nil
		}, 100},
		{"clock ticks unavailable", func(p string) ([]byte, error) {
			if p == "/proc/123/stat" {
				return validStat, nil
			}
			return validBoot, nil
		}, 0},
		{"duration overflow", func(p string) ([]byte, error) {
			if p == "/proc/123/stat" {
				return overflowStat, nil
			}
			return validBoot, nil
		}, 100},
	} {
		t.Run(tc.name, func(t *testing.T) {
			replacementReadProcFile = tc.read
			replacementLinuxClockTicks = func() int64 { return tc.clock }
			require.Nil(t, replacementProcessStartTimePlatform(123))
		})
	}
	require.Nil(t, replacementProcessStartTimePlatform(0))
}

func TestReplacementBusyW21_LinuxDefaultClockTicksSeam(t *testing.T) {
	require.Equal(t, int64(100), replacementLinuxClockTicks())
}

func TestReplacementBusyW21_LinuxProcStartTicksParserBounds(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   string
		ok   bool
		want int64
	}{
		{"close paren is final byte", "123 (comm)", false, 0},
		{"too few fields", "123 (comm) S 1 2 3", false, 0},
		{"start field not numeric", makeW21ProcStat("comm", "not-a-number"), false, 0},
		{"start field negative", makeW21ProcStat("comm", "-1"), false, 0},
		{"comm with inner paren parses via last paren", makeW21ProcStat("weird) name", "250"), true, 250},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := parseReplacementLinuxProcStartTicks(tc.in)
			require.Equal(t, tc.ok, ok)
			if tc.ok {
				require.Equal(t, tc.want, got)
			}
		})
	}
}

func TestReplacementBusyW21_LinuxBootSecondsParserBounds(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   string
		ok   bool
		want int64
	}{
		{"two-field non-btime line skipped", "intr 9\nbtime 1234\n", true, 1234},
		{"no btime line at all", "cpu 1 2 3\nintr 9\n", false, 0},
		{"btime value not numeric", "cpu 1 2 3\nbtime nope\n", false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := parseReplacementLinuxBootSeconds(tc.in)
			require.Equal(t, tc.ok, ok)
			if tc.ok {
				require.Equal(t, tc.want, got)
			}
		})
	}
}

func TestReplacementBusyW21_LinuxStartTimeParserArmsThroughSeam(t *testing.T) {
	validBoot := []byte("cpu 0 0 0\nbtime 1000\n")
	for _, tc := range []struct {
		name string
		stat string
		want *time.Time
	}{
		{"trailing paren stat falls back", "321 (comm)", nil},
		{"short stat falls back", "321 (comm) S 1 2 3", nil},
		{"negative start field falls back", makeW21ProcStat("comm", "-1"), nil},
		{"success with fractional remainder", makeW21ProcStat("comm", "123"), func() *time.Time { v := time.Unix(1000, 0).Add(30*time.Second + 750*time.Millisecond); return &v }()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stubLinuxProc(t, func(p string) ([]byte, error) {
				if p == "/proc/321/stat" {
					return []byte(tc.stat), nil
				}
				return validBoot, nil
			}, 4)
			got := replacementProcessStartTimePlatform(321)
			if tc.want == nil {
				require.Nil(t, got)
			} else {
				require.NotNil(t, got)
				require.Equal(t, *tc.want, *got)
			}
		})
	}
}

func TestStagedHandleChtimesOldKernelFallbackKeepsOwnedInode(t *testing.T) {
	for _, oldErr := range []error{unix.ENOENT, unix.EINVAL} {
		t.Run(oldErr.Error(), func(t *testing.T) {
			dir := t.TempDir()
			stage, held := filepath.Join(dir, "stage"), filepath.Join(dir, "held")
			file, err := os.Create(stage)
			require.NoError(t, err)
			defer file.Close()
			require.NoError(t, os.Rename(stage, held))
			writeFileOS(t, stage, "replacement", 0o600)
			untouched := time.Unix(1600000000, 0)
			require.NoError(t, os.Chtimes(stage, untouched, untouched))
			atime, mtime := time.Unix(1650000000, 123), time.Unix(1650000100, 456)
			calls := 0
			err = stagedHandleChtimesWithUtimes(file.Fd(), atime, mtime, func(fd int, p string, ts []unix.Timespec, flags int) error {
				calls++
				require.Equal(t, []unix.Timespec{unix.NsecToTimespec(atime.UnixNano()), unix.NsecToTimespec(mtime.UnixNano())}, ts)
				if calls == 1 {
					require.Equal(t, int(file.Fd()), fd)
					require.Empty(t, p)
					require.Equal(t, unix.AT_EMPTY_PATH, flags)
					return oldErr
				}
				require.Equal(t, unix.AT_FDCWD, fd)
				require.Equal(t, "/proc/self/fd/"+strconv.Itoa(int(file.Fd())), p)
				require.Zero(t, flags)
				return unix.UtimesNanoAt(fd, p, ts, flags)
			})
			require.NoError(t, err)
			require.Equal(t, 2, calls)
			var hs, rs unix.Stat_t
			require.NoError(t, unix.Stat(held, &hs))
			require.NoError(t, unix.Stat(stage, &rs))
			require.Equal(t, atime.UnixNano(), hs.Atim.Nano())
			require.Equal(t, mtime.UnixNano(), hs.Mtim.Nano())
			require.Equal(t, untouched.UnixNano(), rs.Atim.Nano())
			require.Equal(t, untouched.UnixNano(), rs.Mtim.Nano())
			require.Equal(t, "replacement", mustReadOS(t, stage))
		})
	}
}

func TestStagedHandleChtimesKernelErrors(t *testing.T) {
	for _, tc := range []struct {
		name            string
		first, fallback error
		wantCalls       int
	}{
		{"native success", nil, nil, 1},
		{"permission denied", unix.EPERM, nil, 1},
		{"bad descriptor", unix.EBADF, nil, 1},
		{"missing proc alias", unix.EINVAL, unix.ENOENT, 2},
		{"fallback denied", unix.ENOENT, unix.EACCES, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			ts := time.Unix(1650000000, 0)
			err := stagedHandleChtimesWithUtimes(123, ts, ts, func(int, string, []unix.Timespec, int) error {
				calls++
				if calls == 1 {
					return tc.first
				}
				return tc.fallback
			})
			require.Equal(t, tc.wantCalls, calls)
			want := tc.first
			if tc.wantCalls == 2 {
				want = tc.fallback
			}
			if want == nil {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, want)
			}
		})
	}
}

func TestStagedHandleChtimesFollowsRenamedInode(t *testing.T) {
	dir := t.TempDir()
	stage, renamed := filepath.Join(dir, "stage"), filepath.Join(dir, "renamed")
	file, err := os.Create(stage)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, file.Close()) })
	_, err = file.WriteString("owned staging bytes")
	require.NoError(t, err)
	require.NoError(t, os.Rename(stage, renamed))
	writeFileOS(t, stage, "replacement bytes", 0o600)
	replTime := time.Unix(1_600_000_000, 0)
	require.NoError(t, os.Chtimes(stage, replTime, replTime))
	atime, mtime := time.Unix(1_650_000_000, 0), time.Unix(1_650_000_100, 0)
	require.NoError(t, stagedHandleChtimes(file.Fd(), atime, mtime))
	var osStat, rsStat unix.Stat_t
	require.NoError(t, unix.Stat(renamed, &osStat))
	require.NoError(t, unix.Stat(stage, &rsStat))
	require.Equal(t, atime.Unix(), int64(osStat.Atim.Sec))
	require.Equal(t, mtime.Unix(), int64(osStat.Mtim.Sec))
	require.Equal(t, replTime.Unix(), int64(rsStat.Atim.Sec))
	require.Equal(t, replTime.Unix(), int64(rsStat.Mtim.Sec))
	require.Equal(t, "owned staging bytes", mustReadOS(t, renamed))
	require.Equal(t, "replacement bytes", mustReadOS(t, stage))
}

func TestStagedHandleChtimesRejectsInvalidDescriptor(t *testing.T) {
	ts := time.Unix(1_650_000_000, 0)
	require.Error(t, stagedHandleChtimes(^uintptr(0), ts, ts))
}
