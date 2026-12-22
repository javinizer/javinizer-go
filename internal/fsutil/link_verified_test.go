package fsutil

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type syslessInfo struct{ os.FileInfo }

func (syslessInfo) Sys() any { return nil }

func faithfulLink(t *testing.T, fs afero.Fs, src, dst string) error {
	t.Helper()
	info, err := fs.Stat(src)
	require.NoError(t, err)
	data, err := afero.ReadFile(fs, src)
	require.NoError(t, err)
	require.NoError(t, afero.WriteFile(fs, dst, data, 0o644))
	require.NoError(t, fs.Chtimes(dst, info.ModTime(), info.ModTime()))
	return nil
}

func linkFixture(t *testing.T) (afero.Fs, string, string) {
	t.Helper()
	fs, src, dst, _ := verifyFixture(t)
	require.NoError(t, fs.MkdirAll(filepath.Dir(dst), 0o755))
	return fs, src, dst
}

func TestLinkFileNoReplaceVerifiedNilProofKeepsLegacyShape(t *testing.T) {
	fs, src, dst := linkFixture(t)
	var got struct{ old, new string }
	_, err := LinkFileNoReplaceVerifiedInstall(fs, src, dst, func(oldname, newname string) error {
		got.old, got.new = oldname, newname
		return nil
	}, nil)
	require.NoError(t, err)
	assert.Equal(t, src, got.old)
	assert.Equal(t, dst, got.new)
	exists, _ := afero.Exists(fs, dst)
	assert.False(t, exists, "the unbound leg never post-proves — the verb's answer stands")
}

func TestLinkFileNoReplaceVerifiedDestinationCollision(t *testing.T) {
	fs, src, dst := linkFixture(t)
	require.NoError(t, afero.WriteFile(fs, dst, []byte("foreign occupant"), 0o644))
	proof, _ := verifyProofOf(t, fs, src)
	called := false
	_, err := LinkFileNoReplaceVerifiedInstall(fs, src, dst, func(_, _ string) error {
		called = true
		return nil
	}, proof)
	require.ErrorIs(t, err, ErrPublishCollision)
	assert.True(t, PublishRefusal(err))
	assert.False(t, called)
	got, _ := afero.ReadFile(fs, dst)
	assert.Equal(t, "foreign occupant", string(got), "the occupied entry is never touched")
}

func TestLinkFileNoReplaceVerifiedMkdirFailure(t *testing.T) {
	base, src, dst, _ := verifyFixture(t)
	fs := &verifyHookFS{Fs: base, mkdirAll: func(string, os.FileMode) error {
		return errors.New("mkdir denied")
	}}
	proof, _ := verifyProofOf(t, base, src)
	_, err := LinkFileNoReplaceVerifiedInstall(fs, src, dst, func(_, _ string) error { return nil }, proof)
	require.ErrorContains(t, err, "verified link: create destination directory")
}

func TestLinkFileNoReplaceVerifiedSourceOpenFault(t *testing.T) {
	base, src, dst := linkFixture(t)
	fs := &verifyHookFS{Fs: base, open: func(string) (afero.File, error) {
		return nil, errors.New("open denied")
	}}
	proof, _ := verifyProofOf(t, base, src)
	called := false
	_, err := LinkFileNoReplaceVerifiedInstall(fs, src, dst, func(_, _ string) error {
		called = true
		return nil
	}, proof)
	require.ErrorContains(t, err, "verified link: open source")
	assert.False(t, called, "no link without a proven source")
}

func TestLinkFileNoReplaceVerifiedHandleStatFault(t *testing.T) {
	base, src, dst := linkFixture(t)
	fs := &verifyHookFS{Fs: base, open: func(name string) (afero.File, error) {
		file, err := base.Open(name)
		if err != nil {
			return nil, err
		}
		return &hookFile{
			File: file,
			stat: func() (os.FileInfo, error) { return nil, errors.New("describe denied") },
		}, nil
	}}
	proof, _ := verifyProofOf(t, base, src)
	called := false
	_, err := LinkFileNoReplaceVerifiedInstall(fs, src, dst, func(_, _ string) error {
		called = true
		return nil
	}, proof)
	require.ErrorContains(t, err, "verified link: inspect the open source handle")
	assert.False(t, called)
}

