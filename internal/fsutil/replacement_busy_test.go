package fsutil

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
)

func busyOSDir(t *testing.T) (afero.Fs, string) {
	t.Helper()
	return afero.NewOsFs(), t.TempDir()
}

func busyTakeoverMatch(name string) bool { return strings.Contains(name, ".takeover-") }

func busyPlantBytes() []byte {
	return []byte("pid=4242424242,time=999999999999999999,foreign-plant-bytes")
}

func newBusyStatWedgeFs(base afero.Fs, match func(string) bool, fire func(afero.Fs) error) (*hookFS, *atomic.Bool) {
	var fired atomic.Bool
	return &hookFS{Fs: base, stat: func(n string) (os.FileInfo, error) {
		if match(n) && fired.CompareAndSwap(false, true) {
			if err := fire(base); err != nil {
				return nil, err
			}
		}
		return base.Stat(n)
	}}, &fired
}

func newBusyClaimWedgeFs(base afero.Fs, writeErr, statErr error, plant []byte, vanish bool) (*hookFS, *atomic.Bool) {
	var lookup atomic.Bool
	return &hookFS{
		Fs: base,
		openFile: func(n string, flag int, perm os.FileMode) (afero.File, error) {
			f, err := base.OpenFile(n, flag, perm)
			if err != nil || flag&os.O_EXCL == 0 || !strings.HasSuffix(n, ReplacementBusySuffix) {
				return f, err
			}
			return &hookFile{
				File: f,
				writeString: func(s string) (int, error) {
					if writeErr != nil {
						return 0, writeErr
					}
					return f.WriteString(s)
				},
				stat: func() (os.FileInfo, error) {
					if statErr != nil {
						return nil, statErr
					}
					return f.Stat()
				},
			}, nil
		},
		stat: func(n string) (os.FileInfo, error) {
			if strings.HasSuffix(n, ReplacementBusySuffix) && (plant != nil || vanish) && lookup.CompareAndSwap(false, true) {
				if vanish {
					if err := base.Remove(n); err != nil && !os.IsNotExist(err) {
						return nil, err
					}
				} else if err := afero.WriteFile(base, n, plant, 0o600); err != nil {
					return nil, err
				}
			}
			return base.Stat(n)
		},
	}, &lookup
}

func newBusyTerminalRemoveFailFs(base afero.Fs, err error, fail int) (*hookFS, *int) {
	var armed atomic.Value
	fails := 0
	return &hookFS{
		Fs: base,
		rename: func(o, n string) error {
			rerr := base.Rename(o, n)
			if rerr == nil && strings.Contains(n, ".vac.") {
				armed.Store(n)
			}
			return rerr
		},
		remove: func(n string) error {
			if n == armed.Load() && (fail < 0 || fails < fail) {
				fails++
				return err
			}
			return base.Remove(n)
		},
	}, &fails
}

func newBusySwapOnVacFs(base afero.Fs, path string, plant []byte) (*hookFS, *atomic.Bool) {
	var done atomic.Bool
	return &hookFS{Fs: base, rename: func(o, n string) error {
		if !done.Load() && o == path && strings.Contains(n, ".vac.") {
			done.Store(true)
			foreign := path + ".foreign"
			if err := afero.WriteFile(base, foreign, plant, 0o600); err != nil {
				return err
			}
			if err := base.Rename(foreign, o); err != nil {
				return err
			}
		}
		return base.Rename(o, n)
	}}, &done
}

func writeBusyToken(t *testing.T, fs afero.Fs, dest string, pid int, created time.Time) {
	t.Helper()
	raw := []byte("pid=" + strconv.Itoa(pid) + ",time=" + strconv.FormatInt(created.UnixNano(), 10))
	require.NoError(t, afero.WriteFile(fs, ReplacementBusyPath(dest), raw, 0o600))
}

func writeBusyStaleMarker(t *testing.T, fs afero.Fs, dest string) {
	t.Helper()
	writeBusyToken(t, fs, dest, 999999999, time.Now().Add(-time.Hour))
}

func setBusyDeadProbe(t *testing.T) {
	t.Helper()
	oldP, oldW := replacementProbePIDAliveAware, replacementIsWindows
	replacementProbePIDAliveAware = func(int) replacementPIDLiveness { return replacementPIDDead }
	replacementIsWindows = false
	t.Cleanup(func() { replacementProbePIDAliveAware, replacementIsWindows = oldP, oldW })
}

func newBusyMemStale(t *testing.T, dir string) (afero.Fs, string) {
	t.Helper()
	base, dest := afero.NewMemMapFs(), dir+"/poster.jpg"
	require.NoError(t, base.MkdirAll(dir, 0o755))
	writeBusyStaleMarker(t, base, dest)
	setBusyDeadProbe(t)
	return base, dest
}

func busyStat(t *testing.T, fs afero.Fs, p string) os.FileInfo {
	t.Helper()
	info, err := fs.Stat(p)
	require.NoError(t, err)
	return info
}

func newBusyTakeoverFixture(t *testing.T, base afero.Fs, dir string, occupied bool) (afero.Fs, string, string, []byte) {
	t.Helper()
	require.NoError(t, base.MkdirAll(dir, 0o755))
	path := ReplacementBusyPath(filepath.Join(dir, "poster.jpg"))
	takeover, content := path+".takeover-test", []byte("pid=123,time=456")
	if occupied {
		require.NoError(t, afero.WriteFile(base, path, []byte("pid=999,time=789"), 0o600))
	}
	require.NoError(t, afero.WriteFile(base, takeover, content, 0o600))
	return base, path, takeover, content
}

