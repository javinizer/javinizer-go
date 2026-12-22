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

func newW47StatWedgeFs(base afero.Fs, match func(string) bool, fire func(afero.Fs) error) (*hookFS, *atomic.Bool) {
	var fired atomic.Bool
	return &hookFS{
		Fs: base,
		stat: func(name string) (os.FileInfo, error) {
			if match(name) && fired.CompareAndSwap(false, true) {
				if err := fire(base); err != nil {
					return nil, err
				}
			}
			return base.Stat(name)
		},
	}, &fired
}

func newW47StatFailOnceFs(base afero.Fs, match func(string) bool, err error) *hookFS {
	var fired atomic.Bool
	return &hookFS{
		Fs: base,
		stat: func(name string) (os.FileInfo, error) {
			if match(name) && fired.CompareAndSwap(false, true) {
				return nil, err
			}
			return base.Stat(name)
		},
	}
}

func newW47ClaimWedgeFs(base afero.Fs, writeErr, statErr error, plant []byte, vanish bool) (*hookFS, *atomic.Bool) {
	var lookup atomic.Bool
	return &hookFS{
		Fs: base,
		openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			file, err := base.OpenFile(name, flag, perm)
			if err != nil {
				return nil, err
			}
			if flag&os.O_EXCL != 0 && strings.HasSuffix(name, ReplacementBusySuffix) {
				return &hookFile{
					File: file,
					writeString: func(s string) (int, error) {
						if writeErr != nil {
							return 0, writeErr
						}
						return file.WriteString(s)
					},
					stat: func() (os.FileInfo, error) {
						if statErr != nil {
							return nil, statErr
						}
						return file.Stat()
					},
				}, nil
			}
			return file, nil
		},
		stat: func(name string) (os.FileInfo, error) {
			if strings.HasSuffix(name, ReplacementBusySuffix) && (plant != nil || vanish) && lookup.CompareAndSwap(false, true) {
				if vanish {
					if err := base.Remove(name); err != nil && !os.IsNotExist(err) {
						return nil, err
					}
				} else if err := afero.WriteFile(base, name, plant, 0o600); err != nil {
					return nil, err
				}
			}
			return base.Stat(name)
		},
	}, &lookup
}

func w47TakeoverMatch(name string) bool { return strings.Contains(name, ".takeover-") }

func w47PlantBytes() []byte {
	return []byte("pid=4242424242,time=999999999999999999,foreign-plant-bytes")
}

func TestReplacementBusyW47_ReclaimPlantInRemoveWindowPreserved(t *testing.T) {
	base, dir := w47OSDir(t)
	dest := filepath.Join(dir, "poster.jpg")
	writeW28StaleMarker(t, base, dest)
	setW28DeadProbe(t)

	plant := w47PlantBytes()
	swap, swapFired := newW47StatWedgeFs(base, w47TakeoverMatch, func(f afero.Fs) error {
		entries, rerr := afero.ReadDir(f, dir)
		if rerr != nil {
			return rerr
		}
		for _, e := range entries {
			if strings.Contains(e.Name(), ".takeover-") {
				return afero.WriteFile(f, filepath.Join(dir, e.Name()), plant, 0o600)
			}
		}
		return errors.New("no takeover file found")
	})

	_, err := AcquireReplacementBusy(swap, dest)
	require.Error(t, err)
	require.ErrorIs(t, err, ErrTakeAsideForeign,
		"the bound reclaim refuses a swapped takeover instead of deleting it")
	require.True(t, swapFired.Load(), "the remove-window wedge must have fired")

	entries, rerr := afero.ReadDir(base, dir)
	require.NoError(t, rerr)
	foundPlant := false
	for _, e := range entries {
		if strings.Contains(e.Name(), ".takeover-") {
			foundPlant = true
			got, gerr := afero.ReadFile(base, filepath.Join(dir, e.Name()))
			require.NoError(t, gerr)
			require.Equal(t, plant, got, "the foreign plant keeps its bytes byte-intact")
		}
	}
	require.True(t, foundPlant, "the takeover name (with the plant) is retained, never unlinked")
}

func TestReplacementBusyW47_TakeoverObserveLegsFailClosed(t *testing.T) {
	for _, tc := range []struct {
		name    string
		statErr error
		readErr error
	}{
		{name: "stat", statErr: errors.New("takeover fstat wedged")},
		{name: "read", readErr: errors.New("takeover read wedged")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := afero.NewMemMapFs()
			dest := "/out/w47-observe-" + tc.name + "/poster.jpg"
			require.NoError(t, base.MkdirAll("/out/w47-observe-"+tc.name, 0o755))
			writeW28StaleMarker(t, base, dest)
			setW28DeadProbe(t)

			wedge := &hookFS{
				Fs: base,
				open: func(name string) (afero.File, error) {
					file, err := base.Open(name)
					if err != nil {
						return nil, err
					}
					if strings.Contains(name, ".takeover-") {
						return &hookFile{
							File: file,
							stat: func() (os.FileInfo, error) {
								if tc.statErr != nil {
									return nil, tc.statErr
								}
								return file.Stat()
							},
							read: func(b []byte) (int, error) {
								if tc.readErr != nil {
									return 0, tc.readErr
								}
								return file.Read(b)
							},
						}, nil
					}
					return file, nil
				},
			}
			_, err := AcquireReplacementBusy(wedge, dest)
			require.Error(t, err)
			require.Contains(t, err.Error(), "read replacement busy takeover marker")
		})
	}
}

