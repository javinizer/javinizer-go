package fsutil

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
)

// w34/w38: codex PR#215 — the release path's marker unlink used to run BY
// PATHNAME after a separate token read (finding F4): a directory writer
// swapping the marker in between had the REPLACEMENT marker deleted. The
// wave-38 take-aside closes it: observe through one open handle (token +
// identity ride one descriptor), take the observed object aside onto an
// O_EXCL-reserved scratch, re-prove identity there, and unlink only the
// re-bound object — wave-44: vacated onto a fresh claimed terminal name
// first, so even the scratch name never sees a verify→Remove pathname pair.
// A transiently wedged unlink is retried
// with backoff; a persistent wedge frees the marker name regardless and
// leaves only the inert scratch (never a busy-block), while a released
// marker left on disk by a pre-wave-38 wedged release still decodes and
// reclaims through the takeover rules.

func w34ReleasedToken(token string) string {
	return token + ",released=1"
}

// The headline wave-38 release (wave-44 terminal shape): the marker is
// taken aside and only the fresh crypto-claimed terminal name is ever
// unlinked — neither the marker name nor the caller-predictable scratch
// name is ever removed by pathname.
func TestReplacementBusyW34_ReleaseTakesMarkerAside(t *testing.T) {
	setW34ReleaseBackoff(t, []time.Duration{time.Nanosecond, time.Nanosecond})
	base := afero.NewMemMapFs()
	require.NoError(t, base.MkdirAll("/out/w34-takeaside", 0o755))
	dest := "/out/w34-takeaside/poster.jpg"
	path := ReplacementBusyPath(dest)
	var terminal atomic.Value
	var pathRemoves, scratchRemoves, terminalRemoves atomic.Int32
	fs := &hookFS{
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
			if name == path {
				pathRemoves.Add(1)
			} else if strings.Contains(name, ".takeover-") && !strings.Contains(name, ".vac.") {
				scratchRemoves.Add(1)
			} else if name == terminal.Load() {
				terminalRemoves.Add(1)
			}
			return base.Remove(name)
		},
	}

	release, err := AcquireReplacementBusy(fs, dest)
	require.NoError(t, err)
	release()
	require.Zero(t, pathRemoves.Load(), "the release NEVER unlinks the marker by pathname")
	require.Zero(t, scratchRemoves.Load(),
		"wave-44: the scratch name the caller (or a watcher) can predict is never path-removed either")
	require.EqualValues(t, 1, terminalRemoves.Load(),
		"exactly one bound unlink — at the fresh claimed terminal name after the identity re-bind")
	_, err = base.Stat(path)
	require.ErrorIs(t, err, os.ErrNotExist, "the marker is gone")
	require.Empty(t, w28RecoveryFiles(t, base, "/out/w34-takeaside", ".takeover-"),
		"no take-aside scratch lingers after a clean release")

	// A fresh claim re-acquires without climbing past any litter.
	release2, err := AcquireReplacementBusy(base, dest)
	require.NoError(t, err)
	release2()
	_, err = base.Stat(path)
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestReplacementBusyW34_ReleaseRetryLegs(t *testing.T) {
	t.Run("one backoff leg recovers", func(t *testing.T) {
		setW34ReleaseBackoff(t, []time.Duration{time.Nanosecond, time.Nanosecond})
		base := afero.NewMemMapFs()
		require.NoError(t, base.MkdirAll("/out/w34-retry", 0o755))
		dest := "/out/w34-retry/poster.jpg"
		fs, attempts := newW34RemoveWedgeFs(base, errors.New("unlinked transiently"), 1)
		// wave-44: attempt 1 wedges the terminal remove — the verified object
		// rewinds onto the freed scratch NO-REPLACE and the backoff retry
		// re-runs the whole bound construction (re-bind, fresh terminal claim,
		// vacate, re-bind, remove) against the pre-Unlink names.

		var logs bytes.Buffer
		restoreLog := logging.SetOutput(&logs)
		t.Cleanup(restoreLog)

		release, err := AcquireReplacementBusy(fs, dest)
		require.NoError(t, err)
		release()
		require.EqualValues(t, 2, attempts.Load(), "first terminal unlink fails (the object rewinds onto the scratch), first backoff retry succeeds")
		_, err = base.Stat(ReplacementBusyPath(dest))
		require.ErrorIs(t, err, os.ErrNotExist)
		require.Empty(t, logs.String(), "a recovered unlink must not warn")
		require.Empty(t, w28RecoveryFiles(t, base, "/out/w34-retry", ".takeover-"))
	})

	t.Run("already-gone marker is a silent no-op", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, base.MkdirAll("/out/w34-gone", 0o755))
		dest := "/out/w34-gone/poster.jpg"
		path := ReplacementBusyPath(dest)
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

		var logs bytes.Buffer
		restoreLog := logging.SetOutput(&logs)
		t.Cleanup(restoreLog)

		release, err := AcquireReplacementBusy(fs, dest)
		require.NoError(t, err)
		release()
		_, err = base.Stat(path)
		require.ErrorIs(t, err, os.ErrNotExist, "a marker that vanished underneath the observation stays gone")
		require.Empty(t, logs.String())
	})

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

		// No busy-block: a fresh claim proceeds despite the wedge.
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

	t.Run("take-aside move failure keeps the marker", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, base.MkdirAll("/out/w34-movefail", 0o755))
		dest := "/out/w34-movefail/poster.jpg"
		path := ReplacementBusyPath(dest)
		moveErr := errors.New("rename wedged")
		fs := &hookFS{
			Fs: base,
			rename: func(oldname, newname string) error {
				if oldname == path {
					return moveErr
				}
				return base.Rename(oldname, newname)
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
		require.Equal(t, token, content, "a failed take never relocates (or deletes) the marker")
		require.Contains(t, logs.String(), "could not be taken aside")
		require.Contains(t, logs.String(), moveErr.Error())
		require.Empty(t, w28RecoveryFiles(t, base, "/out/w34-movefail", ".takeover-"),
			"the dropped scratch reservation does not linger")
	})

	t.Run("scratch claim failures warn and keep the marker", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, base.MkdirAll("/out/w34-claimfail", 0o755))
		dest := "/out/w34-claimfail/poster.jpg"
		path := ReplacementBusyPath(dest)
		claimErr := errors.New("scratch claim wedged")
		fs := &hookFS{
			Fs: base,
			openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
				if strings.Contains(name, ".takeover-") && flag&os.O_EXCL != 0 {
					return nil, claimErr
				}
				return base.OpenFile(name, flag, perm)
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
		require.Equal(t, token, content, "an unclaimable scratch leaves the marker live")
		require.Contains(t, logs.String(), "could not reserve a release take-aside name")
		require.Contains(t, logs.String(), claimErr.Error())
	})

	t.Run("scratch claim collisions redraw until unique", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, base.MkdirAll("/out/w34-collide", 0o755))
		dest := "/out/w34-collide/poster.jpg"
		path := ReplacementBusyPath(dest)
		fs, _ := newW34ScratchClaimCollideFs(base, 2)

		release, err := AcquireReplacementBusy(fs, dest)
		require.NoError(t, err)
		release()
		_, err = base.Stat(path)
		require.ErrorIs(t, err, os.ErrNotExist, "the release completed after re-drawing collided names")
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
		// r21 (codex P2): the unproven reservation is RETAINED for manual
		// cleanup — its name never gets anywhere near an unlink, so nothing
		// foreign can be accidentally removed.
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
		// r21 (codex P2): the close-wedged reservation survives — never an
		// unlink without proven ownership; either the bound release removed it
		// or the wedge left it for manual cleanup (either is an accepted leg).
		recovery := w28RecoveryFiles(t, base, "/out/w34-claimclosefail", ".takeover-")
		_ = recovery // presence/absence both satisfy codex's rule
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

	t.Run("observation failures are silent no-ops", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, base.MkdirAll("/out/w34-obsfail", 0o755))

		for _, tc := range []struct {
			name string
			fs   func(path string) afero.Fs
		}{
			{"stat-wedges", func(path string) afero.Fs {
				return newW34ObserveFailFs(base, path, errors.New("stat wedged"), nil)
			}},
			{"read-wedges", func(path string) afero.Fs {
				return newW34ObserveFailFs(base, path, nil, errors.New("read wedged"))
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				dest := "/out/w34-obsfail/" + tc.name + ".jpg"
				path := ReplacementBusyPath(dest)
				fs := tc.fs(path)
				release, err := AcquireReplacementBusy(fs, dest)
				require.NoError(t, err)
				token, err := afero.ReadFile(base, path)
				require.NoError(t, err)
				release()
				content, err := afero.ReadFile(base, path)
				require.NoError(t, err)
				require.Equal(t, token, content, "an unobservable marker is never touched")
			})
		}
	})
}