func busyRecoveryFiles(t *testing.T, fs afero.Fs, dir, marker string) []string {
	t.Helper()
	entries, err := afero.ReadDir(fs, dir)
	require.NoError(t, err)
	var out []string
	for _, e := range entries {
		if strings.Contains(e.Name(), marker) {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	return out
}

func newBusyFailureFileFs(base afero.Fs, failPath, failContains string, writeErr error, shortWrite bool, syncErr, closeErr error) *hookFS {
	return &hookFS{Fs: base, openFile: func(n string, flag int, perm os.FileMode) (afero.File, error) {
		f, err := base.OpenFile(n, flag, perm)
		if err != nil {
			return nil, err
		}
		if (failPath == "" && failContains == "") || (failPath != "" && n == failPath) || (failContains != "" && strings.Contains(n, failContains)) {
			return &hookFile{
				File: f,
				write: func(p []byte) (int, error) {
					if writeErr != nil {
						return 0, writeErr
					}
					if shortWrite {
						return len(p) - 1, nil
					}
					return f.Write(p)
				},
				writeString: func(s string) (int, error) {
					if writeErr != nil {
						return 0, writeErr
					}
					return f.WriteString(s)
				},
				sync: func() error {
					if syncErr != nil {
						return syncErr
					}
					return f.Sync()
				},
				close: func() error {
					err := f.Close()
					if closeErr != nil {
						return closeErr
					}
					return err
				},
			}, nil
		}
		return f, nil
	}}
}

func captureBusyLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logs bytes.Buffer
	t.Cleanup(logging.SetOutput(&logs))
	return &logs
}

func TestReplacementBusy_ClaimAndCleanupContracts(t *testing.T) {
	plant := busyPlantBytes()
	writeErr, statErr, removeErr := errors.New("claim write wedged"), errors.New("claim pre-close stat wedged"), errors.New("terminal unlink wedged")

	t.Run("reclaim plant in remove window preserved", func(t *testing.T) {
		base, dir := busyOSDir(t)
		dest := filepath.Join(dir, "poster.jpg")
		writeBusyStaleMarker(t, base, dest)
		setBusyDeadProbe(t)
		swap, fired := newBusyStatWedgeFs(base, busyTakeoverMatch, func(f afero.Fs) error {
			for _, p := range busyRecoveryFiles(t, f, dir, ".takeover-") {
				return afero.WriteFile(f, p, plant, 0o600)
			}
			return errors.New("no takeover file found")
		})
		_, err := AcquireReplacementBusy(swap, dest)
		require.ErrorIs(t, err, ErrTakeAsideForeign)
		require.True(t, fired.Load())
		tk := busyRecoveryFiles(t, base, dir, ".takeover-")
		require.NotEmpty(t, tk)
		for _, p := range tk {
			require.Equal(t, plant, mustReadBytes(t, base, p))
		}
	})

	for _, tc := range []struct {
		name             string
		statErr, readErr error
	}{
		{"takeover observe stat", errors.New("takeover fstat wedged"), nil},
		{"takeover observe read", nil, errors.New("takeover read wedged")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, dest := newBusyMemStale(t, "/out/busy-observe-"+tc.name)
			wedge := &hookFS{Fs: base, open: func(n string) (afero.File, error) {
				f, err := base.Open(n)
				if err != nil || !strings.Contains(n, ".takeover-") {
					return f, err
				}
				return &hookFile{
					File: f,
					stat: func() (os.FileInfo, error) {
						if tc.statErr != nil {
							return nil, tc.statErr
						}
						return f.Stat()
					},
					read: func(b []byte) (int, error) {
						if tc.readErr != nil {
							return 0, tc.readErr
						}
						return f.Read(b)
					},
				}, nil
			}}
			_, err := AcquireReplacementBusy(wedge, dest)
			require.ErrorContains(t, err, "read replacement busy takeover marker")
		})
	}

	t.Run("claim failure foreign swap preserved", func(t *testing.T) {
		base, dir := busyOSDir(t)
		dest := filepath.Join(dir, "poster.jpg")
		fs, lookup := newBusyClaimWedgeFs(base, writeErr, nil, plant, false)
		logs := captureBusyLogs(t)
		_, err := AcquireReplacementBusy(fs, dest)
		require.ErrorIs(t, err, writeErr)
		require.True(t, lookup.Load())
		require.Equal(t, plant, mustReadBytes(t, base, ReplacementBusyPath(dest)))
		require.Contains(t, logs.String(), "foreign")
	})

	t.Run("claim failure vanished completes cleanup", func(t *testing.T) {
		base, dest := afero.NewMemMapFs(), "/out/busy-claim-vanish/poster.jpg"
		require.NoError(t, base.MkdirAll("/out/busy-claim-vanish", 0o755))
		fs, _ := newBusyClaimWedgeFs(base, writeErr, nil, nil, true)
		_, err := AcquireReplacementBusy(fs, dest)
		require.ErrorIs(t, err, writeErr)
		_, serr := base.Stat(ReplacementBusyPath(dest))
		require.ErrorIs(t, serr, os.ErrNotExist)
	})

	t.Run("claim failure indeterminate lookup keeps occupant", func(t *testing.T) {
		base, dest := afero.NewMemMapFs(), "/out/busy-claim-ind/poster.jpg"
		require.NoError(t, base.MkdirAll("/out/busy-claim-ind", 0o755))
		fs, lookup := newBusyClaimWedgeFs(base, writeErr, nil, plant, false)
		lookup.Store(true)
		var fired atomic.Bool
		failArm := &hookFS{Fs: fs, stat: func(n string) (os.FileInfo, error) {
			if strings.HasSuffix(n, ReplacementBusySuffix) && fired.CompareAndSwap(false, true) {
				return nil, errors.New("cleanup lookup wedged")
			}
			return fs.Stat(n)
		}}
		logs := captureBusyLogs(t)
		_, err := AcquireReplacementBusy(failArm, dest)
		require.ErrorIs(t, err, writeErr)
		_, serr := base.Stat(ReplacementBusyPath(dest))
		require.NoError(t, serr)
		require.Contains(t, logs.String(), "manual cleanup")
	})

	t.Run("claim stat failure surfaces", func(t *testing.T) {
		base, dest := afero.NewMemMapFs(), "/out/busy-claim-stat/poster.jpg"
		require.NoError(t, base.MkdirAll("/out/busy-claim-stat", 0o755))
		fs, _ := newBusyClaimWedgeFs(base, nil, statErr, nil, false)
		_, err := AcquireReplacementBusy(fs, dest)
		require.ErrorIs(t, err, statErr)
		require.ErrorContains(t, err, "stat replacement busy marker")
	})

	t.Run("claim cleanup take-aside prove failure keeps occupant", func(t *testing.T) {
		base, dir := busyOSDir(t)
		dest := filepath.Join(dir, "poster.jpg")
		path := ReplacementBusyPath(dest)
		swap, done := newBusySwapOnVacFs(base, path, plant)
		fs, _ := newBusyClaimWedgeFs(swap, writeErr, nil, nil, false)
		logs := captureBusyLogs(t)
		_, err := AcquireReplacementBusy(fs, dest)
		require.ErrorIs(t, err, writeErr)
		require.True(t, done.Load())
		require.Contains(t, logs.String(), "take-aside failed")
		require.Equal(t, plant, mustReadBytes(t, base, path))
	})

	t.Run("claim cleanup unlink failure preserves occupant", func(t *testing.T) {
		base, dir := busyOSDir(t)
		dest := filepath.Join(dir, "poster.jpg")
		claimFS, _ := newBusyClaimWedgeFs(base, writeErr, nil, nil, false)
		fs, fails := newBusyTerminalRemoveFailFs(claimFS, removeErr, 2)
		logs := captureBusyLogs(t)
		_, err := AcquireReplacementBusy(fs, dest)
		require.ErrorIs(t, err, writeErr)
		require.Equal(t, 2, *fails)
		require.Contains(t, logs.String(), "could not be bound-unlinked")
		require.Contains(t, logs.String(), "unlink refused")
		_, serr := base.Stat(ReplacementBusyPath(dest))
		require.ErrorIs(t, serr, os.ErrNotExist)
		require.NotEmpty(t, busyRecoveryFiles(t, base, dir, ".vac."))
	})

	t.Run("release claimed swap in verify unlink window preserved", func(t *testing.T) {
		base, dir := busyOSDir(t)
		path := filepath.Join(dir, "claimed")
		require.NoError(t, afero.WriteFile(base, path, []byte("genuine claimed bytes"), 0o600))
		info := busyStat(t, base, path)
		fs, done := newBusySwapOnVacFs(base, path, []byte("foreign-plant-bytes"))
		require.ErrorIs(t, releaseClaimedBusyObject(fs, path, info), ErrTakeAsideForeign)
		require.True(t, done.Load())
		require.Equal(t, []byte("foreign-plant-bytes"), mustReadBytes(t, base, path))
	})
}

func newBusyPlaceholderWedgeFs(base afero.Fs, path, takeover string, statErr, closeErr, restoreErr, removeErr error) *hookFS {
	var armed atomic.Value
	return &hookFS{
		Fs: base,
		openFile: func(n string, flag int, perm os.FileMode) (afero.File, error) {
			f, err := base.OpenFile(n, flag, perm)
			if err != nil || n != path || flag&os.O_EXCL == 0 {
				return f, err
			}
			return &hookFile{
				File: f,
				stat: func() (os.FileInfo, error) {
					if statErr != nil {
						return nil, statErr
					}
					return f.Stat()
				},
				close: func() error {
					cerr := f.Close()
					if closeErr != nil {
						return closeErr
					}
					return cerr
				},
			}, nil
		},
		rename: func(o, n string) error {
			if restoreErr != nil && o == takeover && n == path {
				return restoreErr
			}
			err := base.Rename(o, n)
			if err == nil && removeErr != nil && strings.Contains(n, ".vac.") {
				armed.Store(n)
			}
			return err
		},
		remove: func(n string) error {
			if removeErr != nil && n == armed.Load() {
				return removeErr
			}
			return base.Remove(n)
		},
	}
}