func TestReplacementBusyW47_ClaimFailureCleanupLegs(t *testing.T) {
	writeErr := errors.New("claim write wedged")

	t.Run("foreign swap preserved", func(t *testing.T) {
		base, dir := w47OSDir(t)
		dest := filepath.Join(dir, "poster.jpg")
		path := ReplacementBusyPath(dest)
		plant := w47PlantBytes()
		fs, lookup := newW47ClaimWedgeFs(base, writeErr, nil, plant, false)

		var logs bytes.Buffer
		restoreLog := logging.SetOutput(&logs)
		t.Cleanup(restoreLog)

		_, err := AcquireReplacementBusy(fs, dest)
		require.ErrorIs(t, err, writeErr)
		require.True(t, lookup.Load(), "the cleanup lookup wedge must have fired")
		got, gerr := afero.ReadFile(base, path)
		require.NoError(t, gerr)
		require.Equal(t, plant, got, "the swapped-in foreign marker keeps its bytes")
		require.Contains(t, logs.String(), "foreign")
	})

	t.Run("vanished completes the cleanup", func(t *testing.T) {
		base := afero.NewMemMapFs()
		dest := "/out/w47-claim-vanish/poster.jpg"
		require.NoError(t, base.MkdirAll("/out/w47-claim-vanish", 0o755))
		path := ReplacementBusyPath(dest)
		fs, _ := newW47ClaimWedgeFs(base, writeErr, nil, nil, true)

		_, err := AcquireReplacementBusy(fs, dest)
		require.ErrorIs(t, err, writeErr)
		_, statErr := base.Stat(path)
		require.ErrorIs(t, statErr, os.ErrNotExist, "the vanished claim completed its own cleanup")
	})

	t.Run("indeterminate lookup keeps the occupant", func(t *testing.T) {
		base := afero.NewMemMapFs()
		dest := "/out/w47-claim-ind/poster.jpg"
		require.NoError(t, base.MkdirAll("/out/w47-claim-ind", 0o755))
		path := ReplacementBusyPath(dest)
		plant := w47PlantBytes()
		fs, lookup := newW47ClaimWedgeFs(base, writeErr, nil, plant, false)
		lookup.Store(true)
		failArm := newW47StatFailOnceFs(fs, func(name string) bool { return strings.HasSuffix(name, ReplacementBusySuffix) }, errors.New("cleanup lookup wedged"))
		var logs bytes.Buffer
		restoreLog := logging.SetOutput(&logs)
		t.Cleanup(restoreLog)

		_, err := AcquireReplacementBusy(failArm, dest)
		require.ErrorIs(t, err, writeErr)
		_, statErr := base.Stat(path)
		require.NoError(t, statErr, "an indeterminate binding answer keeps the claim on disk for manual cleanup")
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

func newW47PlaceholderStatFs(base afero.Fs, statErr, closeErr error) *hookFS {
	return &hookFS{
		Fs: base,
		openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			file, err := base.OpenFile(name, flag, perm)
			if err != nil {
				return nil, err
			}
			if flag&os.O_EXCL != 0 && strings.HasSuffix(name, ReplacementBusySuffix) {
				return &hookFile{
					File: file,
					stat: func() (os.FileInfo, error) {
						if statErr != nil {
							return nil, statErr
						}
						return file.Stat()
					},
					close: func() error {
						_ = file.Close()
						return closeErr
					},
				}, nil
			}
			return file, nil
		},
	}
}

func TestReplacementBusyW47_ReturnTakeoverPlaceholderStatFailure(t *testing.T) {
	statErr := errors.New("placeholder stat wedged")
	closeErr := errors.New("placeholder close wedged")

	t.Run("stat failure alone", func(t *testing.T) {
		base := afero.NewMemMapFs()
		dir := "/out/w47-return-stat"
		dest := dir + "/poster.jpg"
		require.NoError(t, base.MkdirAll(dir, 0o755))
		path := ReplacementBusyPath(dest)
		takeover := path + ".takeover-test"
		content := []byte("pid=123,time=456")
		require.NoError(t, afero.WriteFile(base, takeover, content, 0o600))

		var logs bytes.Buffer
		restoreLog := logging.SetOutput(&logs)
		t.Cleanup(restoreLog)

		fs := newW47PlaceholderStatFs(base, statErr, nil)
		err := replacementBusyReturnTakeover(fs, path, takeover, content, w28TakeoverIdentity(t, base, takeover))
		require.ErrorIs(t, err, statErr)
		require.ErrorContains(t, err, "stat replacement busy restore placeholder")

		info, serr := base.Stat(path)
		require.NoError(t, serr, "the unprovable placeholder is never released by pathname alone")
		require.Zero(t, info.Size())
		got, gerr := afero.ReadFile(base, takeover)
		require.NoError(t, gerr)
		require.Equal(t, content, got, "the displaced bytes stay recoverable at the takeover name")
		require.Contains(t, logs.String(), "manual cleanup")
	})

	t.Run("stat failure with close failure surfaces the close error", func(t *testing.T) {
		base := afero.NewMemMapFs()
		dir := "/out/w47-return-statclose"
		dest := dir + "/poster.jpg"
		require.NoError(t, base.MkdirAll(dir, 0o755))
		path := ReplacementBusyPath(dest)
		takeover := path + ".takeover-test"
		content := []byte("pid=123,time=456")
		require.NoError(t, afero.WriteFile(base, takeover, content, 0o600))

		fs := newW47PlaceholderStatFs(base, statErr, closeErr)
		err := replacementBusyReturnTakeover(fs, path, takeover, content, w28TakeoverIdentity(t, base, takeover))
		require.ErrorIs(t, err, closeErr)
		require.ErrorContains(t, err, "close replacement busy restore placeholder")
	})
}

func TestReplacementBusyW47_ReturnTakeoverRacerWinQuarantines(t *testing.T) {
	base := afero.NewMemMapFs()
	dir := "/out/w47-return-racer"
	dest := dir + "/poster.jpg"
	require.NoError(t, base.MkdirAll(dir, 0o755))
	path := ReplacementBusyPath(dest)
	takeover := path + ".takeover-test"
	content := []byte("pid=123,time=456")
	require.NoError(t, afero.WriteFile(base, takeover, content, 0o600))

	racer := w47PlantBytes()
	var fired atomic.Bool
	wedge := &hookFS{
		Fs: base,
		rename: func(oldname, newname string) error {
			err := base.Rename(oldname, newname)
			if err == nil && oldname == path && strings.Contains(newname, ".vac.") && fired.CompareAndSwap(false, true) {
				_ = afero.WriteFile(base, path, racer, 0o600)
			}
			return err
		},
	}

	err := replacementBusyReturnTakeover(wedge, path, takeover, content, w28TakeoverIdentity(t, base, takeover))
	require.NoError(t, err, "the racer's live marker wins; the takeover bytes are quarantined")
	require.True(t, fired.Load(), "the racer window wedge must have fired")

	got, gerr := afero.ReadFile(base, path)
	require.NoError(t, gerr)
	require.Equal(t, racer, got, "the racer's marker is never clobbered by the restore")
	_, serr := base.Stat(takeover)
	require.ErrorIs(t, serr, os.ErrNotExist)

	entries, rerr := afero.ReadDir(base, dir)
	require.NoError(t, rerr)
	foundQuarantine := false
	for _, e := range entries {
		if strings.Contains(e.Name(), replacementBusyQuarantineMark) {
			foundQuarantine = true
			q, qerr := afero.ReadFile(base, filepath.Join(dir, e.Name()))
			require.NoError(t, qerr)
			require.Equal(t, content, q)
		}
	}
	require.True(t, foundQuarantine)
}

func TestReplacementBusyW47_ReturnTakeoverRefusalCloseFailSurfacesClose(t *testing.T) {
	base := afero.NewMemMapFs()
	dir := "/out/w47-return-refusalclose"
	dest := dir + "/poster.jpg"
	require.NoError(t, base.MkdirAll(dir, 0o755))
	path := ReplacementBusyPath(dest)
	takeover := path + ".takeover-test"
	content := []byte("pid=123,time=456")
	require.NoError(t, afero.WriteFile(base, takeover, content, 0o600))

	closeErr := errors.New("placeholder close wedged")
	racer := w47PlantBytes()
	var raced atomic.Bool
	wedge := &hookFS{
		Fs: base,
		openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			file, err := base.OpenFile(name, flag, perm)
			if err != nil {
				return nil, err
			}
			if flag&os.O_EXCL != 0 && name == path {
				return &hookFile{
					File: file,
					close: func() error {
						_ = file.Close()
						return closeErr
					},
				}, nil
			}
			return file, nil
		},
		rename: func(oldname, newname string) error {
			err := base.Rename(oldname, newname)
			if err == nil && oldname == path && strings.Contains(newname, ".vac.") && raced.CompareAndSwap(false, true) {
				_ = afero.WriteFile(base, path, racer, 0o600)
			}
			return err
		},
	}

	err := replacementBusyReturnTakeover(wedge, path, takeover, content, w28TakeoverIdentity(t, base, takeover))
	require.ErrorIs(t, err, closeErr,
		"the close error keeps dominating even when the restore refused on a window racer")
	require.True(t, raced.Load(), "the racer wedge must have fired")

	got, gerr := afero.ReadFile(base, path)
	require.NoError(t, gerr)
	require.Equal(t, racer, got, "the racer's marker keeps its bytes")
	_, terr := base.Stat(takeover)
	require.ErrorIs(t, terr, os.ErrNotExist, "the takeover bytes rode to quarantine")

	entries, rerr := afero.ReadDir(base, dir)
	require.NoError(t, rerr)
	foundQuarantine := false
	for _, e := range entries {
		if strings.Contains(e.Name(), replacementBusyQuarantineMark) {
			foundQuarantine = true
		}
	}
	require.True(t, foundQuarantine)
}

func TestReplacementBusyW47_ReturnTakeoverWedgedReleaseQuarantines(t *testing.T) {
	base := afero.NewMemMapFs()
	dir := "/out/w47-return-wedge"
	dest := dir + "/poster.jpg"
	require.NoError(t, base.MkdirAll(dir, 0o755))
	path := ReplacementBusyPath(dest)
	takeover := path + ".takeover-test"
	content := []byte("pid=123,time=456")
	require.NoError(t, afero.WriteFile(base, takeover, content, 0o600))

	removeErr := errors.New("placeholder unlink wedged")
	wedge, _ := newW59TerminalRemoveFailFs(base, removeErr, 1)

	err := replacementBusyReturnTakeover(wedge, path, takeover, content, w28TakeoverIdentity(t, base, takeover))
	require.NoError(t, err)

	info, serr := base.Stat(path)
	require.NoError(t, serr, "the un-unlinkable placeholder stays for manual cleanup")
	require.Zero(t, info.Size())
	_, terr := base.Stat(takeover)
	require.ErrorIs(t, terr, os.ErrNotExist)

	entries, rerr := afero.ReadDir(base, dir)
	require.NoError(t, rerr)
	foundQuarantine := false
	for _, e := range entries {
		if strings.Contains(e.Name(), replacementBusyQuarantineMark) {
			foundQuarantine = true
		}
	}
	require.True(t, foundQuarantine)
}

func TestReplacementBusyW47_QuarantineBoundRemoveRefusesSwap(t *testing.T) {
	base, dir := w47OSDir(t)
	dest := filepath.Join(dir, "poster.jpg")
	path := ReplacementBusyPath(dest)
	takeover := path + ".takeover-test"
	content := []byte("pid=123,time=456")
	require.NoError(t, afero.WriteFile(base, path, []byte("pid=999,time=789"), 0o600))
	require.NoError(t, afero.WriteFile(base, takeover, content, 0o600))

	plant := w47PlantBytes()
	swap, swapFired := newW47StatWedgeFs(base, w47TakeoverMatch, func(f afero.Fs) error {
		return afero.WriteFile(f, takeover, plant, 0o600)
	})

	err := replacementBusyReturnTakeover(swap, path, takeover, content, w28TakeoverIdentity(t, base, takeover))
	require.Error(t, err)
	require.ErrorIs(t, err, ErrTakeAsideForeign)
	require.ErrorContains(t, err, "remove replacement busy takeover marker after quarantine")
	require.True(t, swapFired.Load())

	got, gerr := afero.ReadFile(base, takeover)
	require.NoError(t, gerr)
	require.Equal(t, plant, got, "the plant under the takeover name keeps its bytes")
	entries, rerr := afero.ReadDir(base, dir)
	require.NoError(t, rerr)
	foundQuarantine := false
	for _, e := range entries {
		if strings.Contains(e.Name(), replacementBusyQuarantineMark) {
			foundQuarantine = true
			q, qerr := afero.ReadFile(base, filepath.Join(dir, e.Name()))
			require.NoError(t, qerr)
			require.Equal(t, content, q, "the displaced bytes stay preserved in quarantine")
		}
	}
	require.True(t, foundQuarantine)
}

func TestReplacementBusyW57_ClaimCleanupTakeAsideProveFailureKeepsOccupant(t *testing.T) {
	base, dir := w47OSDir(t)
	dest := filepath.Join(dir, "poster.jpg")
	path := ReplacementBusyPath(dest)
	plant := w47PlantBytes()
	writeErr := errors.New("claim write wedged")
	var done atomic.Bool
	swap := &hookFS{
		Fs: base,
		rename: func(oldname, newname string) error {
			if !done.Load() && oldname == path && strings.Contains(newname, ".vac.") {
				done.Store(true)
				foreign := path + ".foreign"
				if err := afero.WriteFile(base, foreign, plant, 0o600); err != nil {
					return err
				}
				if err := base.Rename(foreign, oldname); err != nil {
					return err
				}
			}
			return base.Rename(oldname, newname)
		},
	}
	fs, _ := newW47ClaimWedgeFs(swap, writeErr, nil, nil, false)

	var logs bytes.Buffer
	restoreLog := logging.SetOutput(&logs)
	t.Cleanup(restoreLog)

	_, err := AcquireReplacementBusy(fs, dest)
	require.ErrorIs(t, err, writeErr, "the original claim write failure still surfaces")
	require.True(t, done.Load(),
		"the src→scratch publish wedge must have fired inside TakeAside")
	require.Contains(t, logs.String(), "take-aside failed",
		"the claim cleanup warned when the take-aside's Prove identity check refused the swapped occupant")
	got, gerr := afero.ReadFile(base, path)
	require.NoError(t, gerr, "the swapped occupant is preserved at the marker name")
	require.Equal(t, plant, got, "the foreign plant keeps its bytes byte-intact")
}

func TestReplacementBusyW57_ClaimCleanupUnlinkFailurePreservesOccupant(t *testing.T) {
	base, dir := w47OSDir(t)
	dest := filepath.Join(dir, "poster.jpg")
	path := ReplacementBusyPath(dest)
	writeErr := errors.New("claim write wedged")
	removeErr := errors.New("terminal unlink wedged")
	claimFS, _ := newW47ClaimWedgeFs(base, writeErr, nil, nil, false)
	fs, fails := newW59TerminalRemoveFailFs(claimFS, removeErr, 2)

	var logs bytes.Buffer
	restoreLog := logging.SetOutput(&logs)
	t.Cleanup(restoreLog)

	_, err := AcquireReplacementBusy(fs, dest)
	require.ErrorIs(t, err, writeErr, "the original claim write failure still surfaces")
	require.Equal(t, 2, *fails,
		"both bound unlinks' terminal removes must have been armed and refused")
	require.Contains(t, logs.String(), "could not be bound-unlinked",
		"the claim cleanup warned when the vacated reservation's bound cleanup refused (F2)")
	require.Contains(t, logs.String(), "unlink refused",
		"the claim cleanup warned when the marker's bound unlink refused")
	_, statErr := base.Stat(path)
	require.ErrorIs(t, statErr, os.ErrNotExist,
		"the predictable marker name is free — the take-aside moved the object off it")
	var vacated string
	entries, rerr := afero.ReadDir(base, dir)
	require.NoError(t, rerr)
	for _, e := range entries {
		if strings.Contains(e.Name(), ".vac.") {
			vacated = filepath.Join(dir, e.Name())
		}
	}
	require.NotEmpty(t, vacated,
		"the object survives byte-intact at the inert scratch sibling for manual cleanup")
}

func newW59TerminalRemoveFailFs(base afero.Fs, err error, fail int) (*hookFS, *int) {
	var armed atomic.Value
	var fails int
	return &hookFS{
		Fs: base,
		rename: func(oldname, newname string) error {
			rerr := base.Rename(oldname, newname)
			if rerr == nil && strings.Contains(newname, ".vac.") {
				armed.Store(newname)
			}
			return rerr
		},
		remove: func(name string) error {
			if name == armed.Load() && (fail < 0 || fails < fail) {
				fails++
				return err
			}
			return base.Remove(name)
		},
	}, &fails
}

func TestReleaseClaimedBusyObjectW59_SwapInVerifyUnlinkWindowPreserved(t *testing.T) {
	base := afero.NewOsFs()
	dir := t.TempDir()
	path := filepath.Join(dir, "claimed")
	require.NoError(t, afero.WriteFile(base, path, []byte("genuine claimed bytes"), 0o600))
	info, err := base.Stat(path)
	require.NoError(t, err)

	plant := []byte("foreign-plant-bytes")
	var done bool
	fs := &hookFS{
		Fs: base,
		rename: func(oldname, newname string) error {
			if !done && oldname == path && strings.Contains(newname, ".vac.") {
				done = true
				foreign := path + ".foreign"
				if err := afero.WriteFile(base, foreign, plant, 0o600); err != nil {
					return err
				}
				if err := base.Rename(foreign, oldname); err != nil {
					return err
				}
			}
			return base.Rename(oldname, newname)
		},
	}

	err = releaseClaimedBusyObject(fs, path, info)
	require.ErrorIs(t, err, ErrTakeAsideForeign,
		"a swap in the verify→unlink window is refused, never deleted")
	require.True(t, done, "the vacate-rename wedge must have fired")
	got, rerr := afero.ReadFile(base, path)
	require.NoError(t, rerr)
	require.Equal(t, plant, got,
		"the foreign plant keeps its bytes byte-intact at the claimed name — the wave-59 bound unlink never deleted it")
}

func newW17PlaceholderWedgeFs(base afero.Fs, path, takeover string, closeErr, restoreErr, removeErr error) *hookFS {
	var armed atomic.Value
	return &hookFS{
		Fs: base,
		openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			file, err := base.OpenFile(name, flag, perm)
			if err != nil {
				return nil, err
			}
			if closeErr != nil && name == path && flag&os.O_EXCL != 0 {
				return &hookFile{
					File: file,
					close: func() error {
						_ = file.Close()
						return closeErr
					},
				}, nil
			}
			return file, nil
		},
		rename: func(oldpath, newpath string) error {
			if restoreErr != nil && oldpath == takeover && newpath == path {
				return restoreErr
			}
			err := base.Rename(oldpath, newpath)
			if err == nil && removeErr != nil && strings.Contains(newpath, ".vac.") {
				armed.Store(newpath)
			}
			return err
		},
		remove: func(name string) error {
			if removeErr != nil && name == armed.Load() {
				return removeErr
			}
			return base.Remove(name)
		},
	}
}