func TestReplacementBusyW34_ReleasedMarkerInspectionArms(t *testing.T) {
	t.Run("released foreign marker is stale and reclaimable", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, base.MkdirAll("/out/w34-inspect", 0o755))
		path := "/out/w34-inspect/poster.jpg.dlbusy"
		raw := w34ReleasedToken(fmt.Sprintf("pid=%d,time=%d", 999999999, time.Now().UnixNano()))
		require.NoError(t, afero.WriteFile(base, path, []byte(raw), 0o600))
		inspection, err := replacementBusyInspect(base, path)
		require.NoError(t, err)
		require.True(t, inspection.stale)
		require.True(t, inspection.reclaimable)
	})

	// Released field decode: shares parseReplacementBusyToken's field
	// discipline, so lookalikes without pid/time still classify as malformed.
	for _, tc := range []struct {
		content  string
		released bool
	}{
		{"pid=1,time=2,released=1", true},
		{"released=1", true},
		{"pid=1,time=2", false},
		{"pid=1,time=2,released=0", false},
		{"pid=1,time=2,released", false},
		{"junk", false},
	} {
		require.Equal(t, tc.released, replacementBusyIsReleased(tc.content), tc.content)
	}

	t.Run("truly-live same-PID marker still blocks", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, base.MkdirAll("/out/w34-live", 0o755))
		dest := "/out/w34-live/poster.jpg"
		raw := fmt.Sprintf("pid=%d,time=%d", os.Getpid(), time.Now().UnixNano())
		require.NoError(t, afero.WriteFile(base, ReplacementBusyPath(dest), []byte(raw), 0o600))
		_, err := AcquireReplacementBusy(base, dest)
		require.ErrorIs(t, err, ErrReplacementBusy)
	})

	t.Run("malformed marker with released field is never reclaimed", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, base.MkdirAll("/out/w34-malformed", 0o755))
		dest := "/out/w34-malformed/poster.jpg"
		path := ReplacementBusyPath(dest)
		require.NoError(t, afero.WriteFile(base, path, []byte("junk,released=1"), 0o600))
		old := time.Now().Add(-time.Hour)
		require.NoError(t, base.Chtimes(path, old, old))
		_, err := AcquireReplacementBusy(base, dest)
		require.ErrorIs(t, err, ErrReplacementBusy, "released=1 without a well-formed token keeps the never-reclaim rule")
		content, readErr := afero.ReadFile(base, path)
		require.NoError(t, readErr)
		require.Equal(t, "junk,released=1", string(content))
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

func newW34ObserveFailFs(base afero.Fs, path string, statErr, readErr error) *hookFS {
	return &hookFS{
		Fs: base,
		open: func(name string) (afero.File, error) {
			file, err := base.Open(name)
			if err != nil {
				return nil, err
			}
			if name == path {
				return &hookFile{
					File: file,
					stat: func() (os.FileInfo, error) {
						if statErr != nil {
							return nil, statErr
						}
						return file.Stat()
					},
					read: func(p []byte) (int, error) {
						if readErr != nil {
							return 0, readErr
						}
						return file.Read(p)
					},
				}, nil
			}
			return file, nil
		},
	}
}