func TestReplacementBusy_ReturnTakeoverCases(t *testing.T) {
	sentinel := errors.New("wedged")
	statErr, closeErr := errors.New("placeholder stat wedged"), errors.New("placeholder close wedged")
	restoreErr, removeErr := errors.New("takeover restore wedged"), errors.New("placeholder remove wedged")
	racer := busyPlantBytes()

	t.Run("placeholder stat and recovery errors", func(t *testing.T) {
		for _, tc := range []struct {
			name                          string
			statE, closeE, restoreE, rmE  error
			wantErr                       error
			wantSub, wantLog, wantLogAlso string
			wantPathGone, wantTakeover    bool
		}{
			{"stat alone", statErr, nil, nil, nil, statErr, "stat replacement busy restore placeholder", "manual cleanup", "", false, true},
			{"stat and close", statErr, closeErr, nil, nil, closeErr, "close replacement busy restore placeholder", "", "", false, true},
			{"close and restore remove placeholder", nil, closeErr, restoreErr, nil, closeErr, "", "removing the placeholder", "", true, true},
			{"all recoveries fail", nil, closeErr, restoreErr, removeErr, closeErr, "", "removing the placeholder", "could not be removed", false, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				logs := captureBusyLogs(t)
				base, path, takeover, content := newBusyTakeoverFixture(t, afero.NewMemMapFs(), "/out/busy-ret-"+tc.name, false)
				err := replacementBusyReturnTakeover(
					newBusyPlaceholderWedgeFs(base, path, takeover, tc.statE, tc.closeE, tc.restoreE, tc.rmE),
					path, takeover, content, busyStat(t, base, takeover),
				)
				require.ErrorIs(t, err, tc.wantErr)
				if tc.wantSub != "" {
					require.ErrorContains(t, err, tc.wantSub)
				}
				if tc.wantLog != "" {
					require.Contains(t, logs.String(), tc.wantLog)
				}
				if tc.wantLogAlso != "" {
					require.Contains(t, logs.String(), tc.wantLogAlso)
				}
				if tc.wantPathGone {
					_, serr := base.Stat(path)
					require.ErrorIs(t, serr, os.ErrNotExist)
				} else {
					require.Zero(t, busyStat(t, base, path).Size())
				}
				if tc.wantTakeover {
					require.Equal(t, content, mustReadBytes(t, base, takeover))
				}
			})
		}
	})

	t.Run("racer win and wedged release quarantine", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			racer   bool
			closeE  error
			unlinkE error
		}{
			{"racer win quarantines", true, nil, nil},
			{"refusal close fail surfaces close", true, closeErr, nil},
			{"wedged release quarantines", false, nil, errors.New("placeholder unlink wedged")},
		} {
			t.Run(tc.name, func(t *testing.T) {
				dir := "/out/busy-q-" + tc.name
				base, path, takeover, content := newBusyTakeoverFixture(t, afero.NewMemMapFs(), dir, false)
				var fs afero.Fs
				var raced atomic.Bool
				if tc.unlinkE != nil {
					fs, _ = newBusyTerminalRemoveFailFs(base, tc.unlinkE, 1)
				} else {
					fs = &hookFS{
						Fs: base,
						openFile: func(n string, flag int, perm os.FileMode) (afero.File, error) {
							f, err := base.OpenFile(n, flag, perm)
							if err != nil || tc.closeE == nil || flag&os.O_EXCL == 0 || n != path {
								return f, err
							}
							return &hookFile{File: f, close: func() error { _ = f.Close(); return tc.closeE }}, nil
						},
						rename: func(o, n string) error {
							err := base.Rename(o, n)
							if err == nil && tc.racer && o == path && strings.Contains(n, ".vac.") && raced.CompareAndSwap(false, true) {
								_ = afero.WriteFile(base, path, racer, 0o600)
							}
							return err
						},
					}
				}
				err := replacementBusyReturnTakeover(fs, path, takeover, content, busyStat(t, base, takeover))
				if tc.closeE != nil {
					require.ErrorIs(t, err, tc.closeE)
				} else {
					require.NoError(t, err)
				}
				if tc.racer {
					require.True(t, raced.Load())
					require.Equal(t, racer, mustReadBytes(t, base, path))
				} else {
					require.Zero(t, busyStat(t, base, path).Size())
				}
				_, terr := base.Stat(takeover)
				require.ErrorIs(t, terr, os.ErrNotExist)
				require.Len(t, busyRecoveryFiles(t, base, dir, replacementBusyQuarantineMark), 1)
			})
		}
	})

	t.Run("quarantine bound remove refuses swap", func(t *testing.T) {
		osFs, dir := busyOSDir(t)
		base, path, takeover, content := newBusyTakeoverFixture(t, osFs, dir, true)
		swap, fired := newBusyStatWedgeFs(base, busyTakeoverMatch, func(f afero.Fs) error { return afero.WriteFile(f, takeover, racer, 0o600) })
		err := replacementBusyReturnTakeover(swap, path, takeover, content, busyStat(t, base, takeover))
		require.ErrorIs(t, err, ErrTakeAsideForeign)
		require.ErrorContains(t, err, "remove replacement busy takeover marker after quarantine")
		require.True(t, fired.Load())
		require.Equal(t, racer, mustReadBytes(t, base, takeover))
		q := busyRecoveryFiles(t, base, dir, replacementBusyQuarantineMark)
		require.Len(t, q, 1)
		require.Equal(t, content, mustReadBytes(t, base, q[0]))
	})

	for _, tc := range []struct {
		name     string
		occupied bool
		setup    func(*testing.T, afero.Fs, string, string) afero.Fs
		wantErr  error
		wantSub  string
	}{
		{"restore placeholder close", false, func(_ *testing.T, b afero.Fs, p, _ string) afero.Fs {
			return newBusyFailureFileFs(b, p, "", nil, false, nil, sentinel)
		}, sentinel, ""},
		{"restore rename", false, func(_ *testing.T, b afero.Fs, p, tk string) afero.Fs {
			return &hookFS{Fs: b, rename: func(o, n string) error {
				if o == tk && n == p {
					return sentinel
				}
				return b.Rename(o, n)
			}}
		}, sentinel, ""},
		{"quarantine name", true, func(t *testing.T, b afero.Fs, _, _ string) afero.Fs {
			old := replacementBusyRandom
			replacementBusyRandom = func() (uint64, error) { return 0, sentinel }
			t.Cleanup(func() { replacementBusyRandom = old })
			return b
		}, sentinel, ""},
		{"quarantine open", true, func(_ *testing.T, b afero.Fs, _, _ string) afero.Fs {
			return &hookFS{Fs: b, openFile: func(n string, flag int, perm os.FileMode) (afero.File, error) {
				if strings.Contains(n, replacementBusyQuarantineMark) {
					return nil, sentinel
				}
				return b.OpenFile(n, flag, perm)
			}}
		}, sentinel, ""},
		{"quarantine write", true, func(_ *testing.T, b afero.Fs, _, _ string) afero.Fs {
			return newBusyFailureFileFs(b, "", replacementBusyQuarantineMark, sentinel, false, nil, nil)
		}, sentinel, ""},
		{"quarantine short write", true, func(_ *testing.T, b afero.Fs, _, _ string) afero.Fs {
			return newBusyFailureFileFs(b, "", replacementBusyQuarantineMark, nil, true, nil, nil)
		}, nil, "short write"},
		{"quarantine sync", true, func(_ *testing.T, b afero.Fs, _, _ string) afero.Fs {
			return newBusyFailureFileFs(b, "", replacementBusyQuarantineMark, nil, false, sentinel, nil)
		}, sentinel, ""},
		{"quarantine close", true, func(_ *testing.T, b afero.Fs, _, _ string) afero.Fs {
			return newBusyFailureFileFs(b, "", replacementBusyQuarantineMark, nil, false, nil, sentinel)
		}, sentinel, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, path, takeover, content := newBusyTakeoverFixture(t, afero.NewMemMapFs(), "/out/busy-err-"+tc.name, tc.occupied)
			err := replacementBusyReturnTakeover(tc.setup(t, base, path, takeover), path, takeover, content, busyStat(t, base, takeover))
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
			} else {
				require.ErrorContains(t, err, tc.wantSub)
			}
		})
	}
}