func TestReplacementBusyW17T_CloseAndRestoreFailRemovesPlaceholder(t *testing.T) {
	var logs bytes.Buffer
	restoreLog := logging.SetOutput(&logs)
	t.Cleanup(restoreLog)

	base, path, takeover, content := newW28TakeoverFixture(t, false)
	closeErr := errors.New("w17t placeholder close wedged")
	restoreErr := errors.New("w17t takeover restore wedged")
	fs := newW17PlaceholderWedgeFs(base, path, takeover, closeErr, restoreErr, nil)

	err := replacementBusyReturnTakeover(fs, path, takeover, content, w28TakeoverIdentity(t, base, takeover))
	require.ErrorIs(t, err, closeErr)

	_, statErr := base.Stat(path)
	require.ErrorIs(t, statErr, os.ErrNotExist,
		"the unclosed placeholder is removed — no malformed permanent marker")
	got, readErr := afero.ReadFile(base, takeover)
	require.NoError(t, readErr)
	require.Equal(t, content, got,
		"the displaced bytes stay recoverable at the uniquely-named takeover sibling")
	require.Contains(t, logs.String(), "removing the placeholder")

	release, acquireErr := AcquireReplacementBusy(base, "/out/w28-helper/poster.jpg")
	require.NoError(t, acquireErr, "no permanent busy-block after the recovery")
	release()
	_, statErr = base.Stat(path)
	require.ErrorIs(t, statErr, os.ErrNotExist, "the released fresh marker cleans up")
}

func TestReplacementBusyW17T_AllRecoveriesFailWarnAndSurface(t *testing.T) {
	var logs bytes.Buffer
	restoreLog := logging.SetOutput(&logs)
	t.Cleanup(restoreLog)

	base, path, takeover, content := newW28TakeoverFixture(t, false)
	closeErr := errors.New("w17t placeholder close wedged")
	restoreErr := errors.New("w17t takeover restore wedged")
	removeErr := errors.New("w17t placeholder remove wedged")
	fs := newW17PlaceholderWedgeFs(base, path, takeover, closeErr, restoreErr, removeErr)

	err := replacementBusyReturnTakeover(fs, path, takeover, content, w28TakeoverIdentity(t, base, takeover))
	require.ErrorIs(t, err, closeErr)

	require.Contains(t, logs.String(), "removing the placeholder")
	require.Contains(t, logs.String(), "could not be removed")
	info, statErr := base.Stat(path)
	require.NoError(t, statErr, "with every recovery wedged the placeholder remains for manual cleanup")
	require.Zero(t, info.Size(), "it is the known zero-byte placeholder, documented residual")
	got, readErr := afero.ReadFile(base, takeover)
	require.NoError(t, readErr)
	require.Equal(t, content, got, "the displaced bytes are never lost")
}

func TestReplacementStartTimeFromUnixNano_K4Guard(t *testing.T) {
	nsec := time.Date(2024, 5, 6, 7, 8, 9, 123456789, time.UTC).UnixNano()
	got := replacementStartTimeFromUnixNano(nsec)
	require.NotNil(t, got)
	require.Equal(t, time.Unix(0, nsec), *got)

	require.Nil(t, replacementStartTimeFromUnixNano(0),
		"a zero FILETIME (1601 -> non-positive UnixNano) is unreadable evidence")
	require.Nil(t, replacementStartTimeFromUnixNano(-4611686018427387904),
		"pre-epoch stamps fall back to liveness-only")
}

func TestReplacementBusyW14A_LifecycleAndReclamation(t *testing.T) {
	fs := afero.NewMemMapFs()
	dest := "/out/w14a/poster.jpg"
	require.NoError(t, fs.MkdirAll("/out/w14a", 0o755))

	release, err := AcquireReplacementBusy(fs, dest)
	require.NoError(t, err)
	content, err := afero.ReadFile(fs, ReplacementBusyPath(dest))
	require.NoError(t, err)
	require.Contains(t, string(content), "pid=")
	_, err = AcquireReplacementBusy(fs, dest)
	require.ErrorIs(t, err, ErrReplacementBusy)
	release()
	release()
	_, err = fs.Stat(ReplacementBusyPath(dest))
	require.ErrorIs(t, err, os.ErrNotExist)

	deadMarkerTime := time.Now().Add(-time.Hour)
	writeW14ABusyToken(t, fs, dest, 999999999, deadMarkerTime)
	release, err = AcquireReplacementBusy(fs, dest)
	require.NoError(t, err, "old foreign markers are reclaimable")
	release()

	writeW14ABusyToken(t, fs, dest, os.Getpid(), time.Now().Add(-time.Hour))
	release, err = AcquireReplacementBusy(fs, dest)
	require.NoError(t, err, "same-PID markers from before this boot are stale")
	release()

	if runtime.GOOS == "windows" {
		writeW14ABusyToken(t, fs, dest, os.Getpid(), time.Now())
		_, err = AcquireReplacementBusy(fs, dest)
		require.ErrorIs(t, err, ErrReplacementBusy)
		require.NoError(t, fs.Remove(ReplacementBusyPath(dest)))
	}
	require.Equal(t, replacementPIDAlive, replacementProbePIDAliveAware(os.Getpid()))
	require.Equal(t, replacementPIDDead, replacementProbePIDAliveAware(0))
	require.True(t, ReplacementBusyPath(dest) != dest)
}

func TestReplacementBusyW14A_MalformedFreshAndStale(t *testing.T) {
	fs := afero.NewMemMapFs()
	dest := "/out/w14a-malformed/poster.jpg"
	require.NoError(t, fs.MkdirAll("/out/w14a-malformed", 0o755))
	path := ReplacementBusyPath(dest)
	require.NoError(t, afero.WriteFile(fs, path, []byte("partial"), 0o600))

	_, err := AcquireReplacementBusy(fs, dest)
	require.ErrorIs(t, err, ErrReplacementBusy, "a fresh partial marker is treated as live")
	release, err := AcquireReplacementBusy(fs, "/out/w14a-malformed/missing")
	require.NoError(t, err)
	release()
	release, err = AcquireReplacementBusy(&hookFS{
		Fs: fs,
		stat: func(name string) (os.FileInfo, error) {
			if strings.HasSuffix(name, ReplacementBusySuffix) {
				return nil, os.ErrNotExist
			}
			return fs.Stat(name)
		},
	}, dest)
	require.NoError(t, err, "a marker that disappears during inspection is reclaimable")
	release()
	require.NoError(t, afero.WriteFile(fs, path, []byte("partial"), 0o600))

	old := time.Now().Add(-time.Hour)
	require.NoError(t, fs.Chtimes(path, old, old))
	_, err = AcquireReplacementBusy(fs, dest)
	require.ErrorIs(t, err, ErrReplacementBusy, "an old malformed marker is preserved when ownership is unproven")
	content, readErr := afero.ReadFile(fs, path)
	require.NoError(t, readErr)
	require.Equal(t, "partial", string(content))

	foreign := "/out/w14a-malformed/foreign.jpg"
	isWindows := replacementIsWindows
	replacementIsWindows = true
	t.Cleanup(func() { replacementIsWindows = isWindows })
	writeW14ABusyToken(t, fs, foreign, os.Getpid(), time.Now())
	_, err = AcquireReplacementBusy(fs, foreign)
	require.ErrorIs(t, err, ErrReplacementBusy, "a recent well-formed marker from this live process remains busy")
	require.NoError(t, fs.Remove(ReplacementBusyPath(foreign)))
	writeW14ABusyToken(t, fs, foreign, 999999999, time.Now().Add(-time.Hour))
	release, err = AcquireReplacementBusy(fs, foreign)
	require.NoError(t, err, "a well-formed dead marker is reclaimable")
	release()

	for _, raw := range []string{"", "pid=x,time=1", "pid=1,time=x", "pid=1", "time=1", "junk"} {
		_, _, ok := parseReplacementBusyToken(raw)
		require.False(t, ok, raw)
	}
}

func TestReplacementBusyW14A_ArbitrationErrors(t *testing.T) {
	base := afero.NewMemMapFs()
	dest := "/out/w14a-errors/poster.jpg"
	require.NoError(t, base.MkdirAll("/out/w14a-errors", 0o755))

	_, err := AcquireReplacementBusy(afero.NewReadOnlyFs(base), dest)
	require.Error(t, err)

	for _, tc := range []struct {
		name string
		file w14AFileFailure
	}{
		{name: "write", file: w14AFileFailure{writeErr: errors.New("write wedged")}},
		{name: "sync", file: w14AFileFailure{syncErr: errors.New("sync wedged")}},
		{name: "close", file: w14AFileFailure{closeErr: errors.New("close wedged")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mem := afero.NewMemMapFs()
			fs := &hookFS{
				Fs: mem,
				openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
					file, err := mem.OpenFile(name, flag, perm)
					if err != nil {
						return nil, err
					}
					return &w14AFileFailureFile{File: file, failure: tc.file}, nil
				},
			}
			require.NoError(t, fs.MkdirAll("/out/w14a-errors", 0o755))
			_, err := AcquireReplacementBusy(fs, dest)
			require.Error(t, err)
		})
	}

	readErr := errors.New("marker read wedged")
	require.NoError(t, afero.WriteFile(base, ReplacementBusyPath(dest), []byte("pid=999999999,time=1"), 0o600))
	_, err = AcquireReplacementBusy(newW14AReadFailureFs(base, readErr), dest)
	require.ErrorIs(t, err, readErr)

	statErr := errors.New("marker stat wedged")
	require.NoError(t, afero.WriteFile(base, ReplacementBusyPath(dest), []byte("pid=999999999,time=1"), 0o600))
	_, err = AcquireReplacementBusy(&hookFS{
		Fs: base,
		stat: func(name string) (os.FileInfo, error) {
			if strings.HasSuffix(name, ReplacementBusySuffix) {
				return nil, statErr
			}
			return base.Stat(name)
		},
	}, dest)
	require.ErrorIs(t, err, statErr)

	removeErr := errors.New("marker remove wedged")
	require.NoError(t, afero.WriteFile(base, ReplacementBusyPath(dest), []byte("pid=999999999,time=1"), 0o600))
	_, err = AcquireReplacementBusy(&hookFS{
		Fs: base,
		remove: func(name string) error {
			if strings.HasSuffix(name, ReplacementBusySuffix) || strings.Contains(name, ReplacementBusySuffix+".takeover-") {
				return removeErr
			}
			return base.Remove(name)
		},
	}, dest)
	require.ErrorIs(t, err, removeErr)

	releaseReplacementBusy(base, ReplacementBusyPath(dest), "not-the-owner", nil)
}

func writeW14ABusyToken(t *testing.T, fs afero.Fs, dest string, pid int, created time.Time) {
	t.Helper()
	raw := []byte("pid=" + strconv.Itoa(pid) + ",time=" + strconv.FormatInt(created.UnixNano(), 10))
	require.NoError(t, afero.WriteFile(fs, ReplacementBusyPath(dest), raw, 0o600))
}

type w14AFileFailure struct {
	writeErr error
	syncErr  error
	closeErr error
}

func newW14AReadFailureFs(base afero.Fs, err error) *hookFS {
	return &hookFS{
		Fs: base,
		open: func(name string) (afero.File, error) {
			if strings.HasSuffix(name, ReplacementBusySuffix) {
				return nil, err
			}
			return base.Open(name)
		},
	}
}

type w14AFileFailureFile struct {
	afero.File
	failure w14AFileFailure
}

func (f *w14AFileFailureFile) WriteString(string) (int, error) {
	if f.failure.writeErr != nil {
		return 0, f.failure.writeErr
	}
	return f.File.WriteString("ok")
}

func (f *w14AFileFailureFile) Sync() error {
	if f.failure.syncErr != nil {
		return f.failure.syncErr
	}
	return f.File.Sync()
}

func (f *w14AFileFailureFile) Close() error {
	err := f.File.Close()
	if f.failure.closeErr != nil {
		return f.failure.closeErr
	}
	return err
}

func TestAcquireReplacementBusyW18A_WindowsUnprobeableMarkerIsRetained(t *testing.T) {
	fs := afero.NewMemMapFs()
	dest := "/out/w18a-unprobeable/poster.jpg"
	require.NoError(t, fs.MkdirAll("/out/w18a-unprobeable", 0o755))
	setReplacementW18AProbe(t, func(int) replacementPIDLiveness {
		return replacementPIDUnprobeable
	})
	writeW14ABusyToken(t, fs, dest, os.Getpid()+1002, time.Now().Add(-replacementBusyStaleAge-time.Minute))
	before, err := afero.ReadFile(fs, ReplacementBusyPath(dest))
	require.NoError(t, err)

	_, err = AcquireReplacementBusy(fs, dest)
	require.ErrorIs(t, err, ErrReplacementBusy, "an unprobeable Windows owner is retained")
	after, err := afero.ReadFile(fs, ReplacementBusyPath(dest))
	require.NoError(t, err)
	require.Equal(t, before, after)
}