func TestLinkFileNoReplaceVerifiedRefusesSwappedSourceBeforeLink(t *testing.T) {
	base, src, dst := linkFixture(t)
	proof, _ := verifyProofOf(t, base, src)
	renameSwap(t, base, src, filepath.Join(filepath.Dir(src), "aside.bin"), []byte("replacement video — different size"))
	fs := &verifyHookFS{Fs: base}
	called := false
	_, err := LinkFileNoReplaceVerifiedInstall(fs, src, dst, func(_, _ string) error {
		called = true
		return nil
	}, proof)
	require.ErrorIs(t, err, ErrTakeAsideForeign)
	assert.False(t, PublishRefusal(err), "a pre-publish admission refusal never classifies as a publish refusal")
	assert.False(t, PublishCompleted(err), "nothing reached the destination")
	assert.False(t, called, "the link verb must never run for an unadmitted source")
	exists, _ := afero.Exists(base, dst)
	assert.False(t, exists)
	got, _ := afero.ReadFile(base, src)
	assert.Equal(t, "replacement video — different size", string(got), "the foreign replacement is never consumed or displaced")
}

func TestLinkFileNoReplaceVerifiedLinkErrorPassthrough(t *testing.T) {
	fs, src, dst := linkFixture(t)
	proof, _ := verifyProofOf(t, fs, src)
	_, err := LinkFileNoReplaceVerifiedInstall(fs, src, dst, func(_, _ string) error { return syscall.EXDEV }, proof)
	require.ErrorIs(t, err, syscall.EXDEV)
	assert.False(t, PublishRefusal(err) || PublishCompleted(err))
}

func TestLinkFileNoReplaceVerifiedInstalledEntryVanished(t *testing.T) {
	fs, src, dst := linkFixture(t)
	proof, _ := verifyProofOf(t, fs, src)
	_, err := LinkFileNoReplaceVerifiedInstall(fs, src, dst, func(_, _ string) error { return nil }, proof)
	require.ErrorContains(t, err, "vanished before its identity proof")
	assert.False(t, PublishCompleted(err), "nothing provably stands at the destination")
	assert.False(t, errors.Is(err, ErrTakeAsideForeign), "no foreign object was ever installed")
	assert.False(t, PublishSuccessorUnproven(err), "nothing stands — there is no successor to classify")
	got, _ := afero.ReadFile(fs, src)
	assert.Equal(t, "admitted video bytes", string(got), "the source is never consumed by a link install")
}

func TestLinkFileNoReplaceVerifiedIndeterminateReproofKeepsCompleted(t *testing.T) {
	base, src, dst := linkFixture(t)
	proof, _ := verifyProofOf(t, base, src)
	linked := false
	fs := &verifyHookFS{Fs: base}
	fs.lstat = func(name string) (os.FileInfo, bool, error) {
		if linked && filepath.Clean(name) == filepath.Clean(dst) {
			return nil, false, errors.New("lookup wedged")
		}
		if l, ok := base.(afero.Lstater); ok {
			return l.LstatIfPossible(name)
		}
		info, err := base.Stat(name)
		return info, false, err
	}
	_, err := LinkFileNoReplaceVerifiedInstall(fs, src, dst, func(_, _ string) error {
		require.NoError(t, faithfulLink(t, base, src, dst))
		linked = true
		return nil
	}, proof)
	require.ErrorIs(t, err, ErrPublishCompleted)
	assert.False(t, errors.Is(err, ErrTakeAsideForeign))
	assert.False(t, PublishSuccessorUnproven(err), "an indeterminate re-proof proves no affirmative divergence — doubt class only, the observe/rollback classification is unchanged")
	exists, _ := afero.Exists(base, dst)
	assert.True(t, exists, "an unproven entry is never unlinked by pathname")
}