func TestReplacementBusy_LifecycleAndPolicy(t *testing.T) {
	nsec := time.Date(2024, 5, 6, 7, 8, 9, 123456789, time.UTC).UnixNano()
	got := replacementStartTimeFromUnixNano(nsec)
	require.NotNil(t, got)
	require.Equal(t, time.Unix(0, nsec), *got)
	require.Nil(t, replacementStartTimeFromUnixNano(0))
	require.Nil(t, replacementStartTimeFromUnixNano(-4611686018427387904))

	fs, dest := afero.NewMemMapFs(), "/out/busy-life/poster.jpg"
	require.NoError(t, fs.MkdirAll("/out/busy-life", 0o755))
	path := ReplacementBusyPath(dest)
	release, err := AcquireReplacementBusy(fs, dest)
	require.NoError(t, err)
	require.Contains(t, string(mustReadBytes(t, fs, path)), "pid=")
	_, err = AcquireReplacementBusy(fs, dest)
	require.ErrorIs(t, err, ErrReplacementBusy)
	release()
	release()
	_, err = fs.Stat(path)
	require.ErrorIs(t, err, os.ErrNotExist)
	for _, pid := range []int{999999999, os.Getpid()} {
		writeBusyToken(t, fs, dest, pid, time.Now().Add(-time.Hour))
		release, err = AcquireReplacementBusy(fs, dest)
		require.NoError(t, err)
		release()
	}
	require.Equal(t, replacementPIDAlive, replacementProbePIDAliveAware(os.Getpid()))
	require.Equal(t, replacementPIDDead, replacementProbePIDAliveAware(0))
	require.NotEqual(t, dest, path)

	require.NoError(t, afero.WriteFile(fs, path, []byte("partial"), 0o600))
	_, err = AcquireReplacementBusy(fs, dest)
	require.ErrorIs(t, err, ErrReplacementBusy)
	old := time.Now().Add(-time.Hour)
	require.NoError(t, fs.Chtimes(path, old, old))
	_, err = AcquireReplacementBusy(fs, dest)
	require.ErrorIs(t, err, ErrReplacementBusy)
	require.Equal(t, []byte("partial"), mustReadBytes(t, fs, path))

	release, err = AcquireReplacementBusy(&hookFS{Fs: fs, stat: func(n string) (os.FileInfo, error) {
		if strings.HasSuffix(n, ReplacementBusySuffix) {
			return nil, os.ErrNotExist
		}
		return fs.Stat(n)
	}}, dest)
	require.NoError(t, err)
	release()

	for _, raw := range []string{"", "pid=x,time=1", "pid=1,time=x", "pid=1", "time=1", "junk"} {
		_, _, ok := parseReplacementBusyToken(raw)
		require.False(t, ok, raw)
	}

	oldW, oldP, oldS := replacementIsWindows, replacementProbePIDAliveAware, replacementProcessStartTime
	t.Cleanup(func() {
		replacementIsWindows, replacementProbePIDAliveAware, replacementProcessStartTime = oldW, oldP, oldS
	})
	replacementIsWindows = true
	writeBusyToken(t, fs, dest, os.Getpid(), time.Now())
	_, err = AcquireReplacementBusy(fs, dest)
	require.ErrorIs(t, err, ErrReplacementBusy)
	require.NoError(t, fs.Remove(path))
	writeBusyToken(t, fs, dest, 999999999, old)
	release, err = AcquireReplacementBusy(fs, dest)
	require.NoError(t, err)
	release()
	replacementProbePIDAliveAware = func(int) replacementPIDLiveness { return replacementPIDUnprobeable }
	writeBusyToken(t, fs, dest, os.Getpid()+1002, time.Now().Add(-replacementBusyStaleAge-time.Minute))
	before := mustReadBytes(t, fs, path)
	_, err = AcquireReplacementBusy(fs, dest)
	require.ErrorIs(t, err, ErrReplacementBusy)
	require.Equal(t, before, mustReadBytes(t, fs, path))

	replacementIsWindows = false
	pid, markerTime := os.Getpid()+10000, time.Now().Add(-time.Second)
	writeBusyToken(t, fs, dest, pid, markerTime)
	replacementProbePIDAliveAware = func(got int) replacementPIDLiveness { require.Equal(t, pid, got); return replacementPIDAlive }
	replacementProcessStartTime = func(got int) *time.Time { s := markerTime.Add(time.Second); return &s }
	release, err = AcquireReplacementBusy(fs, dest)
	require.NoError(t, err)
	release()
	live := time.Now()
	writeBusyToken(t, fs, dest, pid, live)
	replacementProcessStartTime = func(got int) *time.Time { s := live.Add(-time.Second); return &s }
	_, err = AcquireReplacementBusy(fs, dest)
	require.ErrorIs(t, err, ErrReplacementBusy)

	replacementProcessStartTime = func(int) *time.Time { return nil }
	for _, tc := range []struct {
		liveness replacementPIDLiveness
		age      time.Duration
		wantOK   bool
	}{
		{replacementPIDAlive, replacementBusyStaleAge + time.Second, false},
		{replacementPIDUnprobeable, replacementBusyStaleAge + time.Second, true},
		{replacementPIDUnprobeable, 0, false},
		{replacementPIDLiveness(99), replacementBusyStaleAge + time.Second, false},
	} {
		_ = fs.Remove(path)
		replacementProbePIDAliveAware = func(int) replacementPIDLiveness { return tc.liveness }
		writeBusyToken(t, fs, dest, pid, time.Now().Add(-tc.age))
		rel, aerr := AcquireReplacementBusy(fs, dest)
		if tc.wantOK {
			require.NoError(t, aerr)
			rel()
		} else {
			require.ErrorIs(t, aerr, ErrReplacementBusy)
		}
	}
}

func TestReplacementBusy_ArbitrationAndReinspectionErrors(t *testing.T) {
	base, dest := afero.NewMemMapFs(), "/out/busy-err/poster.jpg"
	path := ReplacementBusyPath(dest)
	require.NoError(t, base.MkdirAll("/out/busy-err", 0o755))
	_, err := AcquireReplacementBusy(afero.NewReadOnlyFs(base), dest)
	require.Error(t, err)

	sentinel := errors.New("wedged")
	for _, tc := range []struct {
		name           string
		wErr, sErr, cE error
	}{
		{"write", sentinel, nil, nil},
		{"sync", nil, sentinel, nil},
		{"close", nil, nil, sentinel},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mem := afero.NewMemMapFs()
			require.NoError(t, mem.MkdirAll("/out/busy-err", 0o755))
			_, err := AcquireReplacementBusy(newBusyFailureFileFs(mem, "", "", tc.wErr, false, tc.sErr, tc.cE), dest)
			require.Error(t, err)
		})
	}

	require.NoError(t, afero.WriteFile(base, path, []byte("pid=999999999,time=1"), 0o600))
	setBusyDeadProbe(t)
	_, err = AcquireReplacementBusy(&hookFS{Fs: base, open: func(n string) (afero.File, error) {
		if strings.HasSuffix(n, ReplacementBusySuffix) {
			return nil, sentinel
		}
		return base.Open(n)
	}}, dest)
	require.ErrorIs(t, err, sentinel)
	_, err = AcquireReplacementBusy(&hookFS{Fs: base, stat: func(n string) (os.FileInfo, error) {
		if strings.HasSuffix(n, ReplacementBusySuffix) {
			return nil, sentinel
		}
		return base.Stat(n)
	}}, dest)
	require.ErrorIs(t, err, sentinel)
	_, err = AcquireReplacementBusy(&hookFS{Fs: base, remove: func(n string) error {
		if strings.HasSuffix(n, ReplacementBusySuffix) || strings.Contains(n, ReplacementBusySuffix+".takeover-") {
			return sentinel
		}
		return base.Remove(n)
	}}, dest)
	require.ErrorIs(t, err, sentinel)
	releaseReplacementBusy(base, path, "not-the-owner", nil)

	oldR, oldCR := replacementBusyRandom, replacementCryptoRandomRead
	t.Cleanup(func() { replacementBusyRandom, replacementCryptoRandomRead = oldR, oldCR })
	replacementCryptoRandomRead = func([]byte) (int, error) { return 0, sentinel }
	_, err = replacementBusyRandomPlatform()
	require.ErrorIs(t, err, sentinel)
	replacementCryptoRandomRead = oldCR
	writeBusyToken(t, base, dest, os.Getpid()+10002, time.Now().Add(-time.Hour))
	replacementBusyRandom = func() (uint64, error) { return 0, sentinel }
	_, err = AcquireReplacementBusy(base, dest)
	require.ErrorIs(t, err, sentinel)
	replacementBusyRandom = func() (uint64, error) { return 1, nil }
	_, err = AcquireReplacementBusy(&hookFS{Fs: base, rename: func(string, string) error { return sentinel }}, dest)
	require.ErrorIs(t, err, sentinel)

	t.Run("loser reinspection malformed", func(t *testing.T) {
		mBase, mDest := newBusyMemStale(t, "/out/busy-lost-malformed")
		old := time.Now().Add(-replacementBusyStaleAge - time.Minute)
		var calls atomic.Int32
		_, err := AcquireReplacementBusy(&hookFS{Fs: mBase, rename: func(string, string) error {
			calls.Add(1)
			_ = afero.WriteFile(mBase, ReplacementBusyPath(mDest), []byte("user-owned bytes"), 0o644)
			_ = mBase.Chtimes(ReplacementBusyPath(mDest), old, old)
			return os.ErrNotExist
		}}, mDest)
		require.ErrorIs(t, err, ErrReplacementBusy)
		require.Equal(t, int32(1), calls.Load())
		require.Equal(t, []byte("user-owned bytes"), mustReadBytes(t, mBase, ReplacementBusyPath(mDest)))
	})

	t.Run("lost source rechecked before create", func(t *testing.T) {
		mBase, mDest := newBusyMemStale(t, "/out/busy-lost-absent")
		var calls atomic.Int32
		rel, err := AcquireReplacementBusy(&hookFS{Fs: mBase, rename: func(o, n string) error {
			if calls.Add(1) == 1 {
				_ = mBase.Remove(o)
				return os.ErrNotExist
			}
			return mBase.Rename(o, n)
		}}, mDest)
		require.NoError(t, err)
		require.Equal(t, int32(1), calls.Load())
		rel()
	})

	t.Run("loser reinspection error fails closed", func(t *testing.T) {
		mBase, mDest := newBusyMemStale(t, "/out/busy-reinspect")
		var calls atomic.Int32
		_, err := AcquireReplacementBusy(&hookFS{
			Fs:     mBase,
			rename: func(string, string) error { calls.Add(1); return os.ErrNotExist },
			open: func(n string) (afero.File, error) {
				if calls.Load() > 0 && strings.HasSuffix(n, ReplacementBusySuffix) {
					return nil, sentinel
				}
				return mBase.Open(n)
			},
		}, mDest)
		require.ErrorIs(t, err, sentinel)
	})

	t.Run("disappeared inspection refreshes", func(t *testing.T) {
		mBase, mDest := newBusyMemStale(t, "/out/busy-disappeared")
		var seen atomic.Bool
		rel, err := AcquireReplacementBusy(&hookFS{Fs: mBase, open: func(n string) (afero.File, error) {
			if n == ReplacementBusyPath(mDest) && seen.CompareAndSwap(false, true) {
				_ = mBase.Remove(n)
				return nil, os.ErrNotExist
			}
			return mBase.Open(n)
		}}, mDest)
		require.NoError(t, err)
		rel()
	})

	t.Run("takeover read error", func(t *testing.T) {
		mBase, mDest := newBusyMemStale(t, "/out/busy-read-error")
		prefix := ReplacementBusyPath(mDest) + ".takeover-"
		_, err := AcquireReplacementBusy(&hookFS{Fs: mBase, open: func(n string) (afero.File, error) {
			if strings.HasPrefix(n, prefix) {
				return nil, sentinel
			}
			return mBase.Open(n)
		}}, mDest)
		require.ErrorIs(t, err, sentinel)
	})

	t.Run("mismatch recovery error", func(t *testing.T) {
		mBase, mDest := newBusyMemStale(t, "/out/busy-recovery-error")
		marker := ReplacementBusyPath(mDest)
		var renamed atomic.Bool
		_, err := AcquireReplacementBusy(&hookFS{
			Fs: mBase,
			rename: func(o, n string) error {
				err := mBase.Rename(o, n)
				if err == nil && o == marker {
					renamed.Store(true)
					_ = afero.WriteFile(mBase, n, []byte("pid=123,time=789"), 0o600)
				}
				return err
			},
			openFile: func(n string, flag int, perm os.FileMode) (afero.File, error) {
				if n == marker && renamed.Load() && flag&os.O_EXCL != 0 {
					return nil, sentinel
				}
				return mBase.OpenFile(n, flag, perm)
			},
		}, mDest)
		require.ErrorIs(t, err, sentinel)
	})
}