func setReplacementW18AProbe(t *testing.T, probe func(int) replacementPIDLiveness) {
	t.Helper()
	oldWindows := replacementIsWindows
	oldProbe := replacementProbePIDAliveAware
	replacementIsWindows = true
	replacementProbePIDAliveAware = probe
	t.Cleanup(func() {
		replacementIsWindows = oldWindows
		replacementProbePIDAliveAware = oldProbe
	})
}

func TestAcquireReplacementBusyW20A_AtomicTakeoverClaim(t *testing.T) {
	base := afero.NewMemMapFs()
	dest := "/out/w20-interleave/poster.jpg"
	path := ReplacementBusyPath(dest)
	require.NoError(t, base.MkdirAll("/out/w20-interleave", 0o755))
	writeW20BusyToken(t, base, dest, 999999999, time.Now().Add(-time.Hour))

	oldProbe := replacementProbePIDAliveAware
	oldWindows := replacementIsWindows
	replacementProbePIDAliveAware = func(int) replacementPIDLiveness { return replacementPIDDead }
	replacementIsWindows = false
	t.Cleanup(func() {
		replacementProbePIDAliveAware = oldProbe
		replacementIsWindows = oldWindows
	})

	fs := newW20InterleaveFs(base, path)
	firstResult := make(chan w20AcquireResult, 1)
	secondResult := make(chan w20AcquireResult, 1)
	go func() {
		release, err := AcquireReplacementBusy(fs, dest)
		firstResult <- w20AcquireResult{release: release, err: err}
	}()
	select {
	case <-fs.firstRenameEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("first claimant did not reach takeover rename")
	}

	go func() {
		release, err := AcquireReplacementBusy(fs, dest)
		secondResult <- w20AcquireResult{release: release, err: err}
	}()
	first := awaitW20Result(t, firstResult)
	second := awaitW20Result(t, secondResult)

	require.NoError(t, first.err, "the first source rename claimant owns cleanup")
	require.NotNil(t, first.release)
	require.ErrorIs(t, second.err, ErrReplacementBusy, "the rename loser must re-read the new live marker")
	require.Nil(t, second.release)
	require.Equal(t, int32(3), fs.renameCalls.Load(), "two platform takeover renames + the wave-59 bound-unlink vacate rename of the reclaimed takeover")

	content, err := afero.ReadFile(base, path)
	require.NoError(t, err)
	require.Contains(t, string(content), "pid=")
	entries, err := afero.ReadDir(base, "/out/w20-interleave")
	require.NoError(t, err)
	for _, entry := range entries {
		require.NotContains(t, entry.Name(), ".takeover-", "a losing claimant must not leave a successor")
	}

	first.release()
	_, err = base.Stat(path)
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestAcquireReplacementBusyW20C_PIDReuseStartTimeArms(t *testing.T) {
	base := afero.NewMemMapFs()
	dest := "/out/w20-pid-reuse/poster.jpg"
	require.NoError(t, base.MkdirAll("/out/w20-pid-reuse", 0o755))
	pid := os.Getpid() + 10000
	markerTime := time.Now().Add(-time.Second)
	writeW20BusyToken(t, base, dest, pid, markerTime)

	oldProbe := replacementProbePIDAliveAware
	oldStart := replacementProcessStartTime
	oldWindows := replacementIsWindows
	replacementProbePIDAliveAware = func(gotPID int) replacementPIDLiveness {
		require.Equal(t, pid, gotPID)
		return replacementPIDAlive
	}
	replacementProcessStartTime = func(gotPID int) *time.Time {
		require.Equal(t, pid, gotPID)
		start := markerTime.Add(time.Second)
		return &start
	}
	replacementIsWindows = false
	t.Cleanup(func() {
		replacementProbePIDAliveAware = oldProbe
		replacementProcessStartTime = oldStart
		replacementIsWindows = oldWindows
	})

	release, err := AcquireReplacementBusy(base, dest)
	require.NoError(t, err, "a live PID whose start is after the marker is a reused PID")
	release()

	liveMarkerTime := time.Now()
	writeW20BusyToken(t, base, dest, pid, liveMarkerTime)
	replacementProcessStartTime = func(gotPID int) *time.Time {
		require.Equal(t, pid, gotPID)
		start := liveMarkerTime.Add(-time.Second)
		return &start
	}
	before, err := afero.ReadFile(base, ReplacementBusyPath(dest))
	require.NoError(t, err)
	_, err = AcquireReplacementBusy(base, dest)
	require.ErrorIs(t, err, ErrReplacementBusy, "a live PID whose start predates the marker is the owner")
	after, err := afero.ReadFile(base, ReplacementBusyPath(dest))
	require.NoError(t, err)
	require.Equal(t, before, after)
}

func TestAcquireReplacementBusyW20D_LivenessPrecedesAgeAndUndecidableFallsBack(t *testing.T) {
	base := afero.NewMemMapFs()
	dest := "/out/w20-fallback/poster.jpg"
	path := ReplacementBusyPath(dest)
	require.NoError(t, base.MkdirAll("/out/w20-fallback", 0o755))
	pid := os.Getpid() + 10001

	oldProbe := replacementProbePIDAliveAware
	oldStart := replacementProcessStartTime
	oldWindows := replacementIsWindows
	replacementProbePIDAliveAware = func(int) replacementPIDLiveness { return replacementPIDAlive }
	replacementProcessStartTime = func(int) *time.Time { return nil }
	replacementIsWindows = false
	t.Cleanup(func() {
		replacementProbePIDAliveAware = oldProbe
		replacementProcessStartTime = oldStart
		replacementIsWindows = oldWindows
	})

	writeW20BusyToken(t, base, dest, pid, time.Now().Add(-replacementBusyStaleAge-time.Second))
	_, err := AcquireReplacementBusy(base, dest)
	require.ErrorIs(t, err, ErrReplacementBusy, "a live POSIX marker stays busy past the old age threshold")

	require.NoError(t, base.Remove(path))
	replacementProbePIDAliveAware = func(int) replacementPIDLiveness { return replacementPIDUnprobeable }
	writeW20BusyToken(t, base, dest, pid, time.Now().Add(-replacementBusyStaleAge-time.Second))
	release, err := AcquireReplacementBusy(base, dest)
	require.NoError(t, err, "an undecidable POSIX probe uses the stale-age fallback")
	release()

	replacementProbePIDAliveAware = func(int) replacementPIDLiveness { return replacementPIDUnprobeable }
	writeW20BusyToken(t, base, dest, pid, time.Now())
	_, err = AcquireReplacementBusy(base, dest)
	require.ErrorIs(t, err, ErrReplacementBusy, "a fresh undecidable marker remains busy")

	require.NoError(t, base.Remove(path))
	replacementProbePIDAliveAware = func(int) replacementPIDLiveness { return replacementPIDLiveness(99) }
	writeW20BusyToken(t, base, dest, pid, time.Now().Add(-replacementBusyStaleAge-time.Second))
	_, err = AcquireReplacementBusy(base, dest)
	require.ErrorIs(t, err, ErrReplacementBusy, "an unknown probe result fails closed")
}

func TestAcquireReplacementBusyW20E_ClaimFailuresFailClosed(t *testing.T) {
	base := afero.NewMemMapFs()
	dest := "/out/w20-errors/poster.jpg"
	path := ReplacementBusyPath(dest)
	require.NoError(t, base.MkdirAll("/out/w20-errors", 0o755))
	pid := os.Getpid() + 10002
	oldProbe := replacementProbePIDAliveAware
	oldStart := replacementProcessStartTime
	oldWindows := replacementIsWindows
	oldRandom := replacementBusyRandom
	oldCryptoRead := replacementCryptoRandomRead
	replacementProbePIDAliveAware = func(int) replacementPIDLiveness { return replacementPIDDead }
	replacementProcessStartTime = oldStart
	replacementIsWindows = false
	t.Cleanup(func() {
		replacementProbePIDAliveAware = oldProbe
		replacementProcessStartTime = oldStart
		replacementIsWindows = oldWindows
		replacementBusyRandom = oldRandom
		replacementCryptoRandomRead = oldCryptoRead
	})

	randomErr := errors.New("random wedged")
	replacementCryptoRandomRead = func([]byte) (int, error) { return 0, randomErr }
	_, err := replacementBusyRandomPlatform()
	require.ErrorIs(t, err, randomErr)
	replacementCryptoRandomRead = oldCryptoRead

	writeW20BusyToken(t, base, dest, pid, time.Now().Add(-time.Hour))
	replacementBusyRandom = func() (uint64, error) { return 0, randomErr }
	_, err = AcquireReplacementBusy(base, dest)
	require.ErrorIs(t, err, randomErr)
	_, err = base.Stat(path)
	require.NoError(t, err, "name-generation failure leaves the old marker in place")

	require.NoError(t, base.Remove(path))
	writeW20BusyToken(t, base, dest, pid, time.Now().Add(-time.Hour))
	replacementBusyRandom = func() (uint64, error) { return 1, nil }
	renameErr := errors.New("rename wedged")
	fs, _ := newW20RenameCountFs(base, renameErr)
	_, err = AcquireReplacementBusy(fs, dest)
	require.ErrorIs(t, err, renameErr)
	_, err = base.Stat(path)
	require.NoError(t, err, "rename failure leaves the old marker in place")
}

func TestAcquireReplacementBusyW20G_LoserReinspectionRetainsMalformedMarker(t *testing.T) {
	base := afero.NewMemMapFs()
	dest := "/out/w20-lost-malformed/poster.jpg"
	path := ReplacementBusyPath(dest)
	require.NoError(t, base.MkdirAll("/out/w20-lost-malformed", 0o755))
	writeW20BusyToken(t, base, dest, 999999999, time.Now().Add(-time.Hour))

	oldProbe := replacementProbePIDAliveAware
	oldWindows := replacementIsWindows
	replacementProbePIDAliveAware = func(int) replacementPIDLiveness { return replacementPIDDead }
	replacementIsWindows = false
	t.Cleanup(func() {
		replacementProbePIDAliveAware = oldProbe
		replacementIsWindows = oldWindows
	})

	old := time.Now().Add(-replacementBusyStaleAge - time.Minute)
	var renameCalls atomic.Int32
	fs := &hookFS{
		Fs: base,
		rename: func(_, _ string) error {
			renameCalls.Add(1)
			_ = afero.WriteFile(base, path, []byte("user-owned bytes"), 0o644)
			_ = base.Chtimes(path, old, old)
			return os.ErrNotExist
		},
	}
	_, err := AcquireReplacementBusy(fs, dest)
	require.ErrorIs(t, err, ErrReplacementBusy)
	require.Equal(t, int32(1), renameCalls.Load())
	content, err := afero.ReadFile(base, path)
	require.NoError(t, err)
	require.Equal(t, "user-owned bytes", string(content))
}

func TestAcquireReplacementBusyW20H_LostSourceIsRecheckedBeforeCreate(t *testing.T) {
	base := afero.NewMemMapFs()
	dest := "/out/w20-lost-absent/poster.jpg"
	path := ReplacementBusyPath(dest)
	require.NoError(t, base.MkdirAll("/out/w20-lost-absent", 0o755))
	writeW20BusyToken(t, base, dest, 999999999, time.Now().Add(-time.Hour))

	oldProbe := replacementProbePIDAliveAware
	oldWindows := replacementIsWindows
	replacementProbePIDAliveAware = func(int) replacementPIDLiveness { return replacementPIDDead }
	replacementIsWindows = false
	t.Cleanup(func() {
		replacementProbePIDAliveAware = oldProbe
		replacementIsWindows = oldWindows
	})

	var renameCalls atomic.Int32
	fs := &hookFS{
		Fs: base,
		rename: func(oldpath, newpath string) error {
			if renameCalls.Add(1) == 1 {
				if err := base.Remove(oldpath); err != nil {
					return err
				}
				return os.ErrNotExist
			}
			return base.Rename(oldpath, newpath)
		},
	}
	release, err := AcquireReplacementBusy(fs, dest)
	require.NoError(t, err)
	require.Equal(t, int32(1), renameCalls.Load())
	release()
	_, err = base.Stat(path)
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestAcquireReplacementBusyW20F_LoserReinspectionErrorsFailClosed(t *testing.T) {
	base := afero.NewMemMapFs()
	dest := "/out/w20-reinspect/poster.jpg"
	require.NoError(t, base.MkdirAll("/out/w20-reinspect", 0o755))
	writeW20BusyToken(t, base, dest, 999999999, time.Now().Add(-time.Hour))

	oldProbe := replacementProbePIDAliveAware
	oldWindows := replacementIsWindows
	replacementProbePIDAliveAware = func(int) replacementPIDLiveness { return replacementPIDDead }
	replacementIsWindows = false
	t.Cleanup(func() {
		replacementProbePIDAliveAware = oldProbe
		replacementIsWindows = oldWindows
	})

	inspectErr := errors.New("reinspection wedged")
	var renameCalls atomic.Int32
	fs := &hookFS{
		Fs: base,
		rename: func(_, _ string) error {
			renameCalls.Add(1)
			return os.ErrNotExist
		},
		open: func(name string) (afero.File, error) {
			if renameCalls.Load() > 0 && strings.HasSuffix(name, ReplacementBusySuffix) {
				return nil, inspectErr
			}
			return base.Open(name)
		},
	}
	_, err := AcquireReplacementBusy(fs, dest)
	require.ErrorIs(t, err, inspectErr)
	require.Equal(t, int32(1), renameCalls.Load())
}

func writeW20BusyToken(t *testing.T, fs afero.Fs, dest string, pid int, created time.Time) {
	t.Helper()
	raw := []byte(fmt.Sprintf("pid=%d,time=%d", pid, created.UnixNano()))
	require.NoError(t, afero.WriteFile(fs, ReplacementBusyPath(dest), raw, 0o600))
}

type w20AcquireResult struct {
	release func()
	err     error
}

func awaitW20Result(t *testing.T, ch <-chan w20AcquireResult) w20AcquireResult {
	t.Helper()
	select {
	case result := <-ch:
		return result
	case <-time.After(5 * time.Second):
		t.Fatal("claimant did not finish")
		return w20AcquireResult{}
	}
}

type w20InterleaveFs struct {
	afero.Fs
	path                string
	firstRenameEntered  chan struct{}
	secondRenameEntered chan struct{}
	firstRenamed        chan struct{}
	secondAttempted     chan struct{}
	markerRecreated     chan struct{}
	firstEnteredOnce    sync.Once
	secondEnteredOnce   sync.Once
	firstRenamedOnce    sync.Once
	secondAttemptedOnce sync.Once
	markerRecreatedOnce sync.Once
	renameCalls         atomic.Int32
}

func newW20InterleaveFs(fs afero.Fs, path string) *w20InterleaveFs {
	return &w20InterleaveFs{
		Fs:                  fs,
		path:                path,
		firstRenameEntered:  make(chan struct{}),
		secondRenameEntered: make(chan struct{}),
		firstRenamed:        make(chan struct{}),
		secondAttempted:     make(chan struct{}),
		markerRecreated:     make(chan struct{}),
	}
}

func (f *w20InterleaveFs) OpenFile(name string, flag int, perm os.FileMode) (afero.File, error) {
	file, err := f.Fs.OpenFile(name, flag, perm)
	if err == nil && name == f.path && flag&os.O_EXCL != 0 {
		f.markerRecreatedOnce.Do(func() { close(f.markerRecreated) })
	}
	return file, err
}

func (f *w20InterleaveFs) Rename(oldpath, newpath string) error {
	call := f.renameCalls.Add(1)
	switch call {
	case 1:
		f.firstEnteredOnce.Do(func() { close(f.firstRenameEntered) })
		<-f.secondRenameEntered
		err := f.Fs.Rename(oldpath, newpath)
		f.firstRenamedOnce.Do(func() { close(f.firstRenamed) })
		<-f.secondAttempted
		return err
	case 2:
		f.secondEnteredOnce.Do(func() { close(f.secondRenameEntered) })
		<-f.firstRenamed
		err := f.Fs.Rename(oldpath, newpath)
		f.secondAttemptedOnce.Do(func() { close(f.secondAttempted) })
		<-f.markerRecreated
		return err
	default:
		return f.Fs.Rename(oldpath, newpath)
	}
}

func newW20RenameCountFs(base afero.Fs, renameErr error) (*hookFS, *atomic.Int32) {
	var renameCalls atomic.Int32
	return &hookFS{
		Fs: base,
		rename: func(oldpath, newpath string) error {
			renameCalls.Add(1)
			if renameErr != nil {
				return renameErr
			}
			return base.Rename(oldpath, newpath)
		},
	}, &renameCalls
}

func TestAcquireReplacementBusyW28_StaleTokenMismatchRestoresFreePath(t *testing.T) {
	base, dest, fs := newW28Interleave(t, false)
	stale := []byte(fmt.Sprintf("pid=%d,time=%d", 999999999, time.Now().Add(-time.Hour).UnixNano()))
	require.NoError(t, afero.WriteFile(base, ReplacementBusyPath(dest), stale, 0o600))
	setW28DeadProbe(t)

	bResult := make(chan w28AcquireResult, 1)
	go func() {
		release, err := AcquireReplacementBusy(fs, dest)
		bResult <- w28AcquireResult{release: release, err: err}
	}()
	select {
	case <-fs.firstRenameEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("delayed claimant did not reach takeover rename")
	}

	aResult := make(chan w28AcquireResult, 1)
	go func() {
		release, err := AcquireReplacementBusy(fs, dest)
		aResult <- w28AcquireResult{release: release, err: err}
	}()
	select {
	case <-fs.liveMarkerReady:
	case <-time.After(5 * time.Second):
		t.Fatal("winning claimant did not create its live marker")
	}
	liveToken, err := afero.ReadFile(base, ReplacementBusyPath(dest))
	require.NoError(t, err)
	close(fs.allowFirstRename)

	a := awaitW28Result(t, aResult)
	b := awaitW28Result(t, bResult)
	require.NoError(t, a.err)
	require.NotNil(t, a.release)
	require.ErrorIs(t, b.err, ErrReplacementBusy, "a claimant that renamed a newer live token must back down")
	require.Nil(t, b.release)

	restored, err := afero.ReadFile(base, ReplacementBusyPath(dest))
	require.NoError(t, err)
	require.Equal(t, liveToken, restored, "the delayed claimant must return the marker it took")
	requireW28NoRecoveryArtifacts(t, base, "/out/w28-free")

	a.release()
	_, err = base.Stat(ReplacementBusyPath(dest))
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestAcquireReplacementBusyW28_StaleTokenMismatchQuarantinesWhenReclaimed(t *testing.T) {
	base, dest, fs := newW28Interleave(t, true)
	stale := []byte(fmt.Sprintf("pid=%d,time=%d", 999999999, time.Now().Add(-time.Hour).UnixNano()))
	require.NoError(t, afero.WriteFile(base, ReplacementBusyPath(dest), stale, 0o600))
	setW28DeadProbe(t)

	var logs bytes.Buffer
	restoreLog := logging.SetOutput(&logs)
	t.Cleanup(restoreLog)

	bResult := make(chan w28AcquireResult, 1)
	go func() {
		release, err := AcquireReplacementBusy(fs, dest)
		bResult <- w28AcquireResult{release: release, err: err}
	}()
	select {
	case <-fs.firstRenameEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("delayed claimant did not reach takeover rename")
	}

	aResult := make(chan w28AcquireResult, 1)
	go func() {
		release, err := AcquireReplacementBusy(fs, dest)
		aResult <- w28AcquireResult{release: release, err: err}
	}()
	select {
	case <-fs.liveMarkerReady:
	case <-time.After(5 * time.Second):
		t.Fatal("winning claimant did not create its live marker")
	}
	liveToken, err := afero.ReadFile(base, ReplacementBusyPath(dest))
	require.NoError(t, err)
	a := awaitW28Result(t, aResult)
	require.NoError(t, a.err)
	require.NotNil(t, a.release)
	close(fs.allowFirstRename)

	select {
	case <-fs.secondTakeoverRenamed:
	case <-time.After(5 * time.Second):
		t.Fatal("delayed claimant did not finish the delayed takeover rename")
	}

	thirdResult := make(chan w28AcquireResult, 1)
	go func() {
		release, err := AcquireReplacementBusy(fs, dest)
		thirdResult <- w28AcquireResult{release: release, err: err}
	}()
	third := awaitW28Result(t, thirdResult)
	require.NoError(t, third.err)
	require.NotNil(t, third.release)
	thirdToken, err := afero.ReadFile(base, ReplacementBusyPath(dest))
	require.NoError(t, err)
	if runtime.GOOS != "windows" {
		require.NotEqual(t, liveToken, thirdToken)
	}
	close(fs.allowSecondTakeoverRename)

	b := awaitW28Result(t, bResult)
	require.ErrorIs(t, b.err, ErrReplacementBusy)
	require.Nil(t, b.release)
	require.Contains(t, logs.String(), "quarantine")

	current, err := afero.ReadFile(base, ReplacementBusyPath(dest))
	require.NoError(t, err)
	require.Equal(t, thirdToken, current, "the third claimant's live marker must not be overwritten")
	quarantined := w28RecoveryFiles(t, base, "/out/w28-quarantine", ".quarantine-")
	require.Len(t, quarantined, 1)
	preserved, err := afero.ReadFile(base, quarantined[0])
	require.NoError(t, err)
	require.Equal(t, liveToken, preserved, "the marker taken from the winner must survive quarantine")

	a.release()
	if runtime.GOOS != "windows" {
		current, err = afero.ReadFile(base, ReplacementBusyPath(dest))
		require.NoError(t, err)
		require.Equal(t, thirdToken, current, "the old owner's release must not remove the third owner's marker")
	}
	third.release()
	_, err = base.Stat(ReplacementBusyPath(dest))
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestAcquireReplacementBusyW28_DisappearedInspectionRefreshes(t *testing.T) {
	base := afero.NewMemMapFs()
	dest := "/out/w28-disappeared/poster.jpg"
	path := ReplacementBusyPath(dest)
	require.NoError(t, base.MkdirAll("/out/w28-disappeared", 0o755))
	writeW28StaleMarker(t, base, dest)
	setW28DeadProbe(t)

	var seen atomic.Bool
	fs := &hookFS{
		Fs: base,
		open: func(name string) (afero.File, error) {
			if name == path && seen.CompareAndSwap(false, true) {
				_ = base.Remove(name)
				return nil, os.ErrNotExist
			}
			return base.Open(name)
		},
	}
	release, err := AcquireReplacementBusy(fs, dest)
	require.NoError(t, err, "a marker that vanished before its bytes were captured must be refreshed")
	release()
	_, err = base.Stat(path)
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestAcquireReplacementBusyW28_TakeoverReadAndRecoveryErrorsFailClosed(t *testing.T) {
	t.Run("takeover read", func(t *testing.T) {
		base := afero.NewMemMapFs()
		dest := "/out/w28-read-error/poster.jpg"
		require.NoError(t, base.MkdirAll("/out/w28-read-error", 0o755))
		writeW28StaleMarker(t, base, dest)
		setW28DeadProbe(t)
		readErr := errors.New("takeover read wedged")
		prefix := ReplacementBusyPath(dest) + ".takeover-"
		fs := &hookFS{
			Fs: base,
			open: func(name string) (afero.File, error) {
				if strings.HasPrefix(name, prefix) {
					return nil, readErr
				}
				return base.Open(name)
			},
		}

		_, err := AcquireReplacementBusy(fs, dest)
		require.ErrorIs(t, err, readErr)
	})

	t.Run("mismatch recovery", func(t *testing.T) {
		base := afero.NewMemMapFs()
		dest := "/out/w28-recovery-error/poster.jpg"
		require.NoError(t, base.MkdirAll("/out/w28-recovery-error", 0o755))
		writeW28StaleMarker(t, base, dest)
		setW28DeadProbe(t)
		reserveErr := errors.New("restore reservation wedged")
		markerPath := ReplacementBusyPath(dest)
		var renamed atomic.Bool
		fs := &hookFS{
			Fs: base,
			rename: func(oldpath, newpath string) error {
				err := base.Rename(oldpath, newpath)
				if err == nil && oldpath == markerPath {
					renamed.Store(true)
					_ = afero.WriteFile(base, newpath, []byte("pid=123,time=789"), 0o600)
				}
				return err
			},
			openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
				if name == markerPath && renamed.Load() && flag&os.O_EXCL != 0 {
					return nil, reserveErr
				}
				return base.OpenFile(name, flag, perm)
			},
		}

		_, err := AcquireReplacementBusy(fs, dest)
		require.ErrorIs(t, err, reserveErr)
	})
}

func TestReplacementBusyW28_ReturnTakeoverErrorBranches(t *testing.T) {
	t.Run("restore placeholder close", func(t *testing.T) {
		base, path, takeover, content := newW28TakeoverFixture(t, false)
		closeErr := errors.New("restore placeholder close wedged")
		fs := newW28FailureFileFs(base, path, "", nil, false, nil, closeErr)
		err := replacementBusyReturnTakeover(fs, path, takeover, content, w28TakeoverIdentity(t, base, takeover))
		require.ErrorIs(t, err, closeErr)
	})

	t.Run("restore rename", func(t *testing.T) {
		base, path, takeover, content := newW28TakeoverFixture(t, false)
		renameErr := errors.New("restore rename wedged")
		fs := newW28RenameFailureFs(base, takeover, path, renameErr)
		err := replacementBusyReturnTakeover(fs, path, takeover, content, w28TakeoverIdentity(t, base, takeover))
		require.ErrorIs(t, err, renameErr)
	})

	t.Run("quarantine name", func(t *testing.T) {
		base, path, takeover, content := newW28TakeoverFixture(t, true)
		randomErr := errors.New("quarantine random wedged")
		oldRandom := replacementBusyRandom
		replacementBusyRandom = func() (uint64, error) { return 0, randomErr }
		t.Cleanup(func() { replacementBusyRandom = oldRandom })
		err := replacementBusyReturnTakeover(base, path, takeover, content, w28TakeoverIdentity(t, base, takeover))
		require.ErrorIs(t, err, randomErr)
	})

	t.Run("quarantine open", func(t *testing.T) {
		base, path, takeover, content := newW28TakeoverFixture(t, true)
		openErr := errors.New("quarantine open wedged")
		fs := newW28OpenFileFailureFs(base, "", replacementBusyQuarantineMark, openErr)
		err := replacementBusyReturnTakeover(fs, path, takeover, content, w28TakeoverIdentity(t, base, takeover))
		require.ErrorIs(t, err, openErr)
	})

	t.Run("quarantine write", func(t *testing.T) {
		base, path, takeover, content := newW28TakeoverFixture(t, true)
		writeErr := errors.New("quarantine write wedged")
		fs := newW28FailureFileFs(base, "", replacementBusyQuarantineMark, writeErr, false, nil, nil)
		err := replacementBusyReturnTakeover(fs, path, takeover, content, w28TakeoverIdentity(t, base, takeover))
		require.ErrorIs(t, err, writeErr)
	})

	t.Run("quarantine short write", func(t *testing.T) {
		base, path, takeover, content := newW28TakeoverFixture(t, true)
		fs := newW28FailureFileFs(base, "", replacementBusyQuarantineMark, nil, true, nil, nil)
		err := replacementBusyReturnTakeover(fs, path, takeover, content, w28TakeoverIdentity(t, base, takeover))
		require.Error(t, err)
		require.Contains(t, err.Error(), "short write")
	})

	t.Run("quarantine sync", func(t *testing.T) {
		base, path, takeover, content := newW28TakeoverFixture(t, true)
		syncErr := errors.New("quarantine sync wedged")
		fs := newW28FailureFileFs(base, "", replacementBusyQuarantineMark, nil, false, syncErr, nil)
		err := replacementBusyReturnTakeover(fs, path, takeover, content, w28TakeoverIdentity(t, base, takeover))
		require.ErrorIs(t, err, syncErr)
	})

	t.Run("quarantine close", func(t *testing.T) {
		base, path, takeover, content := newW28TakeoverFixture(t, true)
		closeErr := errors.New("quarantine close wedged")
		fs := newW28FailureFileFs(base, "", replacementBusyQuarantineMark, nil, false, nil, closeErr)
		err := replacementBusyReturnTakeover(fs, path, takeover, content, w28TakeoverIdentity(t, base, takeover))
		require.ErrorIs(t, err, closeErr)
	})

}

func w28TakeoverIdentity(t *testing.T, fs afero.Fs, takeover string) os.FileInfo {
	t.Helper()
	info, err := fs.Stat(takeover)
	require.NoError(t, err)
	return info
}

func writeW28StaleMarker(t *testing.T, fs afero.Fs, dest string) {
	t.Helper()
	raw := []byte(fmt.Sprintf("pid=%d,time=%d", 999999999, time.Now().Add(-time.Hour).UnixNano()))
	require.NoError(t, afero.WriteFile(fs, ReplacementBusyPath(dest), raw, 0o600))
}

func newW28TakeoverFixture(t *testing.T, occupied bool) (afero.Fs, string, string, []byte) {
	t.Helper()
	base := afero.NewMemMapFs()
	dir := "/out/w28-helper"
	require.NoError(t, base.MkdirAll(dir, 0o755))
	path := ReplacementBusyPath(dir + "/poster.jpg")
	takeover := path + ".takeover-test"
	content := []byte("pid=123,time=456")
	if occupied {
		require.NoError(t, afero.WriteFile(base, path, []byte("pid=999,time=789"), 0o600))
	}
	require.NoError(t, afero.WriteFile(base, takeover, content, 0o600))
	return base, path, takeover, content
}

func newW28OpenFileFailureFs(base afero.Fs, failPath, failContains string, err error) *hookFS {
	return &hookFS{
		Fs: base,
		openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			if (failPath != "" && name == failPath) || (failContains != "" && strings.Contains(name, failContains)) {
				return nil, err
			}
			return base.OpenFile(name, flag, perm)
		},
	}
}

func newW28RenameFailureFs(base afero.Fs, oldPath, newPath string, err error) *hookFS {
	return &hookFS{
		Fs: base,
		rename: func(oldname, newname string) error {
			if oldname == oldPath && newname == newPath {
				return err
			}
			return base.Rename(oldname, newname)
		},
	}
}

func newW28FailureFileFs(base afero.Fs, failPath, failContains string, writeErr error, shortWrite bool, syncErr, closeErr error) *hookFS {
	return &hookFS{
		Fs: base,
		openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			file, err := base.OpenFile(name, flag, perm)
			if err != nil {
				return nil, err
			}
			if (failPath != "" && name == failPath) || (failContains != "" && strings.Contains(name, failContains)) {
				return &w28FailureFile{File: file, writeErr: writeErr, shortWrite: shortWrite, syncErr: syncErr, closeErr: closeErr}, nil
			}
			return file, nil
		},
	}
}

type w28FailureFile struct {
	afero.File
	writeErr   error
	shortWrite bool
	syncErr    error
	closeErr   error
}

func (f *w28FailureFile) Write(p []byte) (int, error) {
	if f.writeErr != nil {
		return 0, f.writeErr
	}
	if f.shortWrite {
		return len(p) - 1, nil
	}
	return f.File.Write(p)
}

func (f *w28FailureFile) Sync() error {
	if f.syncErr != nil {
		return f.syncErr
	}
	return f.File.Sync()
}

func (f *w28FailureFile) Close() error {
	err := f.File.Close()
	if f.closeErr != nil {
		return f.closeErr
	}
	return err
}

func setW28DeadProbe(t *testing.T) {
	t.Helper()
	oldProbe := replacementProbePIDAliveAware
	oldWindows := replacementIsWindows
	replacementProbePIDAliveAware = func(int) replacementPIDLiveness { return replacementPIDDead }
	replacementIsWindows = false
	t.Cleanup(func() {
		replacementProbePIDAliveAware = oldProbe
		replacementIsWindows = oldWindows
	})
}

type w28AcquireResult struct {
	release func()
	err     error
}

type w28InterleaveFs struct {
	afero.Fs
	markerPath                string
	blockSecondTakeoverRead   bool
	firstRenameEntered        chan struct{}
	allowFirstRename          chan struct{}
	liveMarkerReady           chan struct{}
	secondTakeoverRenamed     chan struct{}
	allowSecondTakeoverRename chan struct{}
	firstRenameOnce           sync.Once
	liveMarkerOnce            sync.Once
	secondRenameOnce          sync.Once
	renameCalls               atomic.Int32
	markerCreates             atomic.Int32
}

func newW28Interleave(t *testing.T, blockSecondRead bool) (afero.Fs, string, *w28InterleaveFs) {
	t.Helper()
	base := afero.NewMemMapFs()
	dir := "/out/w28-free"
	if blockSecondRead {
		dir = "/out/w28-quarantine"
	}
	require.NoError(t, base.MkdirAll(dir, 0o755))
	dest := dir + "/poster.jpg"
	return base, dest, &w28InterleaveFs{
		Fs:                        base,
		markerPath:                ReplacementBusyPath(dest),
		blockSecondTakeoverRead:   blockSecondRead,
		firstRenameEntered:        make(chan struct{}),
		allowFirstRename:          make(chan struct{}),
		liveMarkerReady:           make(chan struct{}),
		secondTakeoverRenamed:     make(chan struct{}),
		allowSecondTakeoverRename: make(chan struct{}),
	}
}

func (f *w28InterleaveFs) Rename(oldpath, newpath string) error {
	call := f.renameCalls.Add(1)
	if call == 1 {
		f.firstRenameOnce.Do(func() { close(f.firstRenameEntered) })
		<-f.allowFirstRename
		err := f.Fs.Rename(oldpath, newpath)
		if f.blockSecondTakeoverRead {
			f.secondRenameOnce.Do(func() { close(f.secondTakeoverRenamed) })
			<-f.allowSecondTakeoverRename
		}
		return err
	}
	return f.Fs.Rename(oldpath, newpath)
}

func (f *w28InterleaveFs) OpenFile(name string, flag int, perm os.FileMode) (afero.File, error) {
	file, err := f.Fs.OpenFile(name, flag, perm)
	if err != nil {
		return nil, err
	}
	if name == f.markerPath && flag&os.O_EXCL != 0 && f.markerCreates.Add(1) == 1 {
		return &hookFile{
			File: file,
			close: func() error {
				cerr := file.Close()
				if cerr == nil {
					f.liveMarkerOnce.Do(func() { close(f.liveMarkerReady) })
				}
				return cerr
			},
		}, nil
	}
	return file, nil
}

func awaitW28Result(t *testing.T, ch <-chan w28AcquireResult) w28AcquireResult {
	t.Helper()
	select {
	case result := <-ch:
		return result
	case <-time.After(5 * time.Second):
		t.Fatal("claimant did not finish")
		return w28AcquireResult{}
	}
}

func requireW28NoRecoveryArtifacts(t *testing.T, fs afero.Fs, dir string) {
	t.Helper()
	for _, entry := range w28RecoveryFiles(t, fs, dir, ".takeover-") {
		t.Errorf("unexpected takeover artifact %s", entry)
	}
	for _, entry := range w28RecoveryFiles(t, fs, dir, ".quarantine-") {
		t.Errorf("unexpected quarantine artifact %s", entry)
	}
}

func w28RecoveryFiles(t *testing.T, fs afero.Fs, dir, marker string) []string {
	t.Helper()
	entries, err := afero.ReadDir(fs, dir)
	require.NoError(t, err)
	var paths []string
	for _, entry := range entries {
		if strings.Contains(entry.Name(), marker) {
			paths = append(paths, dir+"/"+entry.Name())
		}
	}
	return paths
}

func TestReplacementBusyW34_ReleaseRetryLegs(t *testing.T) {

	t.Run("persistent unlink wedge frees the name and leaves only the scratch", func(t *testing.T) {
		setW34ReleaseBackoff(t, []time.Duration{time.Nanosecond, time.Nanosecond})
		base := afero.NewMemMapFs()
		require.NoError(t, base.MkdirAll("/out/w34-wedge", 0o755))
		dest := "/out/w34-wedge/poster.jpg"
		path := ReplacementBusyPath(dest)
		removeErr := errors.New("network fs wedged")
		fs, attempts := newW34RemoveWedgeFs(base, removeErr, -1)

		var logs bytes.Buffer
		restoreLog := logging.SetOutput(&logs)
		t.Cleanup(restoreLog)

		release, err := AcquireReplacementBusy(fs, dest)
		require.NoError(t, err)
		release()

		require.EqualValues(t, 1+len(replacementBusyReleaseBackoff), attempts.Load(),
			"a persistent wedge burns the terminal unlink plus every backoff retry (each attempt rewinds onto the scratch first)")
		_, err = base.Stat(path)
		require.ErrorIs(t, err, os.ErrNotExist,
			"the marker name is freed by the take-aside even when every unlink wedges")
		require.Contains(t, logs.String(), "take-aside unlink")
		require.Contains(t, logs.String(), removeErr.Error())
		require.Len(t, w28RecoveryFiles(t, base, "/out/w34-wedge", ".takeover-"), 1,
			"the inert scratch awaits manual cleanup")

		release2, err := AcquireReplacementBusy(base, dest)
		require.NoError(t, err)
		release2()
	})

	t.Run("scratch swap under the unlink refuses and preserves", func(t *testing.T) {
		setW34ReleaseBackoff(t, []time.Duration{time.Nanosecond, time.Nanosecond})
		base := afero.NewMemMapFs()
		require.NoError(t, base.MkdirAll("/out/w34-swap", 0o755))
		dest := "/out/w34-swap/poster.jpg"
		var calls atomic.Int32
		fs := &hookFS{
			Fs: base,
			stat: func(name string) (os.FileInfo, error) {
				if strings.Contains(name, ".takeover-") && !strings.Contains(name, ".vac.") && calls.Add(1) == 4 {
					_ = base.Remove(name)
					if err := afero.WriteFile(base, name, []byte("foreign scratch swap"), 0o600); err != nil {
						return nil, err
					}
				}
				return base.Stat(name)
			},
		}

		var logs bytes.Buffer
		restoreLog := logging.SetOutput(&logs)
		t.Cleanup(restoreLog)

		release, err := AcquireReplacementBusy(fs, dest)
		require.NoError(t, err)
		release()
		_, err = base.Stat(ReplacementBusyPath(dest))
		require.ErrorIs(t, err, os.ErrNotExist, "our marker is gone — the take-aside completed the release")
		require.Contains(t, logs.String(), "take-aside unlink")
		scratches := w28RecoveryFiles(t, base, "/out/w34-swap", ".takeover-")
		require.Len(t, scratches, 1)
		got, err := afero.ReadFile(base, scratches[0])
		require.NoError(t, err)
		require.Equal(t, "foreign scratch swap", string(got),
			"the foreign occupant at the scratch name is never unlinked")
	})

	t.Run("take-aside identity mismatch restores and never deletes", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, base.MkdirAll("/out/w34-mismatch", 0o755))
		dest := "/out/w34-mismatch/poster.jpg"
		path := ReplacementBusyPath(dest)
		foreign := []byte("pid=999999999,time=1")
		var seen atomic.Bool
		fs := &hookFS{
			Fs: base,
			rename: func(oldname, newname string) error {
				if oldname == path && seen.CompareAndSwap(false, true) {
					_ = base.Remove(oldname)
					if err := afero.WriteFile(base, oldname, foreign, 0o600); err != nil {
						return err
					}
				}
				return base.Rename(oldname, newname)
			},
		}

		var logs bytes.Buffer
		restoreLog := logging.SetOutput(&logs)
		t.Cleanup(restoreLog)

		release, err := AcquireReplacementBusy(fs, dest)
		require.NoError(t, err)
		release()

		content, err := afero.ReadFile(base, path)
		require.NoError(t, err)
		require.Equal(t, foreign, content,
			"the swapped-in foreign marker moved back onto the marker name — never deleted")
		require.Contains(t, logs.String(), "could not be taken aside")
	})

	t.Run("observation races the token read and refuses silently", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, base.MkdirAll("/out/w34-obsrace", 0o755))
		dest := "/out/w34-obsrace/poster.jpg"
		path := ReplacementBusyPath(dest)
		foreign := []byte("pid=999999999,time=1")
		var seen atomic.Bool
		fs := &hookFS{
			Fs: base,
			rename: func(oldname, newname string) error {
				err := base.Rename(oldname, newname)
				if err == nil && oldname == path && seen.CompareAndSwap(false, true) {
					_ = afero.WriteFile(base, oldname, foreign, 0o600)
				}
				return err
			},
		}

		release, err := AcquireReplacementBusy(fs, dest)
		require.NoError(t, err)
		release()
		content, err := afero.ReadFile(base, path)
		require.NoError(t, err)
		require.Equal(t, foreign, content, "a marker replaced before the observation read is never touched")
	})

	t.Run("scratch claim stat failure drops the reservation and warns", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, base.MkdirAll("/out/w34-claimstatfail", 0o755))
		dest := "/out/w34-claimstatfail/poster.jpg"
		path := ReplacementBusyPath(dest)
		statErr := errors.New("reservation stat wedged")
		fs := &hookFS{
			Fs: base,
			openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
				file, err := base.OpenFile(name, flag, perm)
				if err != nil {
					return nil, err
				}
				if strings.Contains(name, ".takeover-") && flag&os.O_EXCL != 0 {
					return &hookFile{
						File: file,
						stat: func() (os.FileInfo, error) { return nil, statErr },
					}, nil
				}
				return file, nil
			},
		}

		var logs bytes.Buffer
		restoreLog := logging.SetOutput(&logs)
		t.Cleanup(restoreLog)

		release, err := AcquireReplacementBusy(fs, dest)
		require.NoError(t, err)
		token, err := afero.ReadFile(base, path)
		require.NoError(t, err)
		release()
		content, err := afero.ReadFile(base, path)
		require.NoError(t, err)
		require.Equal(t, token, content, "an unreadable scratch reservation leaves the marker live")
		require.Contains(t, logs.String(), statErr.Error())
		require.NotEmpty(t, w28RecoveryFiles(t, base, "/out/w34-claimstatfail", ".takeover-"),
			"the unproven reservation is retained for manual cleanup")
	})

	t.Run("scratch claim close failure drops the reservation and warns", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, base.MkdirAll("/out/w34-claimclosefail", 0o755))
		dest := "/out/w34-claimclosefail/poster.jpg"
		path := ReplacementBusyPath(dest)
		closeErr := errors.New("reservation close wedged")
		fs := &hookFS{
			Fs: base,
			openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
				file, err := base.OpenFile(name, flag, perm)
				if err != nil {
					return nil, err
				}
				if strings.Contains(name, ".takeover-") && flag&os.O_EXCL != 0 {
					return &hookFile{
						File:  file,
						close: func() error { return closeErr },
					}, nil
				}
				return file, nil
			},
		}

		var logs bytes.Buffer
		restoreLog := logging.SetOutput(&logs)
		t.Cleanup(restoreLog)

		release, err := AcquireReplacementBusy(fs, dest)
		require.NoError(t, err)
		token, err := afero.ReadFile(base, path)
		require.NoError(t, err)
		release()
		content, err := afero.ReadFile(base, path)
		require.NoError(t, err)
		require.Equal(t, token, content)
		require.Contains(t, logs.String(), closeErr.Error())
		recovery := w28RecoveryFiles(t, base, "/out/w34-claimclosefail", ".takeover-")
		_ = recovery
	})

	t.Run("scratch naming failure warns and keeps the marker", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, base.MkdirAll("/out/w34-namefail", 0o755))
		dest := "/out/w34-namefail/poster.jpg"
		path := ReplacementBusyPath(dest)
		nameErr := errors.New("entropy wedged")
		oldRandom := replacementBusyRandom
		replacementBusyRandom = func() (uint64, error) { return 0, nameErr }
		t.Cleanup(func() { replacementBusyRandom = oldRandom })

		var logs bytes.Buffer
		restoreLog := logging.SetOutput(&logs)
		t.Cleanup(restoreLog)

		release, err := AcquireReplacementBusy(base, dest)
		require.NoError(t, err)
		token, err := afero.ReadFile(base, path)
		require.NoError(t, err)
		release()
		content, err := afero.ReadFile(base, path)
		require.NoError(t, err)
		require.Equal(t, token, content)
		require.Contains(t, logs.String(), nameErr.Error())
	})

	t.Run("scratch claims exhausted warns and keeps the marker", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, base.MkdirAll("/out/w34-exhaust", 0o755))
		dest := "/out/w34-exhaust/poster.jpg"
		path := ReplacementBusyPath(dest)
		fs, seen := newW34ScratchClaimCollideFs(base, replacementBusyReleaseClaimTries)

		var logs bytes.Buffer
		restoreLog := logging.SetOutput(&logs)
		t.Cleanup(restoreLog)

		release, err := AcquireReplacementBusy(fs, dest)
		require.NoError(t, err)
		token, err := afero.ReadFile(base, path)
		require.NoError(t, err)
		release()
		require.EqualValues(t, replacementBusyReleaseClaimTries, seen.Load(),
			"every draw collided — the loop is bounded")
		content, err := afero.ReadFile(base, path)
		require.NoError(t, err)
		require.Equal(t, token, content)
		require.Contains(t, logs.String(), "take-aside names exhausted")
	})

}