func TestLinkFileNoReplaceVerifiedPostLinkSwapRetainedUnproven(t *testing.T) {
	fs, src, dst := linkFixture(t)
	proof, _ := verifyProofOf(t, fs, src)
	_, err := LinkFileNoReplaceVerifiedInstall(fs, src, dst, func(_, _ string) error {
		return afero.WriteFile(fs, dst, []byte("foreign replacement — a different size"), 0o644)
	}, proof)
	require.ErrorIs(t, err, ErrTakeAsideForeign)
	require.ErrorIs(t, err, ErrPublishCompleted, "the rejected entry may stand at the destination — the doubt class stays observable")
	require.ErrorIs(t, err, ErrPublishSuccessorUnproven, "the divergent occupant is explicitly unproven — the caller retains it, never adopts it as installed output (codex P1, PRRT_kwDORn9KaM6nsX9a)")
	got, readErr := afero.ReadFile(fs, dst)
	require.NoError(t, readErr, "the unproven entry is retained byte-intact — never an unlink authenticated against its own current identity")
	assert.Equal(t, "foreign replacement — a different size", string(got))
	got, _ = afero.ReadFile(fs, src)
	assert.Equal(t, "admitted video bytes", string(got))
	assertNoBoundResidue(t, fs, filepath.Dir(dst))
}

func TestLinkFileNoReplaceVerifiedWedgedBoundUnlinkKeepsRejectedInstall(t *testing.T) {
	base := afero.NewOsFs()
	root := t.TempDir()
	src := filepath.Join(root, "in", "movie.mp4")
	dst := filepath.Join(root, "lib", "movie.mp4")
	require.NoError(t, base.MkdirAll(filepath.Dir(src), 0o755))
	require.NoError(t, base.MkdirAll(filepath.Dir(dst), 0o755))
	require.NoError(t, afero.WriteFile(base, src, []byte("admitted video bytes"), 0o644))
	info, err := base.Stat(src)
	require.NoError(t, err)
	if _, _, strong := BoundObjectIdentity(base, src, info); !strong {
		t.Skip("this target exposes no kernel identity — the weak-probe leg has nothing to refuse")
	}
	admission, _ := verifyProofOf(t, base, src)
	proof := func(path string, info os.FileInfo) error {
		if path == dst {
			return errors.New("post-link admission rejected")
		}
		return admission(path, info)
	}
	fs := &verifyHookFS{Fs: base}
	fs.openFile = func(name string, flag int, perm os.FileMode) (afero.File, error) {
		if flag&os.O_EXCL != 0 && strings.Contains(name, ".vac.") {
			return nil, errors.New("terminal claim denied")
		}
		return base.OpenFile(name, flag, perm)
	}
	_, err = LinkFileNoReplaceVerifiedInstall(fs, src, dst, os.Link, proof)
	require.ErrorIs(t, err, ErrTakeAsideForeign)
	require.ErrorIs(t, err, ErrPublishCompleted, "the wedged bound-unlink leaves the rejected install standing — the caller's rollback reaps it")
	require.NotErrorIs(t, err, ErrPublishSuccessorUnproven, "the entry still provably aliases the admitted object: a PROVEN install is adopted for rollback reaping — never classified as an unproven successor")
	require.ErrorContains(t, err, "could not be bound-unlinked")
	srcInfo, sErr := os.Stat(src)
	require.NoError(t, sErr)
	dstInfo, dErr := os.Stat(dst)
	require.NoError(t, dErr, "the rejected install stays recoverable at the destination")
	assert.True(t, os.SameFile(srcInfo, dstInfo), "the retained entry still provably aliases the admitted object")
	got, _ := afero.ReadFile(base, dst)
	assert.Equal(t, "admitted video bytes", string(got))
	assertNoBoundResidue(t, base, root)
}