type busyAcquireResult struct {
	release func()
	err     error
}

func awaitBusyRes(t *testing.T, ch <-chan busyAcquireResult) busyAcquireResult {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("claimant did not finish")
		return busyAcquireResult{}
	}
}

type busyInterleaveFs struct {
	afero.Fs
	path                                                                   string
	firstRenameEntered, secondRenameEntered, firstRenamed, secondAttempted chan struct{}
	markerRecreated                                                        chan struct{}
	o1, o2, o3, o4, o5                                                     sync.Once
	renameCalls                                                            atomic.Int32
}

func (f *busyInterleaveFs) OpenFile(n string, flag int, perm os.FileMode) (afero.File, error) {
	fh, err := f.Fs.OpenFile(n, flag, perm)
	if err == nil && n == f.path && flag&os.O_EXCL != 0 {
		f.o5.Do(func() { close(f.markerRecreated) })
	}
	return fh, err
}
func (f *busyInterleaveFs) Rename(o, n string) error {
	switch f.renameCalls.Add(1) {
	case 1:
		f.o1.Do(func() { close(f.firstRenameEntered) })
		<-f.secondRenameEntered
		err := f.Fs.Rename(o, n)
		f.o3.Do(func() { close(f.firstRenamed) })
		<-f.secondAttempted
		return err
	case 2:
		f.o2.Do(func() { close(f.secondRenameEntered) })
		<-f.firstRenamed
		err := f.Fs.Rename(o, n)
		f.o4.Do(func() { close(f.secondAttempted) })
		<-f.markerRecreated
		return err
	default:
		return f.Fs.Rename(o, n)
	}
}

func TestAcquireReplacementBusy_AtomicTakeoverClaim(t *testing.T) {
	base, dest := newBusyMemStale(t, "/out/busy-interleave")
	path := ReplacementBusyPath(dest)
	fs := &busyInterleaveFs{
		Fs: base, path: path,
		firstRenameEntered: make(chan struct{}), secondRenameEntered: make(chan struct{}),
		firstRenamed: make(chan struct{}), secondAttempted: make(chan struct{}), markerRecreated: make(chan struct{}),
	}
	firstCh, secondCh := make(chan busyAcquireResult, 1), make(chan busyAcquireResult, 1)
	go func() { rel, err := AcquireReplacementBusy(fs, dest); firstCh <- busyAcquireResult{rel, err} }()
	<-fs.firstRenameEntered
	go func() { rel, err := AcquireReplacementBusy(fs, dest); secondCh <- busyAcquireResult{rel, err} }()
	first, second := awaitBusyRes(t, firstCh), awaitBusyRes(t, secondCh)
	require.NoError(t, first.err)
	require.NotNil(t, first.release)
	require.ErrorIs(t, second.err, ErrReplacementBusy)
	require.Nil(t, second.release)
	require.Equal(t, int32(3), fs.renameCalls.Load())
	require.Empty(t, busyRecoveryFiles(t, base, "/out/busy-interleave", ".takeover-"))
	first.release()
	_, err := base.Stat(path)
	require.ErrorIs(t, err, os.ErrNotExist)
}

type busyMismatchInterleaveFs struct {
	afero.Fs
	markerPath                                            string
	blockSecondTakeoverRead                               bool
	firstRenameEntered, allowFirstRename, liveMarkerReady chan struct{}
	secondTakeoverRenamed, allowSecondTakeoverRename      chan struct{}
	firstRenameOnce, liveMarkerOnce, secondRenameOnce     sync.Once
	renameCalls, markerCreates                            atomic.Int32
}

func newBusyMismatchInterleave(t *testing.T, blockSecond bool) (afero.Fs, string, *busyMismatchInterleaveFs) {
	t.Helper()
	base, dir := afero.NewMemMapFs(), "/out/busy-free"
	if blockSecond {
		dir = "/out/busy-quarantine"
	}
	require.NoError(t, base.MkdirAll(dir, 0o755))
	dest := dir + "/poster.jpg"
	return base, dest, &busyMismatchInterleaveFs{
		Fs: base, markerPath: ReplacementBusyPath(dest), blockSecondTakeoverRead: blockSecond,
		firstRenameEntered: make(chan struct{}), allowFirstRename: make(chan struct{}),
		liveMarkerReady: make(chan struct{}), secondTakeoverRenamed: make(chan struct{}), allowSecondTakeoverRename: make(chan struct{}),
	}
}
func (f *busyMismatchInterleaveFs) Rename(o, n string) error {
	if f.renameCalls.Add(1) == 1 {
		f.firstRenameOnce.Do(func() { close(f.firstRenameEntered) })
		<-f.allowFirstRename
		err := f.Fs.Rename(o, n)
		if f.blockSecondTakeoverRead {
			f.secondRenameOnce.Do(func() { close(f.secondTakeoverRenamed) })
			<-f.allowSecondTakeoverRename
		}
		return err
	}
	return f.Fs.Rename(o, n)
}
func (f *busyMismatchInterleaveFs) OpenFile(n string, flag int, perm os.FileMode) (afero.File, error) {
	fh, err := f.Fs.OpenFile(n, flag, perm)
	if err != nil || n != f.markerPath || flag&os.O_EXCL == 0 || f.markerCreates.Add(1) != 1 {
		return fh, err
	}
	return &hookFile{File: fh, close: func() error {
		cerr := fh.Close()
		if cerr == nil {
			f.liveMarkerOnce.Do(func() { close(f.liveMarkerReady) })
		}
		return cerr
	}}, nil
}