func setW34ReleaseBackoff(t *testing.T, backoff []time.Duration) {
	t.Helper()
	old := replacementBusyReleaseBackoff
	replacementBusyReleaseBackoff = backoff
	t.Cleanup(func() { replacementBusyReleaseBackoff = old })
}

func newW34RemoveWedgeFs(base afero.Fs, scratchErr error, allowAfter int32) (*hookFS, *atomic.Int32) {
	var terminal atomic.Value
	var attempts atomic.Int32
	return &hookFS{
		Fs: base,
		rename: func(oldname, newname string) error {
			err := base.Rename(oldname, newname)
			if err == nil && strings.Contains(newname, ".takeover-") && strings.Contains(newname, ".vac.") {
				if info, serr := base.Stat(newname); serr == nil && info.Size() > 0 {
					terminal.Store(newname)
				}
			}
			return err
		},
		remove: func(name string) error {
			if name != terminal.Load() {
				return base.Remove(name)
			}
			attempt := attempts.Add(1)
			if allowAfter >= 0 && attempt > allowAfter {
				return base.Remove(name)
			}
			return scratchErr
		},
	}, &attempts
}

func newW34ScratchClaimCollideFs(base afero.Fs, collideFirst int32) (*hookFS, *atomic.Int32) {
	var seen atomic.Int32
	return &hookFS{
		Fs: base,
		openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			if strings.Contains(name, ".takeover-") && flag&os.O_EXCL != 0 {
				if seen.Add(1) <= collideFirst {
					return nil, os.ErrExist
				}
			}
			return base.OpenFile(name, flag, perm)
		},
	}, &seen
}

