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

func w47OSDir(t *testing.T) (afero.Fs, string) {
	t.Helper()
	return afero.NewOsFs(), t.TempDir()
}

func w47TakeoverMatch(name string) bool { return strings.Contains(name, ".takeover-") }

func w47PlantBytes() []byte {
	return []byte("pid=4242424242,time=999999999999999999,foreign-plant-bytes")
}

func newW47StatWedgeFs(base afero.Fs, match func(string) bool, fire func(afero.Fs) error) (*hookFS, *atomic.Bool) {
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

func newW47ClaimWedgeFs(base afero.Fs, writeErr, statErr error, plant []byte, vanish bool) (*hookFS, *atomic.Bool) {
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

func newW59TerminalRemoveFailFs(base afero.Fs, err error, fail int) (*hookFS, *int) {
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

func writeBusyToken(t *testing.T, fs afero.Fs, dest string, pid int, created time.Time) {
	t.Helper()
	raw := []byte("pid=" + strconv.Itoa(pid) + ",time=" + strconv.FormatInt(created.UnixNano(), 10))
	require.NoError(t, afero.WriteFile(fs, ReplacementBusyPath(dest), raw, 0o600))
}

func writeW28StaleMarker(t *testing.T, fs afero.Fs, dest string) {
	t.Helper()
	writeBusyToken(t, fs, dest, 999999999, time.Now().Add(-time.Hour))
}

func setW28DeadProbe(t *testing.T) {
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
	writeW28StaleMarker(t, base, dest)
	setW28DeadProbe(t)
	return base, dest
}

func w28TakeoverIdentity(t *testing.T, fs afero.Fs, takeover string) os.FileInfo {
	t.Helper()
	info, err := fs.Stat(takeover)
	require.NoError(t, err)
	return info
}

func newW28TakeoverFixture(t *testing.T, occupied bool) (afero.Fs, string, string, []byte) {
	t.Helper()
	base, dir := afero.NewMemMapFs(), "/out/w28-helper"
	require.NoError(t, base.MkdirAll(dir, 0o755))
	path := ReplacementBusyPath(dir + "/poster.jpg")
	takeover, content := path+".takeover-test", []byte("pid=123,time=456")
	if occupied {
		require.NoError(t, afero.WriteFile(base, path, []byte("pid=999,time=789"), 0o600))
	}
	require.NoError(t, afero.WriteFile(base, takeover, content, 0o600))
	return base, path, takeover, content
}

func w28RecoveryFiles(t *testing.T, fs afero.Fs, dir, marker string) []string {
	t.Helper()
	entries, err := afero.ReadDir(fs, dir)
	require.NoError(t, err)
	var out []string
	for _, e := range entries {
		if strings.Contains(e.Name(), marker) {
			out = append(out, dir+"/"+e.Name())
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

func TestReplacementBusyW47_ReclaimPlantInRemoveWindowPreserved(t *testing.T) {
	base, dir := w47OSDir(t)
	dest := filepath.Join(dir, "poster.jpg")
	writeW28StaleMarker(t, base, dest)
	setW28DeadProbe(t)
	plant := w47PlantBytes()
	swap, fired := newW47StatWedgeFs(base, w47TakeoverMatch, func(f afero.Fs) error {
		entries, err := afero.ReadDir(f, dir)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if strings.Contains(e.Name(), ".takeover-") {
				return afero.WriteFile(f, filepath.Join(dir, e.Name()), plant, 0o600)
			}
		}
		return errors.New("no takeover file found")
	})
	_, err := AcquireReplacementBusy(swap, dest)
	require.ErrorIs(t, err, ErrTakeAsideForeign)
	require.True(t, fired.Load())
	entries, err := afero.ReadDir(base, dir)
	require.NoError(t, err)
	found := false
	for _, e := range entries {
		if strings.Contains(e.Name(), ".takeover-") {
			found = true
			require.Equal(t, plant, mustReadBytes(t, base, filepath.Join(dir, e.Name())))
		}
	}
	require.True(t, found)
}

func TestReplacementBusyW47_TakeoverObserveLegsFailClosed(t *testing.T) {
	for _, tc := range []struct {
		name             string
		statErr, readErr error
	}{
		{"stat", errors.New("takeover fstat wedged"), nil},
		{"read", nil, errors.New("takeover read wedged")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, dest := newBusyMemStale(t, "/out/w47-observe-"+tc.name)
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
}

func TestReplacementBusyW47_ClaimFailureCleanupLegs(t *testing.T) {
	writeErr := errors.New("claim write wedged")
	t.Run("foreign swap preserved", func(t *testing.T) {
		base, dir := w47OSDir(t)
		dest := filepath.Join(dir, "poster.jpg")
		plant := w47PlantBytes()
		fs, lookup := newW47ClaimWedgeFs(base, writeErr, nil, plant, false)
		var logs bytes.Buffer
		t.Cleanup(logging.SetOutput(&logs))
		_, err := AcquireReplacementBusy(fs, dest)
		require.ErrorIs(t, err, writeErr)
		require.True(t, lookup.Load())
		require.Equal(t, plant, mustReadBytes(t, base, ReplacementBusyPath(dest)))
		require.Contains(t, logs.String(), "foreign")
	})
	t.Run("vanished completes the cleanup", func(t *testing.T) {
		base := afero.NewMemMapFs()
		dest := "/out/w47-claim-vanish/poster.jpg"
		require.NoError(t, base.MkdirAll("/out/w47-claim-vanish", 0o755))
		fs, _ := newW47ClaimWedgeFs(base, writeErr, nil, nil, true)
		_, err := AcquireReplacementBusy(fs, dest)
		require.ErrorIs(t, err, writeErr)
		_, serr := base.Stat(ReplacementBusyPath(dest))
		require.ErrorIs(t, serr, os.ErrNotExist)
	})
	t.Run("indeterminate lookup keeps the occupant", func(t *testing.T) {
		base := afero.NewMemMapFs()
		dest := "/out/w47-claim-ind/poster.jpg"
		require.NoError(t, base.MkdirAll("/out/w47-claim-ind", 0o755))
		fs, lookup := newW47ClaimWedgeFs(base, writeErr, nil, w47PlantBytes(), false)
		lookup.Store(true)
		var fired atomic.Bool
		failArm := &hookFS{Fs: fs, stat: func(n string) (os.FileInfo, error) {
			if strings.HasSuffix(n, ReplacementBusySuffix) && fired.CompareAndSwap(false, true) {
				return nil, errors.New("cleanup lookup wedged")
			}
			return fs.Stat(n)
		}}
		var logs bytes.Buffer
		t.Cleanup(logging.SetOutput(&logs))
		_, err := AcquireReplacementBusy(failArm, dest)
		require.ErrorIs(t, err, writeErr)
		_, serr := base.Stat(ReplacementBusyPath(dest))
		require.NoError(t, serr)
		require.Contains(t, logs.String(), "manual cleanup")
	})
	t.Run("claim stat failure surfaces", func(t *testing.T) {
		base := afero.NewMemMapFs()
		dest := "/out/w47-claim-statleg/poster.jpg"
		require.NoError(t, base.MkdirAll("/out/w47-claim-statleg", 0o755))
		statErr := errors.New("claim pre-close stat wedged")
		fs, _ := newW47ClaimWedgeFs(base, nil, statErr, nil, false)
		_, err := AcquireReplacementBusy(fs, dest)
		require.ErrorIs(t, err, statErr)
		require.ErrorContains(t, err, "stat replacement busy marker")
	})
}

func TestReplacementBusyW47_ReturnTakeoverPlaceholderStatFailure(t *testing.T) {
	statErr, closeErr := errors.New("placeholder stat wedged"), errors.New("placeholder close wedged")
	mkFS := func(base afero.Fs, cErr error) *hookFS {
		return &hookFS{Fs: base, openFile: func(n string, flag int, perm os.FileMode) (afero.File, error) {
			f, err := base.OpenFile(n, flag, perm)
			if err != nil || flag&os.O_EXCL == 0 || !strings.HasSuffix(n, ReplacementBusySuffix) {
				return f, err
			}
			return &hookFile{
				File:  f,
				stat:  func() (os.FileInfo, error) { return nil, statErr },
				close: func() error { _ = f.Close(); return cErr },
			}, nil
		}}
	}
	t.Run("stat failure alone", func(t *testing.T) {
		base, path, takeover, content := newW28TakeoverFixture(t, false)
		var logs bytes.Buffer
		t.Cleanup(logging.SetOutput(&logs))
		err := replacementBusyReturnTakeover(mkFS(base, nil), path, takeover, content, w28TakeoverIdentity(t, base, takeover))
		require.ErrorIs(t, err, statErr)
		require.ErrorContains(t, err, "stat replacement busy restore placeholder")
		info, serr := base.Stat(path)
		require.NoError(t, serr)
		require.Zero(t, info.Size())
		require.Equal(t, content, mustReadBytes(t, base, takeover))
		require.Contains(t, logs.String(), "manual cleanup")
	})
	t.Run("stat failure with close failure surfaces the close error", func(t *testing.T) {
		base, path, takeover, content := newW28TakeoverFixture(t, false)
		err := replacementBusyReturnTakeover(mkFS(base, closeErr), path, takeover, content, w28TakeoverIdentity(t, base, takeover))
		require.ErrorIs(t, err, closeErr)
		require.ErrorContains(t, err, "close replacement busy restore placeholder")
	})
}

func TestReplacementBusyW47_ReturnTakeoverRacerWinQuarantines(t *testing.T) {
	base, path, takeover, content := newW28TakeoverFixture(t, false)
	racer := w47PlantBytes()
	var fired atomic.Bool
	wedge := &hookFS{Fs: base, rename: func(o, n string) error {
		err := base.Rename(o, n)
		if err == nil && o == path && strings.Contains(n, ".vac.") && fired.CompareAndSwap(false, true) {
			_ = afero.WriteFile(base, path, racer, 0o600)
		}
		return err
	}}
	require.NoError(t, replacementBusyReturnTakeover(wedge, path, takeover, content, w28TakeoverIdentity(t, base, takeover)))
	require.True(t, fired.Load())
	require.Equal(t, racer, mustReadBytes(t, base, path))
	_, serr := base.Stat(takeover)
	require.ErrorIs(t, serr, os.ErrNotExist)
	q := w28RecoveryFiles(t, base, "/out/w28-helper", replacementBusyQuarantineMark)
	require.Len(t, q, 1)
	require.Equal(t, content, mustReadBytes(t, base, q[0]))
}

func TestReplacementBusyW47_ReturnTakeoverRefusalCloseFailSurfacesClose(t *testing.T) {
	base, path, takeover, content := newW28TakeoverFixture(t, false)
	closeErr, racer := errors.New("placeholder close wedged"), w47PlantBytes()
	var raced atomic.Bool
	wedge := &hookFS{
		Fs: base,
		openFile: func(n string, flag int, perm os.FileMode) (afero.File, error) {
			f, err := base.OpenFile(n, flag, perm)
			if err != nil || flag&os.O_EXCL == 0 || n != path {
				return f, err
			}
			return &hookFile{File: f, close: func() error { _ = f.Close(); return closeErr }}, nil
		},
		rename: func(o, n string) error {
			err := base.Rename(o, n)
			if err == nil && o == path && strings.Contains(n, ".vac.") && raced.CompareAndSwap(false, true) {
				_ = afero.WriteFile(base, path, racer, 0o600)
			}
			return err
		},
	}
	require.ErrorIs(t, replacementBusyReturnTakeover(wedge, path, takeover, content, w28TakeoverIdentity(t, base, takeover)), closeErr)
	require.True(t, raced.Load())
	require.Equal(t, racer, mustReadBytes(t, base, path))
	_, terr := base.Stat(takeover)
	require.ErrorIs(t, terr, os.ErrNotExist)
	require.Len(t, w28RecoveryFiles(t, base, "/out/w28-helper", replacementBusyQuarantineMark), 1)
}

func TestReplacementBusyW47_ReturnTakeoverWedgedReleaseQuarantines(t *testing.T) {
	base, path, takeover, content := newW28TakeoverFixture(t, false)
	wedge, _ := newW59TerminalRemoveFailFs(base, errors.New("placeholder unlink wedged"), 1)
	require.NoError(t, replacementBusyReturnTakeover(wedge, path, takeover, content, w28TakeoverIdentity(t, base, takeover)))
	info, serr := base.Stat(path)
	require.NoError(t, serr)
	require.Zero(t, info.Size())
	_, terr := base.Stat(takeover)
	require.ErrorIs(t, terr, os.ErrNotExist)
	require.Len(t, w28RecoveryFiles(t, base, "/out/w28-helper", replacementBusyQuarantineMark), 1)
}

func TestReplacementBusyW47_QuarantineBoundRemoveRefusesSwap(t *testing.T) {
	base, dir := w47OSDir(t)
	dest := filepath.Join(dir, "poster.jpg")
	path := ReplacementBusyPath(dest)
	takeover, content := path+".takeover-test", []byte("pid=123,time=456")
	require.NoError(t, afero.WriteFile(base, path, []byte("pid=999,time=789"), 0o600))
	require.NoError(t, afero.WriteFile(base, takeover, content, 0o600))
	plant := w47PlantBytes()
	swap, fired := newW47StatWedgeFs(base, w47TakeoverMatch, func(f afero.Fs) error { return afero.WriteFile(f, takeover, plant, 0o600) })
	err := replacementBusyReturnTakeover(swap, path, takeover, content, w28TakeoverIdentity(t, base, takeover))
	require.ErrorIs(t, err, ErrTakeAsideForeign)
	require.ErrorContains(t, err, "remove replacement busy takeover marker after quarantine")
	require.True(t, fired.Load())
	require.Equal(t, plant, mustReadBytes(t, base, takeover))
	q := w28RecoveryFiles(t, base, dir, replacementBusyQuarantineMark)
	require.Len(t, q, 1)
	require.Equal(t, content, mustReadBytes(t, base, q[0]))
}

func TestReplacementBusyW57_ClaimCleanupTakeAsideProveFailureKeepsOccupant(t *testing.T) {
	base, dir := w47OSDir(t)
	dest := filepath.Join(dir, "poster.jpg")
	path, plant, writeErr := ReplacementBusyPath(dest), w47PlantBytes(), errors.New("claim write wedged")
	var done atomic.Bool
	swap := &hookFS{Fs: base, rename: func(o, n string) error {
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
	}}
	fs, _ := newW47ClaimWedgeFs(swap, writeErr, nil, nil, false)
	var logs bytes.Buffer
	t.Cleanup(logging.SetOutput(&logs))
	_, err := AcquireReplacementBusy(fs, dest)
	require.ErrorIs(t, err, writeErr)
	require.True(t, done.Load())
	require.Contains(t, logs.String(), "take-aside failed")
	require.Equal(t, plant, mustReadBytes(t, base, path))
}

func TestReplacementBusyW57_ClaimCleanupUnlinkFailurePreservesOccupant(t *testing.T) {
	base, dir := w47OSDir(t)
	dest := filepath.Join(dir, "poster.jpg")
	writeErr, removeErr := errors.New("claim write wedged"), errors.New("terminal unlink wedged")
	claimFS, _ := newW47ClaimWedgeFs(base, writeErr, nil, nil, false)
	fs, fails := newW59TerminalRemoveFailFs(claimFS, removeErr, 2)
	var logs bytes.Buffer
	t.Cleanup(logging.SetOutput(&logs))
	_, err := AcquireReplacementBusy(fs, dest)
	require.ErrorIs(t, err, writeErr)
	require.Equal(t, 2, *fails)
	require.Contains(t, logs.String(), "could not be bound-unlinked")
	require.Contains(t, logs.String(), "unlink refused")
	_, serr := base.Stat(ReplacementBusyPath(dest))
	require.ErrorIs(t, serr, os.ErrNotExist)
	require.NotEmpty(t, w28RecoveryFiles(t, base, dir, ".vac."))
}

func TestReleaseClaimedBusyObjectW59_SwapInVerifyUnlinkWindowPreserved(t *testing.T) {
	base, dir := w47OSDir(t)
	path, plant := filepath.Join(dir, "claimed"), []byte("foreign-plant-bytes")
	require.NoError(t, afero.WriteFile(base, path, []byte("genuine claimed bytes"), 0o600))
	info, err := base.Stat(path)
	require.NoError(t, err)
	done := false
	fs := &hookFS{Fs: base, rename: func(o, n string) error {
		if !done && o == path && strings.Contains(n, ".vac.") {
			done = true
			foreign := path + ".foreign"
			if err := afero.WriteFile(base, foreign, plant, 0o600); err != nil {
				return err
			}
			if err := base.Rename(foreign, o); err != nil {
				return err
			}
		}
		return base.Rename(o, n)
	}}
	require.ErrorIs(t, releaseClaimedBusyObject(fs, path, info), ErrTakeAsideForeign)
	require.True(t, done)
	require.Equal(t, plant, mustReadBytes(t, base, path))
}

func newW17PlaceholderWedgeFs(base afero.Fs, path, takeover string, closeErr, restoreErr, removeErr error) *hookFS {
	var armed atomic.Value
	return &hookFS{
		Fs: base,
		openFile: func(n string, flag int, perm os.FileMode) (afero.File, error) {
			f, err := base.OpenFile(n, flag, perm)
			if err != nil || closeErr == nil || n != path || flag&os.O_EXCL == 0 {
				return f, err
			}
			return &hookFile{File: f, close: func() error { _ = f.Close(); return closeErr }}, nil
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

func TestReplacementBusyW17T_CloseAndRestoreFailRemovesPlaceholder(t *testing.T) {
	var logs bytes.Buffer
	t.Cleanup(logging.SetOutput(&logs))
	base, path, takeover, content := newW28TakeoverFixture(t, false)
	closeErr, restoreErr := errors.New("w17t placeholder close wedged"), errors.New("w17t takeover restore wedged")
	require.ErrorIs(t, replacementBusyReturnTakeover(newW17PlaceholderWedgeFs(base, path, takeover, closeErr, restoreErr, nil), path, takeover, content, w28TakeoverIdentity(t, base, takeover)), closeErr)
	_, serr := base.Stat(path)
	require.ErrorIs(t, serr, os.ErrNotExist)
	require.Equal(t, content, mustReadBytes(t, base, takeover))
	require.Contains(t, logs.String(), "removing the placeholder")
	release, err := AcquireReplacementBusy(base, "/out/w28-helper/poster.jpg")
	require.NoError(t, err)
	release()
	_, serr = base.Stat(path)
	require.ErrorIs(t, serr, os.ErrNotExist)
}

func TestReplacementBusyW17T_AllRecoveriesFailWarnAndSurface(t *testing.T) {
	var logs bytes.Buffer
	t.Cleanup(logging.SetOutput(&logs))
	base, path, takeover, content := newW28TakeoverFixture(t, false)
	closeErr, restoreErr, removeErr := errors.New("w17t placeholder close wedged"), errors.New("w17t takeover restore wedged"), errors.New("w17t placeholder remove wedged")
	require.ErrorIs(t, replacementBusyReturnTakeover(newW17PlaceholderWedgeFs(base, path, takeover, closeErr, restoreErr, removeErr), path, takeover, content, w28TakeoverIdentity(t, base, takeover)), closeErr)
	require.Contains(t, logs.String(), "removing the placeholder")
	require.Contains(t, logs.String(), "could not be removed")
	info, serr := base.Stat(path)
	require.NoError(t, serr)
	require.Zero(t, info.Size())
	require.Equal(t, content, mustReadBytes(t, base, takeover))
}

func TestReplacementStartTimeFromUnixNano_K4Guard(t *testing.T) {
	nsec := time.Date(2024, 5, 6, 7, 8, 9, 123456789, time.UTC).UnixNano()
	got := replacementStartTimeFromUnixNano(nsec)
	require.NotNil(t, got)
	require.Equal(t, time.Unix(0, nsec), *got)
	require.Nil(t, replacementStartTimeFromUnixNano(0))
	require.Nil(t, replacementStartTimeFromUnixNano(-4611686018427387904))
}

func TestReplacementBusyW14A_LifecycleAndReclamation(t *testing.T) {
	fs, dest := afero.NewMemMapFs(), "/out/w14a/poster.jpg"
	require.NoError(t, fs.MkdirAll("/out/w14a", 0o755))
	release, err := AcquireReplacementBusy(fs, dest)
	require.NoError(t, err)
	require.Contains(t, string(mustReadBytes(t, fs, ReplacementBusyPath(dest))), "pid=")
	_, err = AcquireReplacementBusy(fs, dest)
	require.ErrorIs(t, err, ErrReplacementBusy)
	release()
	release()
	_, err = fs.Stat(ReplacementBusyPath(dest))
	require.ErrorIs(t, err, os.ErrNotExist)
	writeBusyToken(t, fs, dest, 999999999, time.Now().Add(-time.Hour))
	release, err = AcquireReplacementBusy(fs, dest)
	require.NoError(t, err)
	release()
	writeBusyToken(t, fs, dest, os.Getpid(), time.Now().Add(-time.Hour))
	release, err = AcquireReplacementBusy(fs, dest)
	require.NoError(t, err)
	release()
	if runtime.GOOS == "windows" {
		writeBusyToken(t, fs, dest, os.Getpid(), time.Now())
		_, err = AcquireReplacementBusy(fs, dest)
		require.ErrorIs(t, err, ErrReplacementBusy)
		require.NoError(t, fs.Remove(ReplacementBusyPath(dest)))
	}
	require.Equal(t, replacementPIDAlive, replacementProbePIDAliveAware(os.Getpid()))
	require.Equal(t, replacementPIDDead, replacementProbePIDAliveAware(0))
	require.NotEqual(t, dest, ReplacementBusyPath(dest))
}

func TestReplacementBusyW14A_MalformedFreshAndStale(t *testing.T) {
	fs, dest := afero.NewMemMapFs(), "/out/w14a-malformed/poster.jpg"
	require.NoError(t, fs.MkdirAll("/out/w14a-malformed", 0o755))
	path := ReplacementBusyPath(dest)
	require.NoError(t, afero.WriteFile(fs, path, []byte("partial"), 0o600))
	_, err := AcquireReplacementBusy(fs, dest)
	require.ErrorIs(t, err, ErrReplacementBusy)
	release, err := AcquireReplacementBusy(fs, "/out/w14a-malformed/missing")
	require.NoError(t, err)
	release()
	release, err = AcquireReplacementBusy(&hookFS{Fs: fs, stat: func(n string) (os.FileInfo, error) {
		if strings.HasSuffix(n, ReplacementBusySuffix) {
			return nil, os.ErrNotExist
		}
		return fs.Stat(n)
	}}, dest)
	require.NoError(t, err)
	release()
	require.NoError(t, afero.WriteFile(fs, path, []byte("partial"), 0o600))
	old := time.Now().Add(-time.Hour)
	require.NoError(t, fs.Chtimes(path, old, old))
	_, err = AcquireReplacementBusy(fs, dest)
	require.ErrorIs(t, err, ErrReplacementBusy)
	require.Equal(t, []byte("partial"), mustReadBytes(t, fs, path))
	foreign, oldW := "/out/w14a-malformed/foreign.jpg", replacementIsWindows
	replacementIsWindows = true
	t.Cleanup(func() { replacementIsWindows = oldW })
	writeBusyToken(t, fs, foreign, os.Getpid(), time.Now())
	_, err = AcquireReplacementBusy(fs, foreign)
	require.ErrorIs(t, err, ErrReplacementBusy)
	require.NoError(t, fs.Remove(ReplacementBusyPath(foreign)))
	writeBusyToken(t, fs, foreign, 999999999, old)
	release, err = AcquireReplacementBusy(fs, foreign)
	require.NoError(t, err)
	release()
	for _, raw := range []string{"", "pid=x,time=1", "pid=1,time=x", "pid=1", "time=1", "junk"} {
		_, _, ok := parseReplacementBusyToken(raw)
		require.False(t, ok, raw)
	}
}

func TestReplacementBusyW14A_ArbitrationErrors(t *testing.T) {
	base, dest := afero.NewMemMapFs(), "/out/w14a-errors/poster.jpg"
	require.NoError(t, base.MkdirAll("/out/w14a-errors", 0o755))
	_, err := AcquireReplacementBusy(afero.NewReadOnlyFs(base), dest)
	require.Error(t, err)
	for _, tc := range []struct {
		name                 string
		wErr, sErr, closeErr error
	}{
		{"write", errors.New("write wedged"), nil, nil},
		{"sync", nil, errors.New("sync wedged"), nil},
		{"close", nil, nil, errors.New("close wedged")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mem := afero.NewMemMapFs()
			fs := newBusyFailureFileFs(mem, "", "", tc.wErr, false, tc.sErr, tc.closeErr)
			require.NoError(t, fs.MkdirAll("/out/w14a-errors", 0o755))
			_, err := AcquireReplacementBusy(fs, dest)
			require.Error(t, err)
		})
	}
	readErr, statErr, rmErr := errors.New("marker read wedged"), errors.New("marker stat wedged"), errors.New("marker remove wedged")
	require.NoError(t, afero.WriteFile(base, ReplacementBusyPath(dest), []byte("pid=999999999,time=1"), 0o600))
	_, err = AcquireReplacementBusy(&hookFS{Fs: base, open: func(n string) (afero.File, error) {
		if strings.HasSuffix(n, ReplacementBusySuffix) {
			return nil, readErr
		}
		return base.Open(n)
	}}, dest)
	require.ErrorIs(t, err, readErr)
	_, err = AcquireReplacementBusy(&hookFS{Fs: base, stat: func(n string) (os.FileInfo, error) {
		if strings.HasSuffix(n, ReplacementBusySuffix) {
			return nil, statErr
		}
		return base.Stat(n)
	}}, dest)
	require.ErrorIs(t, err, statErr)
	_, err = AcquireReplacementBusy(&hookFS{Fs: base, remove: func(n string) error {
		if strings.HasSuffix(n, ReplacementBusySuffix) || strings.Contains(n, ReplacementBusySuffix+".takeover-") {
			return rmErr
		}
		return base.Remove(n)
	}}, dest)
	require.ErrorIs(t, err, rmErr)
	releaseReplacementBusy(base, ReplacementBusyPath(dest), "not-the-owner", nil)
}

func TestAcquireReplacementBusyW18A_WindowsUnprobeableMarkerIsRetained(t *testing.T) {
	fs, dest := afero.NewMemMapFs(), "/out/w18a-unprobeable/poster.jpg"
	require.NoError(t, fs.MkdirAll("/out/w18a-unprobeable", 0o755))
	oldW, oldP := replacementIsWindows, replacementProbePIDAliveAware
	replacementIsWindows = true
	replacementProbePIDAliveAware = func(int) replacementPIDLiveness { return replacementPIDUnprobeable }
	t.Cleanup(func() { replacementIsWindows, replacementProbePIDAliveAware = oldW, oldP })
	writeBusyToken(t, fs, dest, os.Getpid()+1002, time.Now().Add(-replacementBusyStaleAge-time.Minute))
	before := mustReadBytes(t, fs, ReplacementBusyPath(dest))
	_, err := AcquireReplacementBusy(fs, dest)
	require.ErrorIs(t, err, ErrReplacementBusy)
	require.Equal(t, before, mustReadBytes(t, fs, ReplacementBusyPath(dest)))
}

type w20AcquireResult struct {
	release func()
	err     error
}

func awaitBusyRes(t *testing.T, ch <-chan w20AcquireResult) w20AcquireResult {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("claimant did not finish")
		return w20AcquireResult{}
	}
}

type w20InterleaveFs struct {
	afero.Fs
	path                                                                   string
	firstRenameEntered, secondRenameEntered, firstRenamed, secondAttempted chan struct{}
	markerRecreated                                                        chan struct{}
	o1, o2, o3, o4, o5                                                     sync.Once
	renameCalls                                                            atomic.Int32
}

func (f *w20InterleaveFs) OpenFile(n string, flag int, perm os.FileMode) (afero.File, error) {
	fh, err := f.Fs.OpenFile(n, flag, perm)
	if err == nil && n == f.path && flag&os.O_EXCL != 0 {
		f.o5.Do(func() { close(f.markerRecreated) })
	}
	return fh, err
}
func (f *w20InterleaveFs) Rename(o, n string) error {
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

func TestAcquireReplacementBusyW20A_AtomicTakeoverClaim(t *testing.T) {
	base, dest := newBusyMemStale(t, "/out/w20-interleave")
	path := ReplacementBusyPath(dest)
	fs := &w20InterleaveFs{
		Fs: base, path: path,
		firstRenameEntered: make(chan struct{}), secondRenameEntered: make(chan struct{}),
		firstRenamed: make(chan struct{}), secondAttempted: make(chan struct{}), markerRecreated: make(chan struct{}),
	}
	firstCh, secondCh := make(chan w20AcquireResult, 1), make(chan w20AcquireResult, 1)
	go func() { rel, err := AcquireReplacementBusy(fs, dest); firstCh <- w20AcquireResult{rel, err} }()
	<-fs.firstRenameEntered
	go func() { rel, err := AcquireReplacementBusy(fs, dest); secondCh <- w20AcquireResult{rel, err} }()
	first, second := awaitBusyRes(t, firstCh), awaitBusyRes(t, secondCh)
	require.NoError(t, first.err)
	require.NotNil(t, first.release)
	require.ErrorIs(t, second.err, ErrReplacementBusy)
	require.Nil(t, second.release)
	require.Equal(t, int32(3), fs.renameCalls.Load())
	require.Contains(t, string(mustReadBytes(t, base, path)), "pid=")
	require.Empty(t, w28RecoveryFiles(t, base, "/out/w20-interleave", ".takeover-"))
	first.release()
	_, err := base.Stat(path)
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestAcquireReplacementBusyW20C_PIDReuseStartTimeArms(t *testing.T) {
	base, dest := afero.NewMemMapFs(), "/out/w20-pid-reuse/poster.jpg"
	require.NoError(t, base.MkdirAll("/out/w20-pid-reuse", 0o755))
	pid, markerTime := os.Getpid()+10000, time.Now().Add(-time.Second)
	writeBusyToken(t, base, dest, pid, markerTime)
	oldP, oldS, oldW := replacementProbePIDAliveAware, replacementProcessStartTime, replacementIsWindows
	t.Cleanup(func() {
		replacementProbePIDAliveAware, replacementProcessStartTime, replacementIsWindows = oldP, oldS, oldW
	})
	replacementIsWindows = false
	replacementProbePIDAliveAware = func(got int) replacementPIDLiveness { require.Equal(t, pid, got); return replacementPIDAlive }
	replacementProcessStartTime = func(got int) *time.Time { require.Equal(t, pid, got); s := markerTime.Add(time.Second); return &s }
	release, err := AcquireReplacementBusy(base, dest)
	require.NoError(t, err)
	release()
	live := time.Now()
	writeBusyToken(t, base, dest, pid, live)
	replacementProcessStartTime = func(got int) *time.Time { require.Equal(t, pid, got); s := live.Add(-time.Second); return &s }
	before := mustReadBytes(t, base, ReplacementBusyPath(dest))
	_, err = AcquireReplacementBusy(base, dest)
	require.ErrorIs(t, err, ErrReplacementBusy)
	require.Equal(t, before, mustReadBytes(t, base, ReplacementBusyPath(dest)))
}

func TestAcquireReplacementBusyW20D_LivenessPrecedesAgeAndUndecidableFallsBack(t *testing.T) {
	base, dest := afero.NewMemMapFs(), "/out/w20-fallback/poster.jpg"
	path, pid := ReplacementBusyPath(dest), os.Getpid()+10001
	require.NoError(t, base.MkdirAll("/out/w20-fallback", 0o755))
	oldP, oldS, oldW := replacementProbePIDAliveAware, replacementProcessStartTime, replacementIsWindows
	t.Cleanup(func() {
		replacementProbePIDAliveAware, replacementProcessStartTime, replacementIsWindows = oldP, oldS, oldW
	})
	replacementIsWindows = false
	replacementProcessStartTime = func(int) *time.Time { return nil }
	replacementProbePIDAliveAware = func(int) replacementPIDLiveness { return replacementPIDAlive }
	writeBusyToken(t, base, dest, pid, time.Now().Add(-replacementBusyStaleAge-time.Second))
	_, err := AcquireReplacementBusy(base, dest)
	require.ErrorIs(t, err, ErrReplacementBusy)
	require.NoError(t, base.Remove(path))
	replacementProbePIDAliveAware = func(int) replacementPIDLiveness { return replacementPIDUnprobeable }
	writeBusyToken(t, base, dest, pid, time.Now().Add(-replacementBusyStaleAge-time.Second))
	rel, err := AcquireReplacementBusy(base, dest)
	require.NoError(t, err)
	rel()
	writeBusyToken(t, base, dest, pid, time.Now())
	_, err = AcquireReplacementBusy(base, dest)
	require.ErrorIs(t, err, ErrReplacementBusy)
	require.NoError(t, base.Remove(path))
	replacementProbePIDAliveAware = func(int) replacementPIDLiveness { return replacementPIDLiveness(99) }
	writeBusyToken(t, base, dest, pid, time.Now().Add(-replacementBusyStaleAge-time.Second))
	_, err = AcquireReplacementBusy(base, dest)
	require.ErrorIs(t, err, ErrReplacementBusy)
}

func TestAcquireReplacementBusyW20E_ClaimFailuresFailClosed(t *testing.T) {
	base, dest := afero.NewMemMapFs(), "/out/w20-errors/poster.jpg"
	path, pid := ReplacementBusyPath(dest), os.Getpid()+10002
	require.NoError(t, base.MkdirAll("/out/w20-errors", 0o755))
	oldP, oldW, oldR, oldCR := replacementProbePIDAliveAware, replacementIsWindows, replacementBusyRandom, replacementCryptoRandomRead
	t.Cleanup(func() {
		replacementProbePIDAliveAware, replacementIsWindows, replacementBusyRandom, replacementCryptoRandomRead = oldP, oldW, oldR, oldCR
	})
	replacementProbePIDAliveAware = func(int) replacementPIDLiveness { return replacementPIDDead }
	replacementIsWindows = false
	randomErr := errors.New("random wedged")
	replacementCryptoRandomRead = func([]byte) (int, error) { return 0, randomErr }
	_, err := replacementBusyRandomPlatform()
	require.ErrorIs(t, err, randomErr)
	replacementCryptoRandomRead = oldCR
	writeBusyToken(t, base, dest, pid, time.Now().Add(-time.Hour))
	replacementBusyRandom = func() (uint64, error) { return 0, randomErr }
	_, err = AcquireReplacementBusy(base, dest)
	require.ErrorIs(t, err, randomErr)
	_, err = base.Stat(path)
	require.NoError(t, err)
	replacementBusyRandom = func() (uint64, error) { return 1, nil }
	renameErr := errors.New("rename wedged")
	_, err = AcquireReplacementBusy(&hookFS{Fs: base, rename: func(string, string) error { return renameErr }}, dest)
	require.ErrorIs(t, err, renameErr)
	_, err = base.Stat(path)
	require.NoError(t, err)
}

func TestAcquireReplacementBusyW20G_LoserReinspectionRetainsMalformedMarker(t *testing.T) {
	base, dest := newBusyMemStale(t, "/out/w20-lost-malformed")
	path := ReplacementBusyPath(dest)
	old := time.Now().Add(-replacementBusyStaleAge - time.Minute)
	var calls atomic.Int32
	_, err := AcquireReplacementBusy(&hookFS{Fs: base, rename: func(string, string) error {
		calls.Add(1)
		_ = afero.WriteFile(base, path, []byte("user-owned bytes"), 0o644)
		_ = base.Chtimes(path, old, old)
		return os.ErrNotExist
	}}, dest)
	require.ErrorIs(t, err, ErrReplacementBusy)
	require.Equal(t, int32(1), calls.Load())
	require.Equal(t, []byte("user-owned bytes"), mustReadBytes(t, base, path))
}

func TestAcquireReplacementBusyW20H_LostSourceIsRecheckedBeforeCreate(t *testing.T) {
	base, dest := newBusyMemStale(t, "/out/w20-lost-absent")
	path := ReplacementBusyPath(dest)
	var calls atomic.Int32
	rel, err := AcquireReplacementBusy(&hookFS{Fs: base, rename: func(o, n string) error {
		if calls.Add(1) == 1 {
			if err := base.Remove(o); err != nil {
				return err
			}
			return os.ErrNotExist
		}
		return base.Rename(o, n)
	}}, dest)
	require.NoError(t, err)
	require.Equal(t, int32(1), calls.Load())
	rel()
	_, err = base.Stat(path)
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestAcquireReplacementBusyW20F_LoserReinspectionErrorsFailClosed(t *testing.T) {
	base, dest := newBusyMemStale(t, "/out/w20-reinspect")
	inspectErr := errors.New("reinspection wedged")
	var calls atomic.Int32
	_, err := AcquireReplacementBusy(&hookFS{
		Fs:     base,
		rename: func(string, string) error { calls.Add(1); return os.ErrNotExist },
		open: func(n string) (afero.File, error) {
			if calls.Load() > 0 && strings.HasSuffix(n, ReplacementBusySuffix) {
				return nil, inspectErr
			}
			return base.Open(n)
		},
	}, dest)
	require.ErrorIs(t, err, inspectErr)
	require.Equal(t, int32(1), calls.Load())
}

type w28InterleaveFs struct {
	afero.Fs
	markerPath                                            string
	blockSecondTakeoverRead                               bool
	firstRenameEntered, allowFirstRename, liveMarkerReady chan struct{}
	secondTakeoverRenamed, allowSecondTakeoverRename      chan struct{}
	firstRenameOnce, liveMarkerOnce, secondRenameOnce     sync.Once
	renameCalls, markerCreates                            atomic.Int32
}

func newW28Interleave(t *testing.T, blockSecond bool) (afero.Fs, string, *w28InterleaveFs) {
	t.Helper()
	base, dir := afero.NewMemMapFs(), "/out/w28-free"
	if blockSecond {
		dir = "/out/w28-quarantine"
	}
	require.NoError(t, base.MkdirAll(dir, 0o755))
	dest := dir + "/poster.jpg"
	return base, dest, &w28InterleaveFs{
		Fs: base, markerPath: ReplacementBusyPath(dest), blockSecondTakeoverRead: blockSecond,
		firstRenameEntered: make(chan struct{}), allowFirstRename: make(chan struct{}),
		liveMarkerReady: make(chan struct{}), secondTakeoverRenamed: make(chan struct{}), allowSecondTakeoverRename: make(chan struct{}),
	}
}
func (f *w28InterleaveFs) Rename(o, n string) error {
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
func (f *w28InterleaveFs) OpenFile(n string, flag int, perm os.FileMode) (afero.File, error) {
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

func TestAcquireReplacementBusyW28_StaleTokenMismatchRestoresFreePath(t *testing.T) {
	base, dest, fs := newW28Interleave(t, false)
	writeW28StaleMarker(t, base, dest)
	setW28DeadProbe(t)
	bCh, aCh := make(chan w20AcquireResult, 1), make(chan w20AcquireResult, 1)
	go func() { rel, err := AcquireReplacementBusy(fs, dest); bCh <- w20AcquireResult{rel, err} }()
	<-fs.firstRenameEntered
	go func() { rel, err := AcquireReplacementBusy(fs, dest); aCh <- w20AcquireResult{rel, err} }()
	<-fs.liveMarkerReady
	liveToken := mustReadBytes(t, base, ReplacementBusyPath(dest))
	close(fs.allowFirstRename)
	a, b := awaitBusyRes(t, aCh), awaitBusyRes(t, bCh)
	require.NoError(t, a.err)
	require.ErrorIs(t, b.err, ErrReplacementBusy)
	require.Nil(t, b.release)
	require.Equal(t, liveToken, mustReadBytes(t, base, ReplacementBusyPath(dest)))
	require.Empty(t, w28RecoveryFiles(t, base, "/out/w28-free", ".takeover-"))
	require.Empty(t, w28RecoveryFiles(t, base, "/out/w28-free", ".quarantine-"))
	a.release()
	_, err := base.Stat(ReplacementBusyPath(dest))
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestAcquireReplacementBusyW28_StaleTokenMismatchQuarantinesWhenReclaimed(t *testing.T) {
	base, dest, fs := newW28Interleave(t, true)
	writeW28StaleMarker(t, base, dest)
	setW28DeadProbe(t)
	var logs bytes.Buffer
	t.Cleanup(logging.SetOutput(&logs))
	bCh, aCh, thirdCh := make(chan w20AcquireResult, 1), make(chan w20AcquireResult, 1), make(chan w20AcquireResult, 1)
	go func() { rel, err := AcquireReplacementBusy(fs, dest); bCh <- w20AcquireResult{rel, err} }()
	<-fs.firstRenameEntered
	go func() { rel, err := AcquireReplacementBusy(fs, dest); aCh <- w20AcquireResult{rel, err} }()
	<-fs.liveMarkerReady
	liveToken := mustReadBytes(t, base, ReplacementBusyPath(dest))
	a := awaitBusyRes(t, aCh)
	require.NoError(t, a.err)
	close(fs.allowFirstRename)
	<-fs.secondTakeoverRenamed
	go func() { rel, err := AcquireReplacementBusy(fs, dest); thirdCh <- w20AcquireResult{rel, err} }()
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
	q := w28RecoveryFiles(t, base, "/out/w28-quarantine", ".quarantine-")
	require.Len(t, q, 1)
	require.Equal(t, liveToken, mustReadBytes(t, base, q[0]))
	a.release()
	if runtime.GOOS != "windows" {
		require.Equal(t, thirdToken, mustReadBytes(t, base, ReplacementBusyPath(dest)))
	}
	third.release()
	_, err := base.Stat(ReplacementBusyPath(dest))
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestAcquireReplacementBusyW28_DisappearedInspectionRefreshes(t *testing.T) {
	base, dest := newBusyMemStale(t, "/out/w28-disappeared")
	path := ReplacementBusyPath(dest)
	var seen atomic.Bool
	rel, err := AcquireReplacementBusy(&hookFS{Fs: base, open: func(n string) (afero.File, error) {
		if n == path && seen.CompareAndSwap(false, true) {
			_ = base.Remove(n)
			return nil, os.ErrNotExist
		}
		return base.Open(n)
	}}, dest)
	require.NoError(t, err)
	rel()
	_, err = base.Stat(path)
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestAcquireReplacementBusyW28_TakeoverReadAndRecoveryErrorsFailClosed(t *testing.T) {
	t.Run("takeover read", func(t *testing.T) {
		base, dest := newBusyMemStale(t, "/out/w28-read-error")
		readErr, prefix := errors.New("takeover read wedged"), ReplacementBusyPath(dest)+".takeover-"
		_, err := AcquireReplacementBusy(&hookFS{Fs: base, open: func(n string) (afero.File, error) {
			if strings.HasPrefix(n, prefix) {
				return nil, readErr
			}
			return base.Open(n)
		}}, dest)
		require.ErrorIs(t, err, readErr)
	})
	t.Run("mismatch recovery", func(t *testing.T) {
		base, dest := newBusyMemStale(t, "/out/w28-recovery-error")
		reserveErr, marker := errors.New("restore reservation wedged"), ReplacementBusyPath(dest)
		var renamed atomic.Bool
		_, err := AcquireReplacementBusy(&hookFS{
			Fs: base,
			rename: func(o, n string) error {
				err := base.Rename(o, n)
				if err == nil && o == marker {
					renamed.Store(true)
					_ = afero.WriteFile(base, n, []byte("pid=123,time=789"), 0o600)
				}
				return err
			},
			openFile: func(n string, flag int, perm os.FileMode) (afero.File, error) {
				if n == marker && renamed.Load() && flag&os.O_EXCL != 0 {
					return nil, reserveErr
				}
				return base.OpenFile(n, flag, perm)
			},
		}, dest)
		require.ErrorIs(t, err, reserveErr)
	})
}

func TestReplacementBusyW28_ReturnTakeoverErrorBranches(t *testing.T) {
	sentinel := errors.New("wedged")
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
			base, path, takeover, content := newW28TakeoverFixture(t, tc.occupied)
			err := replacementBusyReturnTakeover(tc.setup(t, base, path, takeover), path, takeover, content, w28TakeoverIdentity(t, base, takeover))
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
			} else {
				require.ErrorContains(t, err, tc.wantSub)
			}
		})
	}
}

func setW34ReleaseBackoff(t *testing.T, backoff []time.Duration) {
	t.Helper()
	old := replacementBusyReleaseBackoff
	replacementBusyReleaseBackoff = backoff
	t.Cleanup(func() { replacementBusyReleaseBackoff = old })
}

func TestReplacementBusyW34_ReleaseRetryLegs(t *testing.T) {
	t.Run("persistent unlink wedge frees the name and leaves only the scratch", func(t *testing.T) {
		setW34ReleaseBackoff(t, []time.Duration{time.Nanosecond, time.Nanosecond})
		base, dest, removeErr := afero.NewMemMapFs(), "/out/w34-wedge/poster.jpg", errors.New("network fs wedged")
		require.NoError(t, base.MkdirAll("/out/w34-wedge", 0o755))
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
		var logs bytes.Buffer
		t.Cleanup(logging.SetOutput(&logs))
		rel, err := AcquireReplacementBusy(fs, dest)
		require.NoError(t, err)
		rel()
		require.EqualValues(t, 1+len(replacementBusyReleaseBackoff), attempts.Load())
		_, err = base.Stat(ReplacementBusyPath(dest))
		require.ErrorIs(t, err, os.ErrNotExist)
		require.Contains(t, logs.String(), "take-aside unlink")
		require.Contains(t, logs.String(), removeErr.Error())
		require.Len(t, w28RecoveryFiles(t, base, "/out/w34-wedge", ".takeover-"), 1)
		rel2, err := AcquireReplacementBusy(base, dest)
		require.NoError(t, err)
		rel2()
	})
	t.Run("scratch swap under the unlink refuses and preserves", func(t *testing.T) {
		setW34ReleaseBackoff(t, []time.Duration{time.Nanosecond, time.Nanosecond})
		base, dest := afero.NewMemMapFs(), "/out/w34-swap/poster.jpg"
		require.NoError(t, base.MkdirAll("/out/w34-swap", 0o755))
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
		var logs bytes.Buffer
		t.Cleanup(logging.SetOutput(&logs))
		rel, err := AcquireReplacementBusy(fs, dest)
		require.NoError(t, err)
		rel()
		_, err = base.Stat(ReplacementBusyPath(dest))
		require.ErrorIs(t, err, os.ErrNotExist)
		require.Contains(t, logs.String(), "take-aside unlink")
		s := w28RecoveryFiles(t, base, "/out/w34-swap", ".takeover-")
		require.Len(t, s, 1)
		require.Equal(t, []byte("foreign scratch swap"), mustReadBytes(t, base, s[0]))
	})
	foreign := []byte("pid=999999999,time=1")
	statErr, closeErr, nameErr := errors.New("reservation stat wedged"), errors.New("reservation close wedged"), errors.New("entropy wedged")
	for _, tc := range []struct {
		name, dir   string
		wrap        func(t *testing.T, base afero.Fs, path string) (afero.Fs, func())
		wantMarker  string
		wantLog     string
		wantScratch bool
	}{
		{"take-aside identity mismatch restores and never deletes", "/out/w34-mismatch", func(_ *testing.T, base afero.Fs, path string) (afero.Fs, func()) {
			var seen atomic.Bool
			return &hookFS{Fs: base, rename: func(o, n string) error {
				if o == path && seen.CompareAndSwap(false, true) {
					_ = base.Remove(o)
					if err := afero.WriteFile(base, o, foreign, 0o600); err != nil {
						return err
					}
				}
				return base.Rename(o, n)
			}}, nil
		}, string(foreign), "could not be taken aside", false},
		{"observation races the token read and refuses silently", "/out/w34-obsrace", func(_ *testing.T, base afero.Fs, path string) (afero.Fs, func()) {
			var seen atomic.Bool
			return &hookFS{Fs: base, rename: func(o, n string) error {
				err := base.Rename(o, n)
				if err == nil && o == path && seen.CompareAndSwap(false, true) {
					_ = afero.WriteFile(base, o, foreign, 0o600)
				}
				return err
			}}, nil
		}, string(foreign), "", false},
		{"scratch claim stat failure drops the reservation and warns", "/out/w34-claimstatfail", func(_ *testing.T, base afero.Fs, _ string) (afero.Fs, func()) {
			return &hookFS{Fs: base, openFile: func(n string, flag int, perm os.FileMode) (afero.File, error) {
				f, err := base.OpenFile(n, flag, perm)
				if err != nil || !strings.Contains(n, ".takeover-") || flag&os.O_EXCL == 0 {
					return f, err
				}
				return newStatFailFile(f, statErr), nil
			}}, nil
		}, "", statErr.Error(), true},
		{"scratch claim close failure drops the reservation and warns", "/out/w34-claimclosefail", func(_ *testing.T, base afero.Fs, _ string) (afero.Fs, func()) {
			return &hookFS{Fs: base, openFile: func(n string, flag int, perm os.FileMode) (afero.File, error) {
				f, err := base.OpenFile(n, flag, perm)
				if err != nil || !strings.Contains(n, ".takeover-") || flag&os.O_EXCL == 0 {
					return f, err
				}
				return &hookFile{File: f, close: func() error { return closeErr }}, nil
			}}, nil
		}, "", closeErr.Error(), false},
		{"scratch naming failure warns and keeps the marker", "/out/w34-namefail", func(t *testing.T, base afero.Fs, _ string) (afero.Fs, func()) {
			old := replacementBusyRandom
			replacementBusyRandom = func() (uint64, error) { return 0, nameErr }
			t.Cleanup(func() { replacementBusyRandom = old })
			return base, nil
		}, "", nameErr.Error(), false},
		{"scratch claims exhausted warns and keeps the marker", "/out/w34-exhaust", func(_ *testing.T, base afero.Fs, _ string) (afero.Fs, func()) {
			var seen atomic.Int32
			return &hookFS{Fs: base, openFile: func(n string, flag int, perm os.FileMode) (afero.File, error) {
				if strings.Contains(n, ".takeover-") && flag&os.O_EXCL != 0 && seen.Add(1) <= replacementBusyReleaseClaimTries {
					return nil, os.ErrExist
				}
				return base.OpenFile(n, flag, perm)
			}}, func() { require.EqualValues(t, replacementBusyReleaseClaimTries, seen.Load()) }
		}, "", "take-aside names exhausted", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, dest := afero.NewMemMapFs(), tc.dir+"/poster.jpg"
			require.NoError(t, base.MkdirAll(tc.dir, 0o755))
			path := ReplacementBusyPath(dest)
			fs, check := tc.wrap(t, base, path)
			var logs bytes.Buffer
			t.Cleanup(logging.SetOutput(&logs))
			rel, err := AcquireReplacementBusy(fs, dest)
			require.NoError(t, err)
			want := tc.wantMarker
			if want == "" {
				want = string(mustReadBytes(t, base, path))
			}
			rel()
			if check != nil {
				check()
			}
			require.Equal(t, []byte(want), mustReadBytes(t, base, path))
			if tc.wantLog != "" {
				require.Contains(t, logs.String(), tc.wantLog)
			}
			if tc.wantScratch {
				require.NotEmpty(t, w28RecoveryFiles(t, base, tc.dir, ".takeover-"))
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
				require.Nil(t, file.File)
			} else {
				require.Equal(t, 1, file.closes)
				require.NoError(t, file.closeResult)
				require.NoError(t, fs.openSeekErr)
				require.Zero(t, fs.openSeekOffset)
				_, cerr := file.File.Seek(0, io.SeekCurrent)
				require.ErrorIs(t, cerr, os.ErrClosed)
			}
			if kind == "read_failure" {
				require.Positive(t, file.readBytes)
				require.LessOrEqual(t, file.readBytes, len(token))
			}
			require.Equal(t, wantStats[kind], file.statCalls)
			if kind == "recheck_stat_failure" || kind == "metadata_changed_after_read" {
				require.Equal(t, len(token), file.readBytes)
			}
			require.Equal(t, token, mustReadOS(t, marker))
			postInfo, _ := captureOwnedMarker(t, base, marker)
			require.True(t, os.SameFile(info, postInfo))
			require.Equal(t, info.Size(), postInfo.Size())
			require.Equal(t, info.Mode(), postInfo.Mode())
			if kind == "metadata_changed_after_read" {
				require.True(t, postInfo.ModTime().Equal(info.ModTime().Add(2*time.Second)))
			} else {
				require.True(t, postInfo.ModTime().Equal(info.ModTime()))
			}
			require.Equal(t, "foreign sentinel", mustReadOS(t, foreign))
			fAfter := stubOSStat(t, foreign)
			require.True(t, os.SameFile(foreignInfo, fAfter))
			require.True(t, foreignInfo.ModTime().Equal(fAfter.ModTime()))
			if blk, _, berr := AcquireReplacementBusyEx(base, dest); blk != nil {
				t.Cleanup(blk)
				require.ErrorIs(t, berr, ErrReplacementBusy)
			} else {
				require.ErrorIs(t, berr, ErrReplacementBusy)
			}
			retryFile := &releaseStatusFile{writeN: 1}
			visible, err = markReplacementBusyReleased(&releaseStatusFS{Fs: base, file: retryFile}, marker, token, claimed)
			require.NoError(t, err)
			require.True(t, visible)
			require.Equal(t, 1, retryFile.writes)
			require.Equal(t, 1, retryFile.syncs)
			require.Equal(t, 1, retryFile.closes)
			require.Equal(t, token[:len(token)-1]+"1", mustReadOS(t, marker))
			nextRel, nextTok, err := AcquireReplacementBusyEx(base, dest)
			require.NoError(t, err)
			t.Cleanup(nextRel)
			release()
			require.Equal(t, nextTok, mustReadOS(t, marker))
			require.Equal(t, "foreign sentinel", mustReadOS(t, foreign))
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