func TestAcquireReplacementBusy_StaleTokenMismatchConcurrency(t *testing.T) {
	t.Run("restores free path", func(t *testing.T) {
		base, dest, fs := newBusyMismatchInterleave(t, false)
		writeBusyStaleMarker(t, base, dest)
		setBusyDeadProbe(t)
		bCh, aCh := make(chan busyAcquireResult, 1), make(chan busyAcquireResult, 1)
		go func() { rel, err := AcquireReplacementBusy(fs, dest); bCh <- busyAcquireResult{rel, err} }()
		<-fs.firstRenameEntered
		go func() { rel, err := AcquireReplacementBusy(fs, dest); aCh <- busyAcquireResult{rel, err} }()
		<-fs.liveMarkerReady
		liveToken := mustReadBytes(t, base, ReplacementBusyPath(dest))
		close(fs.allowFirstRename)
		a, b := awaitBusyRes(t, aCh), awaitBusyRes(t, bCh)
		require.NoError(t, a.err)
		require.ErrorIs(t, b.err, ErrReplacementBusy)
		require.Equal(t, liveToken, mustReadBytes(t, base, ReplacementBusyPath(dest)))
		require.Empty(t, busyRecoveryFiles(t, base, "/out/busy-free", ".takeover-"))
		require.Empty(t, busyRecoveryFiles(t, base, "/out/busy-free", ".quarantine-"))
		a.release()
		_, err := base.Stat(ReplacementBusyPath(dest))
		require.ErrorIs(t, err, os.ErrNotExist)
	})
	t.Run("quarantines when reclaimed", func(t *testing.T) {
		base, dest, fs := newBusyMismatchInterleave(t, true)
		writeBusyStaleMarker(t, base, dest)
		setBusyDeadProbe(t)
		logs := captureBusyLogs(t)
		bCh, aCh, thirdCh := make(chan busyAcquireResult, 1), make(chan busyAcquireResult, 1), make(chan busyAcquireResult, 1)
		go func() { rel, err := AcquireReplacementBusy(fs, dest); bCh <- busyAcquireResult{rel, err} }()
		<-fs.firstRenameEntered
		go func() { rel, err := AcquireReplacementBusy(fs, dest); aCh <- busyAcquireResult{rel, err} }()
		<-fs.liveMarkerReady
		liveToken := mustReadBytes(t, base, ReplacementBusyPath(dest))
		a := awaitBusyRes(t, aCh)
		require.NoError(t, a.err)
		close(fs.allowFirstRename)
		<-fs.secondTakeoverRenamed
		go func() { rel, err := AcquireReplacementBusy(fs, dest); thirdCh <- busyAcquireResult{rel, err} }()
		third := awaitBusyRes(t, thirdCh)
		require.NoError(t, third.err)
		thirdToken := mustReadBytes(t, base, ReplacementBusyPath(dest))
		if runtime.GOOS != "windows" {
			require.NotEqual(t, liveToken, thirdToken)
		}
		close(fs.allowSecondTakeoverRename)
		b := awaitBusyRes(t, bCh)
		require.ErrorIs(t, b.err, ErrReplacementBusy)
		require.Contains(t, logs.String(), "quarantine")
		require.Equal(t, thirdToken, mustReadBytes(t, base, ReplacementBusyPath(dest)))
		q := busyRecoveryFiles(t, base, "/out/busy-quarantine", ".quarantine-")
		require.Len(t, q, 1)
		require.Equal(t, liveToken, mustReadBytes(t, base, q[0]))
		a.release()
		if runtime.GOOS != "windows" {
			require.Equal(t, thirdToken, mustReadBytes(t, base, ReplacementBusyPath(dest)))
		}
		third.release()
		_, err := base.Stat(ReplacementBusyPath(dest))
		require.ErrorIs(t, err, os.ErrNotExist)
	})
}

func TestReplacementBusy_ReleaseRetryLegs(t *testing.T) {
	oldBackoff := replacementBusyReleaseBackoff
	replacementBusyReleaseBackoff = []time.Duration{time.Nanosecond, time.Nanosecond}
	t.Cleanup(func() { replacementBusyReleaseBackoff = oldBackoff })

	t.Run("persistent unlink wedge frees name", func(t *testing.T) {
		base, dest, removeErr := afero.NewMemMapFs(), "/out/busy-wedge/poster.jpg", errors.New("network fs wedged")
		require.NoError(t, base.MkdirAll("/out/busy-wedge", 0o755))
		var terminal atomic.Value
		var attempts atomic.Int32
		fs := &hookFS{Fs: base, rename: func(o, n string) error {
			err := base.Rename(o, n)
			if err == nil && strings.Contains(n, ".takeover-") && strings.Contains(n, ".vac.") {
				if info, serr := base.Stat(n); serr == nil && info.Size() > 0 {
					terminal.Store(n)
				}
			}
			return err
		}, remove: func(n string) error {
			if n != terminal.Load() {
				return base.Remove(n)
			}
			attempts.Add(1)
			return removeErr
		}}
		logs := captureBusyLogs(t)
		rel, err := AcquireReplacementBusy(fs, dest)
		require.NoError(t, err)
		rel()
		require.EqualValues(t, 1+len(replacementBusyReleaseBackoff), attempts.Load())
		_, err = base.Stat(ReplacementBusyPath(dest))
		require.ErrorIs(t, err, os.ErrNotExist)
		require.Contains(t, logs.String(), "take-aside unlink")
		require.Len(t, busyRecoveryFiles(t, base, "/out/busy-wedge", ".takeover-"), 1)
	})

	t.Run("scratch swap under unlink refuses and preserves", func(t *testing.T) {
		base, dest := afero.NewMemMapFs(), "/out/busy-swap/poster.jpg"
		require.NoError(t, base.MkdirAll("/out/busy-swap", 0o755))
		var calls atomic.Int32
		fs := &hookFS{Fs: base, stat: func(n string) (os.FileInfo, error) {
			if strings.Contains(n, ".takeover-") && !strings.Contains(n, ".vac.") && calls.Add(1) == 4 {
				_ = base.Remove(n)
				if err := afero.WriteFile(base, n, []byte("foreign scratch swap"), 0o600); err != nil {
					return nil, err
				}
			}
			return base.Stat(n)
		}}
		logs := captureBusyLogs(t)
		rel, err := AcquireReplacementBusy(fs, dest)
		require.NoError(t, err)
		rel()
		require.Contains(t, logs.String(), "take-aside unlink")
		s := busyRecoveryFiles(t, base, "/out/busy-swap", ".takeover-")
		require.Len(t, s, 1)
		require.Equal(t, []byte("foreign scratch swap"), mustReadBytes(t, base, s[0]))
	})

	foreign := []byte("pid=999999999,time=1")
	statErr, closeErr, nameErr := errors.New("reservation stat wedged"), errors.New("reservation close wedged"), errors.New("entropy wedged")
	for _, tc := range []struct {
		name, dir   string
		wrap        func(*testing.T, afero.Fs, string) afero.Fs
		wantMarker  string
		wantLog     string
		wantScratch bool
	}{
		{"identity mismatch restores", "/out/busy-mismatch", func(_ *testing.T, base afero.Fs, path string) afero.Fs {
			var seen atomic.Bool
			return &hookFS{Fs: base, rename: func(o, n string) error {
				if o == path && seen.CompareAndSwap(false, true) {
					_ = base.Remove(o)
					if err := afero.WriteFile(base, o, foreign, 0o600); err != nil {
						return err
					}
				}
				return base.Rename(o, n)
			}}
		}, string(foreign), "could not be taken aside", false},
		{"observation races token read", "/out/busy-obsrace", func(_ *testing.T, base afero.Fs, path string) afero.Fs {
			var seen atomic.Bool
			return &hookFS{Fs: base, rename: func(o, n string) error {
				err := base.Rename(o, n)
				if err == nil && o == path && seen.CompareAndSwap(false, true) {
					_ = afero.WriteFile(base, o, foreign, 0o600)
				}
				return err
			}}
		}, string(foreign), "", false},
		{"scratch claim stat failure", "/out/busy-claimstat", func(_ *testing.T, base afero.Fs, _ string) afero.Fs {
			return &hookFS{Fs: base, openFile: func(n string, flag int, perm os.FileMode) (afero.File, error) {
				f, err := base.OpenFile(n, flag, perm)
				if err != nil || !strings.Contains(n, ".takeover-") || flag&os.O_EXCL == 0 {
					return f, err
				}
				return newStatFailFile(f, statErr), nil
			}}
		}, "", statErr.Error(), true},
		{"scratch claim close failure", "/out/busy-claimclose", func(_ *testing.T, base afero.Fs, _ string) afero.Fs {
			return &hookFS{Fs: base, openFile: func(n string, flag int, perm os.FileMode) (afero.File, error) {
				f, err := base.OpenFile(n, flag, perm)
				if err != nil || !strings.Contains(n, ".takeover-") || flag&os.O_EXCL == 0 {
					return f, err
				}
				return &hookFile{File: f, close: func() error { return closeErr }}, nil
			}}
		}, "", closeErr.Error(), false},
		{"scratch naming failure", "/out/busy-namefail", func(t *testing.T, base afero.Fs, _ string) afero.Fs {
			old := replacementBusyRandom
			replacementBusyRandom = func() (uint64, error) { return 0, nameErr }
			t.Cleanup(func() { replacementBusyRandom = old })
			return base
		}, "", nameErr.Error(), false},
		{"scratch claims exhausted", "/out/busy-exhaust", func(_ *testing.T, base afero.Fs, _ string) afero.Fs {
			var seen atomic.Int32
			return &hookFS{Fs: base, openFile: func(n string, flag int, perm os.FileMode) (afero.File, error) {
				if strings.Contains(n, ".takeover-") && flag&os.O_EXCL != 0 && seen.Add(1) <= replacementBusyReleaseClaimTries {
					return nil, os.ErrExist
				}
				return base.OpenFile(n, flag, perm)
			}}
		}, "", "take-aside names exhausted", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, dest := afero.NewMemMapFs(), tc.dir+"/poster.jpg"
			require.NoError(t, base.MkdirAll(tc.dir, 0o755))
			path := ReplacementBusyPath(dest)
			logs := captureBusyLogs(t)
			rel, err := AcquireReplacementBusy(tc.wrap(t, base, path), dest)
			require.NoError(t, err)
			want := tc.wantMarker
			if want == "" {
				want = string(mustReadBytes(t, base, path))
			}
			rel()
			require.Equal(t, []byte(want), mustReadBytes(t, base, path))
			if tc.wantLog != "" {
				require.Contains(t, logs.String(), tc.wantLog)
			}
			if tc.wantScratch {
				require.NotEmpty(t, busyRecoveryFiles(t, base, tc.dir, ".takeover-"))
			}
		})
	}
}