type releaseStatusFile struct {
	afero.File
	writeN                      int
	writeErr, syncErr, closeErr error
	writes, syncs, closes       int
	offset                      int64
}

func (f *releaseStatusFile) Fd() uintptr { return f.File.(interface{ Fd() uintptr }).Fd() }
func (f *releaseStatusFile) WriteAt(p []byte, offset int64) (int, error) {
	f.writes++
	f.offset = offset
	if len(p) != 1 || p[0] != '1' {
		return 0, fmt.Errorf("unexpected release write %q", p)
	}
	if f.writeN == 0 {
		return 0, f.writeErr
	}
	n, err := f.File.WriteAt(p, offset)
	return n, errors.Join(err, f.writeErr)
}
func (f *releaseStatusFile) Sync() error  { f.syncs++; return errors.Join(f.File.Sync(), f.syncErr) }
func (f *releaseStatusFile) Close() error { f.closes++; return errors.Join(f.File.Close(), f.closeErr) }

type releaseStatusFS struct {
	afero.Fs
	file  *releaseStatusFile
	flags int
}

func (f *releaseStatusFS) OpenFile(path string, flag int, mode os.FileMode) (afero.File, error) {
	f.flags = flag
	handle, err := f.Fs.OpenFile(path, flag, mode)
	if err != nil {
		return nil, err
	}
	f.file.File = handle
	return f.file, nil
}