func TestLinkFileNoReplaceVerifiedOsFsMidWindowSwapRetainedUnproven(t *testing.T) {
	fs := afero.NewOsFs()
	root := t.TempDir()
	src := filepath.Join(root, "in", "movie.mp4")
	dst := filepath.Join(root, "lib", "movie.mp4")
	aside := filepath.Join(root, "in", "swapped-aside.bin")
	require.NoError(t, fs.MkdirAll(filepath.Dir(src), 0o755))
	require.NoError(t, fs.MkdirAll(filepath.Dir(dst), 0o755))
	require.NoError(t, afero.WriteFile(fs, src, []byte("admitted video bytes"), 0o644))
	proof, _ := verifyProofOf(t, fs, src)
	swapped := false
	_, err := LinkFileNoReplaceVerifiedInstall(fs, src, dst, func(oldname, newname string) error {
		swapped = true
		require.NoError(t, fs.Rename(src, aside))
		require.NoError(t, afero.WriteFile(fs, src, []byte("replacement video — different bytes"), 0o644))
		return os.Link(oldname, newname)
	}, proof)
	require.True(t, swapped, "the swap actually landed inside the open→link window")
	require.ErrorIs(t, err, ErrTakeAsideForeign)
	require.ErrorIs(t, err, ErrPublishCompleted, "the retained entry stays caller-visible for the rollback machinery")
	require.ErrorIs(t, err, ErrPublishSuccessorUnproven, "the divergent occupant is explicitly unproven — retained, never adopted")
	got, readErr := afero.ReadFile(fs, dst)
	require.NoError(t, readErr, "an entry diverging from the link operation's identity is never unlinked")
	assert.Equal(t, "replacement video — different bytes", string(got), "the entry stands as the swap's own bytes, retained byte-intact")
	got, _ = afero.ReadFile(fs, src)
	assert.Equal(t, "replacement video — different bytes", string(got), "the replacement stays byte-intact at the source name")
	got, _ = afero.ReadFile(fs, aside)
	assert.Equal(t, "admitted video bytes", string(got), "the admitted object was never consumed")
	assertNoBoundResidue(t, fs, root)
}

func TestRejectedNativeHardLinkUnlinksOnlyAdmittedObject(t *testing.T) {
	fs := afero.NewOsFs()
	root := t.TempDir()
	src, dst := filepath.Join(root, "source.mp4"), filepath.Join(root, "installed.mp4")
	require.NoError(t, afero.WriteFile(fs, src, []byte("owned bytes"), 0o600))
	file, err := fs.Open(src)
	require.NoError(t, err)
	info, err := file.Stat()
	require.NoError(t, err)
	dev, ino, strong := streamedHandleIdentity(file, info)
	require.True(t, strong)
	require.NoError(t, file.Close())
	admission := VerifiedSourceProofFromBoundInstallIdentity(fs, newBoundInstallIdentity(info, dev, ino, strong))
	proof := func(path string, info os.FileInfo) error {
		if path == dst {
			return errors.New("post-link admission rejected")
		}
		return admission(path, info)
	}
	installed, err := LinkFileNoReplaceVerifiedInstall(fs, src, dst, os.Link, proof)
	require.ErrorIs(t, err, ErrTakeAsideForeign)
	require.NotErrorIs(t, err, ErrPublishCompleted)
	require.NotErrorIs(t, err, ErrPublishSuccessorUnproven)
	assert.Nil(t, installed)
	_, err = fs.Stat(dst)
	require.ErrorIs(t, err, os.ErrNotExist)
	body, err := afero.ReadFile(fs, src)
	require.NoError(t, err)
	assert.Equal(t, "owned bytes", string(body))
}