type releaseStatusFile struct {
	afero.File
	writeN                      int
	writeErr, syncErr, closeErr error
	writes, syncs, closes       int
	offset                      int64
}

func (f *releaseStatusFile) Fd() uintptr { return f.File.(interface{ Fd() uintptr }).Fd() }
func (f *releaseStatusFile) WriteAt(p []byte, off int64) (int, error) {
	f.writes++
	f.offset = off
	if len(p) != 1 || p[0] != '1' {
		return 0, fmt.Errorf("unexpected release write %q", p)
	}
	if f.writeN == 0 {
		return 0, f.writeErr
	}
	n, err := f.File.WriteAt(p, off)
	return n, errors.Join(err, f.writeErr)
}
func (f *releaseStatusFile) Sync() error  { f.syncs++; return errors.Join(f.File.Sync(), f.syncErr) }
func (f *releaseStatusFile) Close() error { f.closes++; return errors.Join(f.File.Close(), f.closeErr) }

type releaseStatusFS struct {
	afero.Fs
	file  *releaseStatusFile
	flags int
}

func (f *releaseStatusFS) OpenFile(p string, flag int, mode os.FileMode) (afero.File, error) {
	f.flags = flag
	h, err := f.Fs.OpenFile(p, flag, mode)
	if err != nil {
		return nil, err
	}
	f.file.File = h
	return f.file, nil
}

func captureOwnedMarker(t *testing.T, base afero.Fs, marker string) (os.FileInfo, *BoundInstallIdentity) {
	t.Helper()
	pin, err := base.Open(marker)
	require.NoError(t, err)
	info, serr := pin.Stat()
	var dev, ino uint64
	var strong bool
	if serr == nil {
		dev, ino, strong = streamedHandleIdentity(pin, info)
	}
	cerr := pin.Close()
	require.NoError(t, serr)
	require.NoError(t, cerr)
	require.True(t, strong)
	return info, newBoundInstallIdentity(info, dev, ino, strong)
}

func TestReplacementBusyFixedReleaseStatusVisibility(t *testing.T) {
	fault := errors.New("owned release handle failure")
	for _, tc := range []struct {
		name               string
		n                  int
		write, sync, close error
		visible            bool
	}{
		{"success", 1, nil, nil, nil, true},
		{"zero_write", 0, nil, nil, nil, false},
		{"zero_write_error", 0, fault, nil, nil, false},
		{"visible_write_error", 1, fault, nil, nil, true},
		{"visible_sync_error", 1, nil, fault, nil, true},
		{"visible_close_error", 1, nil, nil, fault, true},
		{"visible_all_errors", 1, fault, fault, fault, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, dest := afero.NewOsFs(), filepath.Join(t.TempDir(), "poster.jpg")
			release, token, err := AcquireReplacementBusyEx(base, dest)
			require.NoError(t, err)
			t.Cleanup(release)
			require.True(t, strings.HasSuffix(token, replacementBusyLiveSuffix))
			marker := ReplacementBusyPath(dest)
			info, claimed := captureOwnedMarker(t, base, marker)
			file := &releaseStatusFile{writeN: tc.n, writeErr: tc.write, syncErr: tc.sync, closeErr: tc.close}
			fs := &releaseStatusFS{Fs: base, file: file}
			visible, err := markReplacementBusyReleased(fs, marker, token, claimed)
			require.Equal(t, tc.visible, visible)
			if tc.name == "success" {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
			if tc.write != nil || tc.sync != nil || tc.close != nil {
				require.ErrorIs(t, err, fault)
			}
			require.Equal(t, os.O_RDWR, fs.flags)
			require.Equal(t, 1, file.writes)
			require.Equal(t, 1, file.closes)
			require.Equal(t, tc.n, file.syncs)
			require.Equal(t, int64(len(token)-1), file.offset)
			expected := token
			if tc.visible {
				expected = token[:len(token)-1] + "1"
			}
			require.Equal(t, expected, mustReadOS(t, marker))
			postInfo, _ := captureOwnedMarker(t, base, marker)
			require.True(t, os.SameFile(info, postInfo))
			if !tc.visible {
				_, _, err = AcquireReplacementBusyEx(base, dest)
				require.ErrorIs(t, err, ErrReplacementBusy)
			} else {
				nextRel, nextTok, err := AcquireReplacementBusyEx(base, dest)
				require.NoError(t, err)
				t.Cleanup(nextRel)
				release()
				require.Equal(t, nextTok, mustReadOS(t, marker))
				nextRel()
				require.NoFileExists(t, marker)
			}
		})
	}
}

func TestReplacementBusyFixedReleaseRefusesUnownedOrLegacyStatus(t *testing.T) {
	for _, kind := range []string{"copied_token_new_inode", "changed_token", "weak_identity", "legacy_token"} {
		t.Run(kind, func(t *testing.T) {
			base, dest := afero.NewOsFs(), filepath.Join(t.TempDir(), "poster.jpg")
			release, token, err := AcquireReplacementBusyEx(base, dest)
			require.NoError(t, err)
			t.Cleanup(release)
			marker := ReplacementBusyPath(dest)
			info, claimed := captureOwnedMarker(t, base, marker)
			expected := token
			switch kind {
			case "copied_token_new_inode":
				require.NoError(t, os.Rename(marker, marker+".original"))
				require.NoError(t, os.WriteFile(marker, []byte(token), 0o600))
				require.NoError(t, os.Chtimes(marker, info.ModTime(), info.ModTime()))
			case "changed_token":
				expected = strings.Replace(token, "pid=", "pid=9", 1)
				require.NoError(t, os.WriteFile(marker, []byte(expected), 0o600))
			case "weak_identity":
				claimed = NewWeakBoundInstallIdentity(info)
			case "legacy_token":
				token = strings.TrimSuffix(token, replacementBusyLiveSuffix)
				expected = token
				require.NoError(t, os.WriteFile(marker, []byte(token), 0o600))
			}
			file := &releaseStatusFile{writeN: 1}
			visible, err := markReplacementBusyReleased(&releaseStatusFS{Fs: base, file: file}, marker, token, claimed)
			require.Error(t, err)
			require.False(t, visible)
			require.Zero(t, file.writes)
			require.Zero(t, file.syncs)
			if file.File != nil {
				require.Equal(t, 1, file.closes)
			}
			require.Equal(t, expected, mustReadOS(t, marker))
			if kind == "copied_token_new_inode" {
				require.Equal(t, token, mustReadOS(t, marker+".original"))
			}
		})
	}
}