func TestReplacementBusyFixedReleaseStatusVisibility(t *testing.T) {
	fault := errors.New("owned release handle failure")
	cases := []struct {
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
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base := afero.NewOsFs()
			dest := filepath.Join(t.TempDir(), "poster.jpg")
			release, token, err := AcquireReplacementBusyEx(base, dest)
			require.NoError(t, err)
			t.Cleanup(release)
			require.True(t, strings.HasSuffix(token, replacementBusyLiveSuffix))
			marker := ReplacementBusyPath(dest)
			pin, err := base.Open(marker)
			require.NoError(t, err)
			info, statErr := pin.Stat()
			var device, inode uint64
			var strong bool
			if statErr == nil {
				device, inode, strong = streamedHandleIdentity(pin, info)
			}
			closeErr := pin.Close()
			require.NoError(t, statErr)
			require.NoError(t, closeErr)
			require.True(t, strong)
			claimed := newBoundInstallIdentity(info, device, inode, strong)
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
			require.Equal(t, os.O_RDWR, fs.flags, "never create/truncate/append or bypass adapter")
			require.Equal(t, 1, file.writes)
			require.Equal(t, 1, file.closes)
			require.Equal(t, tc.n, file.syncs, "sync even when a complete byte write also reports an error")
			require.Equal(t, int64(len(token)-1), file.offset)
			data, err := os.ReadFile(marker)
			require.NoError(t, err)
			expected := token
			if tc.visible {
				expected = token[:len(token)-1] + "1"
			}
			require.Equal(t, expected, string(data), "fixed status has no partial appended field")
			post, err := base.Open(marker)
			require.NoError(t, err)
			postInfo, postStatErr := post.Stat()
			postCloseErr := post.Close()
			require.NoError(t, postStatErr)
			require.NoError(t, postCloseErr)
			require.True(t, os.SameFile(info, postInfo), "status transition retains the owned object")
			if !tc.visible {
				_, _, err = AcquireReplacementBusyEx(base, dest)
				require.ErrorIs(t, err, ErrReplacementBusy, "unwritten status keeps owner live")
			} else {
				nextRelease, nextToken, err := AcquireReplacementBusyEx(base, dest)
				require.NoError(t, err, "visible release is reclaimable even after durability/close errors")
				t.Cleanup(nextRelease)
				release()
				data, err = os.ReadFile(marker)
				require.NoError(t, err)
				require.Equal(t, nextToken, string(data))
				nextRelease()
				require.NoFileExists(t, marker)
			}
		})
	}
}