type releaseRefusalFile struct {
	*releaseStatusFile
	statCalls, failStat, readBytes, tokenBytes int
	fault, closeResult                         error
	readFailure                                bool
	afterTokenRead                             func() error
}

func (f *releaseRefusalFile) Stat() (os.FileInfo, error) {
	if f.statCalls++; f.statCalls == f.failStat {
		return nil, &os.PathError{Op: "stat", Path: f.Name(), Err: f.fault}
	}
	return f.File.Stat()
}
func (f *releaseRefusalFile) Close() error {
	f.closeResult = f.releaseStatusFile.Close()
	return f.closeResult
}
func (f *releaseRefusalFile) Read(p []byte) (int, error) {
	n, err := f.File.Read(p)
	f.readBytes += n
	if f.readFailure {
		return n, f.fault
	}
	if f.afterTokenRead != nil && f.readBytes == f.tokenBytes {
		fn := f.afterTokenRead
		f.afterTokenRead = nil
		if cerr := fn(); cerr != nil {
			return n, cerr
		}
	}
	return n, err
}

type releaseRefusalFS struct {
	afero.Fs
	openSeekOffset int64
	openSeekErr    error
	file           *releaseRefusalFile
	openErr        error
	opens, flags   int
}

func (f *releaseRefusalFS) OpenFile(p string, flags int, mode os.FileMode) (afero.File, error) {
	f.opens++
	f.flags = flags
	if f.openErr != nil {
		return nil, &os.PathError{Op: "open", Path: p, Err: f.openErr}
	}
	fh, err := f.Fs.OpenFile(p, flags, mode)
	if err != nil {
		return nil, err
	}
	f.file.File = fh
	f.openSeekOffset, f.openSeekErr = fh.Seek(0, io.SeekCurrent)
	return f.file, nil
}

func TestReplacementBusyFixedReleaseRefusalPreservesOwnership(t *testing.T) {
	wantStats := map[string]int{"nil_identity": 0, "open_failure": 0, "initial_stat_failure": 1, "read_failure": 1, "recheck_stat_failure": 2, "metadata_changed_after_read": 2}
	for _, kind := range []string{"nil_identity", "open_failure", "initial_stat_failure", "read_failure", "recheck_stat_failure", "metadata_changed_after_read"} {
		t.Run(kind, func(t *testing.T) {
			base, dir := afero.NewOsFs(), t.TempDir()
			dest, foreign := filepath.Join(dir, "poster.jpg"), filepath.Join(dir, "foreign.marker")
			writeFileOS(t, foreign, "foreign sentinel", 0o600)
			foreignInfo, _ := captureOwnedMarker(t, base, foreign)
			release, token, err := AcquireReplacementBusyEx(base, dest)
			require.NoError(t, err)
			t.Cleanup(release)
			marker := ReplacementBusyPath(dest)
			info, claimed := captureOwnedMarker(t, base, marker)
			arg, fault := claimed, errors.New("fixture release I/O failure")
			file := &releaseRefusalFile{releaseStatusFile: &releaseStatusFile{writeN: 1}, fault: fault, tokenBytes: len(token)}
			fs := &releaseRefusalFS{Fs: base, file: file}
			want := ""
			switch kind {
			case "nil_identity":
				arg, want = nil, "requires creation identity"
			case "open_failure":
				fs.openErr, want = fault, "open owned busy marker for release"
			case "initial_stat_failure":
				file.failStat, want = 1, "stat owned busy marker for release"
			case "read_failure":
				file.readFailure, want = true, "read owned busy marker for release"
			case "recheck_stat_failure":
				file.failStat, want = 2, "recheck owned busy marker for release"
			case "metadata_changed_after_read":
				file.afterTokenRead = func() error { return base.Chtimes(marker, info.ModTime(), info.ModTime().Add(2*time.Second)) }
				want = "recheck owned busy marker identity for release"
			}
			visible, err := markReplacementBusyReleased(fs, marker, token, arg)
			require.False(t, visible)
			require.ErrorContains(t, err, want)
			if kind != "nil_identity" && kind != "metadata_changed_after_read" {
				require.ErrorIs(t, err, fault)
			}
			require.Zero(t, file.writes)
			require.Zero(t, file.syncs)
			if kind == "nil_identity" {
				require.Zero(t, fs.opens)
			} else {
				require.Equal(t, 1, fs.opens)
				require.Equal(t, os.O_RDWR, fs.flags)
			}
			if kind == "nil_identity" || kind == "open_failure" {
				require.Zero(t, file.closes)
			} else {
				require.Equal(t, 1, file.closes)
				require.NoError(t, file.closeResult)
				require.NoError(t, fs.openSeekErr)
				require.Zero(t, fs.openSeekOffset)
			}
			require.Equal(t, wantStats[kind], file.statCalls)
			require.Equal(t, token, mustReadOS(t, marker))
			postInfo, _ := captureOwnedMarker(t, base, marker)
			require.True(t, os.SameFile(info, postInfo))
			require.Equal(t, "foreign sentinel", mustReadOS(t, foreign))
			require.True(t, os.SameFile(foreignInfo, stubOSStat(t, foreign)))
			retryFile := &releaseStatusFile{writeN: 1}
			visible, err = markReplacementBusyReleased(&releaseStatusFS{Fs: base, file: retryFile}, marker, token, claimed)
			require.NoError(t, err)
			require.True(t, visible)
			require.Equal(t, token[:len(token)-1]+"1", mustReadOS(t, marker))
			nextRel, nextTok, err := AcquireReplacementBusyEx(base, dest)
			require.NoError(t, err)
			t.Cleanup(nextRel)
			release()
			require.Equal(t, nextTok, mustReadOS(t, marker))
			nextRel()
			require.NoFileExists(t, marker)
		})
	}
}

type busyRetryFaultFS struct {
	afero.Fs
	marker, kind string
	failures     int
}

func (f *busyRetryFaultFS) fail(p, kind string) bool {
	if f.kind == kind && filepath.Clean(p) == f.marker && f.failures > 0 {
		f.failures--
		return true
	}
	return false
}
func (f *busyRetryFaultFS) Open(p string) (afero.File, error) {
	if f.fail(p, "read") {
		return nil, os.ErrPermission
	}
	return f.Fs.Open(p)
}
func (f *busyRetryFaultFS) OpenFile(p string, flag int, mode os.FileMode) (afero.File, error) {
	if f.kind == "reserve" && strings.HasPrefix(filepath.Clean(p), f.marker+".takeover-") && f.failures > 0 {
		f.failures--
		return nil, os.ErrPermission
	}
	return f.Fs.OpenFile(p, flag, mode)
}
func (f *busyRetryFaultFS) LstatIfPossible(p string) (os.FileInfo, bool, error) {
	return f.Fs.(afero.Lstater).LstatIfPossible(p)
}

func TestReplacementBusyReleaseRetriesTransientFailures(t *testing.T) {
	for _, kind := range []string{"read", "reserve"} {
		t.Run(kind, func(t *testing.T) {
			base, dst := afero.NewOsFs(), filepath.Join(t.TempDir(), "fanart.jpg")
			fs := &busyRetryFaultFS{Fs: base, marker: ReplacementBusyPath(dst), kind: kind}
			rel, err := AcquireReplacementBusy(fs, dst)
			require.NoError(t, err)
			fs.failures = 1
			rel()
			_, err = base.Stat(fs.marker)
			require.NoError(t, err)
			var wg sync.WaitGroup
			for range 4 {
				wg.Add(1)
				go func() { defer wg.Done(); rel() }()
			}
			wg.Wait()
			_, err = base.Stat(fs.marker)
			require.True(t, os.IsNotExist(err))
			rel()
		})
	}
}

func TestReplacementBusyReleaseRequiresCreationIdentity(t *testing.T) {
	base := afero.NewMemMapFs()
	marker, token := filepath.FromSlash("/fanart.jpg.dlbusy"), "unbound-token"
	require.NoError(t, afero.WriteFile(base, marker, []byte(token), 0o600))
	require.False(t, releaseReplacementBusy(base, marker, token, nil))
	require.Equal(t, []byte(token), mustReadBytes(t, base, marker))
}