func TestReplacementBusyFixedReleaseRefusesUnownedOrLegacyStatus(t *testing.T) {
	for _, kind := range []string{"copied_token_new_inode", "changed_token", "weak_identity", "legacy_token"} {
		t.Run(kind, func(t *testing.T) {
			base := afero.NewOsFs()
			dest := filepath.Join(t.TempDir(), "poster.jpg")
			release, token, err := AcquireReplacementBusyEx(base, dest)
			require.NoError(t, err)
			t.Cleanup(release)
			marker := ReplacementBusyPath(dest)
			pin, err := base.Open(marker)
			require.NoError(t, err)
			info, statErr := pin.Stat()
			var device, inode uint64
			var strong bool
			if statErr == nil {
				device, inode, strong = streamedHandleIdentity(pin, info)
			}
			closeErr := pin.Close()
			require.NoError(t, statErr)
			require.NoError(t, closeErr)
			require.True(t, strong)
			claimed := newBoundInstallIdentity(info, device, inode, strong)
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
			fs := &releaseStatusFS{Fs: base, file: file}
			visible, err := markReplacementBusyReleased(fs, marker, token, claimed)
			require.Error(t, err)
			require.False(t, visible)
			require.Zero(t, file.writes)
			require.Zero(t, file.syncs)
			if file.File != nil {
				require.Equal(t, 1, file.closes)
			}
			data, err := os.ReadFile(marker)
			require.NoError(t, err)
			require.Equal(t, expected, string(data))
			if kind == "copied_token_new_inode" {
				original, err := os.ReadFile(marker + ".original")
				require.NoError(t, err)
				require.Equal(t, token, string(original))
			}
		})
	}
}

type releaseRefusalFile struct {
	*releaseStatusFile
	statCalls      int
	failStat       int
	fault          error
	readFailure    bool
	closeResult    error
	readBytes      int
	tokenBytes     int
	afterTokenRead func() error
}

func (f *releaseRefusalFile) Stat() (os.FileInfo, error) {
	f.statCalls++
	if f.statCalls == f.failStat {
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
		change := f.afterTokenRead
		f.afterTokenRead = nil
		if changeErr := change(); changeErr != nil {
			return n, changeErr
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
	opens          int
	flags          int
}

func (f *releaseRefusalFS) OpenFile(path string, flags int, mode os.FileMode) (afero.File, error) {
	f.opens++
	f.flags = flags
	if f.openErr != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: f.openErr}
	}
	file, err := f.Fs.OpenFile(path, flags, mode)
	if err != nil {
		return nil, err
	}
	f.file.File = file
	f.openSeekOffset, f.openSeekErr = file.Seek(0, io.SeekCurrent)
	return f.file, nil
}

func TestReplacementBusyFixedReleaseRefusalPreservesOwnership(t *testing.T) {
	for _, kind := range []string{"nil_identity", "open_failure", "initial_stat_failure", "read_failure", "recheck_stat_failure", "metadata_changed_after_read"} {
		t.Run(kind, func(t *testing.T) {
			base := afero.NewOsFs()
			dir := t.TempDir()
			dest := filepath.Join(dir, "poster.jpg")
			foreign := filepath.Join(dir, "foreign.marker")
			require.NoError(t, os.WriteFile(foreign, []byte("foreign sentinel"), 0600))
			foreignPin, err := os.Open(foreign)
			require.NoError(t, err)
			foreignInfo, foreignStatErr := foreignPin.Stat()
			foreignCloseErr := foreignPin.Close()
			require.NoError(t, foreignStatErr)
			require.NoError(t, foreignCloseErr)
			release, token, err := AcquireReplacementBusyEx(base, dest)
			require.NoError(t, err)
			t.Cleanup(release)
			marker := ReplacementBusyPath(dest)
			pin, err := base.Open(marker)
			require.NoError(t, err)
			info, statErr := pin.Stat()
			var device, inode uint64
			var strong bool
			if statErr == nil {
				device, inode, strong = streamedHandleIdentity(pin, info)
			}
			closeErr := pin.Close()
			require.NoError(t, statErr)
			require.NoError(t, closeErr)
			require.True(t, strong)
			claimed := newBoundInstallIdentity(info, device, inode, strong)
			argument := claimed
			fault := errors.New("fixture release I/O failure")
			file := &releaseRefusalFile{
				releaseStatusFile: &releaseStatusFile{writeN: 1},
				fault:             fault, tokenBytes: len(token),
			}
			fs := &releaseRefusalFS{Fs: base, file: file}
			want := ""
			switch kind {
			case "nil_identity":
				argument = nil
				want = "requires creation identity"
			case "open_failure":
				fs.openErr = fault
				want = "open owned busy marker for release"
			case "initial_stat_failure":
				file.failStat = 1
				want = "stat owned busy marker for release"
			case "read_failure":
				file.readFailure = true
				want = "read owned busy marker for release"
			case "recheck_stat_failure":
				file.failStat = 2
				want = "recheck owned busy marker for release"
			case "metadata_changed_after_read":
				file.afterTokenRead = func() error {
					return base.Chtimes(marker, info.ModTime(), info.ModTime().Add(2*time.Second))
				}
				want = "recheck owned busy marker identity for release"
			}
			visible, err := markReplacementBusyReleased(fs, marker, token, argument)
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
				require.Equal(t, os.O_RDWR, fs.flags, "no create/truncate/append")
			}
			if kind == "nil_identity" || kind == "open_failure" {
				require.Zero(t, file.closes)
				require.Nil(t, file.File)
			} else {
				require.Equal(t, 1, file.closes)
				require.NoError(t, file.closeResult)
				require.NoError(t, fs.openSeekErr, "open descriptor must pass the same probe")
				require.Zero(t, fs.openSeekOffset)
				_, closedErr := file.File.Seek(0, io.SeekCurrent)
				require.ErrorIs(t, closedErr, os.ErrClosed, "actual descriptor closed")
			}
			if kind == "read_failure" {
				require.Positive(t, file.readBytes, "data returned with an error must not authorize release")
				require.LessOrEqual(t, file.readBytes, len(token))
			}
			wantStats := map[string]int{
				"nil_identity": 0, "open_failure": 0,
				"initial_stat_failure": 1, "read_failure": 1,
				"recheck_stat_failure": 2, "metadata_changed_after_read": 2,
			}
			require.Equal(t, wantStats[kind], file.statCalls)
			if kind == "recheck_stat_failure" || kind == "metadata_changed_after_read" {
				require.Equal(t, len(token), file.readBytes)
				require.Equal(t, 2, file.statCalls)
			}
			data, err := os.ReadFile(marker)
			require.NoError(t, err)
			require.Equal(t, token, string(data), "release bit remains zero")
			post, err := base.Open(marker)
			require.NoError(t, err)
			postInfo, postStatErr := post.Stat()
			postCloseErr := post.Close()
			require.NoError(t, postStatErr)
			require.NoError(t, postCloseErr)
			require.True(t, os.SameFile(info, postInfo))
			require.Equal(t, info.Size(), postInfo.Size())
			require.Equal(t, info.Mode(), postInfo.Mode())
			if kind == "metadata_changed_after_read" {
				require.True(t, postInfo.ModTime().Equal(info.ModTime().Add(2*time.Second)))
			} else {
				require.True(t, postInfo.ModTime().Equal(info.ModTime()))
			}
			data, err = os.ReadFile(foreign)
			require.NoError(t, err)
			require.Equal(t, "foreign sentinel", string(data))
			foreignAfter, err := os.Stat(foreign)
			require.NoError(t, err)
			require.True(t, os.SameFile(foreignInfo, foreignAfter))
			require.True(t, foreignInfo.ModTime().Equal(foreignAfter.ModTime()))
			blockedRelease, _, err := AcquireReplacementBusyEx(base, dest)
			if blockedRelease != nil {
				t.Cleanup(blockedRelease)
			}
			require.ErrorIs(t, err, ErrReplacementBusy, "refusal never releases the live owner")

			retryFile := &releaseStatusFile{writeN: 1}
			retryFS := &releaseStatusFS{Fs: base, file: retryFile}
			visible, err = markReplacementBusyReleased(retryFS, marker, token, claimed)
			require.NoError(t, err)
			require.True(t, visible)
			require.Equal(t, 1, retryFile.writes)
			require.Equal(t, 1, retryFile.syncs)
			require.Equal(t, 1, retryFile.closes)
			data, err = os.ReadFile(marker)
			require.NoError(t, err)
			require.Equal(t, token[:len(token)-1]+"1", string(data))
			nextRelease, nextToken, err := AcquireReplacementBusyEx(base, dest)
			require.NoError(t, err)
			t.Cleanup(nextRelease)
			release()
			data, err = os.ReadFile(marker)
			require.NoError(t, err)
			require.Equal(t, nextToken, string(data))
			data, err = os.ReadFile(foreign)
			require.NoError(t, err)
			require.Equal(t, "foreign sentinel", string(data))
			nextRelease()
			require.NoFileExists(t, marker)
		})
	}
}

type busyRetryFaultFS struct {
	afero.Fs
	marker        string
	kind          string
	failures      int
	beforeScratch func() error
}

func (f *busyRetryFaultFS) fail(path, kind string) bool {
	if f.kind == kind && filepath.Clean(path) == f.marker && f.failures > 0 {
		f.failures--
		return true
	}
	return false
}
func (f *busyRetryFaultFS) Open(path string) (afero.File, error) {
	if f.fail(path, "read") {
		return nil, os.ErrPermission
	}
	return f.Fs.Open(path)
}
func (f *busyRetryFaultFS) OpenFile(path string, flag int, mode os.FileMode) (afero.File, error) {
	if f.beforeScratch != nil && strings.HasPrefix(filepath.Clean(path), f.marker+".takeover-") {
		hook := f.beforeScratch
		f.beforeScratch = nil
		if err := hook(); err != nil {
			return nil, err
		}
	}
	if f.kind == "reserve" && strings.HasPrefix(filepath.Clean(path), f.marker+".takeover-") && f.failures > 0 {
		f.failures--
		return nil, os.ErrPermission
	}
	return f.Fs.OpenFile(path, flag, mode)
}
func (f *busyRetryFaultFS) LstatIfPossible(path string) (os.FileInfo, bool, error) {
	return f.Fs.(afero.Lstater).LstatIfPossible(path)
}

func TestReplacementBusyReleaseRetriesTransientFailures(t *testing.T) {
	for _, kind := range []string{"read", "reserve"} {
		t.Run(kind, func(t *testing.T) {
			base := afero.NewOsFs()
			dst := filepath.Join(t.TempDir(), "fanart.jpg")
			fs := &busyRetryFaultFS{Fs: base, marker: ReplacementBusyPath(dst), kind: kind}
			release, err := AcquireReplacementBusy(fs, dst)
			require.NoError(t, err)
			fs.failures = 1
			release()
			_, err = base.Stat(fs.marker)
			require.NoError(t, err)
			var group sync.WaitGroup
			for i := 0; i < 4; i++ {
				group.Add(1)
				go func() { defer group.Done(); release() }()
			}
			group.Wait()
			_, err = base.Stat(fs.marker)
			require.True(t, os.IsNotExist(err))
			release()
		})
	}
}

func TestReplacementBusyReleaseRequiresCreationIdentity(t *testing.T) {
	base := afero.NewMemMapFs()
	marker, token := filepath.FromSlash("/fanart.jpg.dlbusy"), "unbound-token"
	require.NoError(t, afero.WriteFile(base, marker, []byte(token), 0o600))
	require.False(t, releaseReplacementBusy(base, marker, token, nil))
	content, err := afero.ReadFile(base, marker)
	require.NoError(t, err)
	require.Equal(t, token, string(content))
}
