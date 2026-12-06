//go:build darwin

package updater

import (
	"os"
	"path/filepath"
	"testing"
)

func TestUnzipTo_RejectsSymlinkZipSlip(t *testing.T) {
	t.Run("absolute symlink target", func(t *testing.T) {
		dir := t.TempDir()
		zipPath := filepath.Join(dir, "abs.zip")
		writeZip(t, zipPath, []zipEntry{
			{name: "Javinizer.app/escape", data: "/tmp/outside", mode: 0o777 | os.ModeSymlink},
		})
		dest := filepath.Join(dir, "out")
		if err := os.MkdirAll(dest, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := unzipTo(zipPath, dest); err == nil {
			t.Fatal("expected error for absolute symlink target")
		}
	})

	t.Run("relative symlink escaping dest", func(t *testing.T) {
		dir := t.TempDir()
		zipPath := filepath.Join(dir, "rel.zip")
		writeZip(t, zipPath, []zipEntry{
			{name: "Javinizer.app/escape", data: "../../outside", mode: 0o777 | os.ModeSymlink},
		})
		dest := filepath.Join(dir, "out")
		if err := os.MkdirAll(dest, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := unzipTo(zipPath, dest); err == nil {
			t.Fatal("expected error for relative symlink escaping dest")
		}
	})

	t.Run("chained symlink escaping dest via resolved parent", func(t *testing.T) {
		dir := t.TempDir()
		zipPath := filepath.Join(dir, "chain.zip")
		writeZip(t, zipPath, []zipEntry{
			{name: "a/b/", mode: 0o755 | os.ModeDir},
			{name: "a/b/up", data: "../..", mode: 0o777 | os.ModeSymlink},
			{name: "a/b/up/escape", data: "../outside", mode: 0o777 | os.ModeSymlink},
		})
		dest := filepath.Join(dir, "out")
		if err := os.MkdirAll(dest, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := unzipTo(zipPath, dest); err == nil {
			t.Fatal("expected error for chained symlink escaping dest")
		}
	})

	t.Run("regular file through pre-existing escaping symlink dir", func(t *testing.T) {
		dir := t.TempDir()
		outside := filepath.Join(dir, "outside")
		dest := filepath.Join(dir, "out")
		if err := os.MkdirAll(outside, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(dest, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(dest, "sub")); err != nil {
			t.Fatal(err)
		}
		zipPath := filepath.Join(dir, "write_through.zip")
		writeZip(t, zipPath, []zipEntry{
			{name: "sub/evil.txt", data: "pwned", mode: 0o644},
		})
		if err := unzipTo(zipPath, dest); err == nil {
			t.Fatal("expected error writing regular file through escaping symlink dir")
		}
		if _, err := os.Stat(filepath.Join(outside, "evil.txt")); err == nil {
			t.Fatal("evil.txt must not be written outside destDir")
		}
	})

	t.Run("dir entry through pre-existing escaping symlink", func(t *testing.T) {
		dir := t.TempDir()
		outside := filepath.Join(dir, "outside")
		dest := filepath.Join(dir, "out")
		if err := os.MkdirAll(outside, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(dest, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(dest, "sub")); err != nil {
			t.Fatal(err)
		}
		zipPath := filepath.Join(dir, "dir_through.zip")
		writeZip(t, zipPath, []zipEntry{
			{name: "sub/nested/", mode: 0o755 | os.ModeDir},
		})
		if err := unzipTo(zipPath, dest); err == nil {
			t.Fatal("expected error creating dir through escaping symlink")
		}
	})

	t.Run("symlink entry through pre-existing escaping symlink dir", func(t *testing.T) {
		dir := t.TempDir()
		outside := filepath.Join(dir, "outside")
		dest := filepath.Join(dir, "out")
		if err := os.MkdirAll(outside, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(dest, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(dest, "sub")); err != nil {
			t.Fatal(err)
		}
		zipPath := filepath.Join(dir, "sym_through.zip")
		writeZip(t, zipPath, []zipEntry{
			{name: "sub/link", data: "local.txt", mode: 0o777 | os.ModeSymlink},
		})
		if err := unzipTo(zipPath, dest); err == nil {
			t.Fatal("expected error creating symlink through escaping symlink dir")
		}
	})

	t.Run("regular file overwriting existing symlink", func(t *testing.T) {
		dir := t.TempDir()
		dest := filepath.Join(dir, "out")
		if err := os.MkdirAll(dest, 0o755); err != nil {
			t.Fatal(err)
		}
		zipPath := filepath.Join(dir, "overwrite_sym.zip")
		writeZip(t, zipPath, []zipEntry{
			{name: "file.txt", data: "target.txt", mode: 0o777 | os.ModeSymlink},
			{name: "file.txt", data: "overwrite", mode: 0o644},
		})
		if err := unzipTo(zipPath, dest); err == nil {
			t.Fatal("expected error when regular file overwrites symlink")
		}
	})

	t.Run("valid in-bundle symlink directory and file", func(t *testing.T) {
		dir := t.TempDir()
		dest := filepath.Join(dir, "out")
		if err := os.MkdirAll(dest, 0o755); err != nil {
			t.Fatal(err)
		}
		zipPath := filepath.Join(dir, "valid_sym.zip")
		writeZip(t, zipPath, []zipEntry{
			{name: "Javinizer.app/Versions/A/", mode: 0o755 | os.ModeDir},
			{name: "Javinizer.app/Versions/Current", data: "A", mode: 0o777 | os.ModeSymlink},
			{name: "Javinizer.app/Versions/Current/info.txt", data: "ok", mode: 0o644},
		})
		if err := unzipTo(zipPath, dest); err != nil {
			t.Fatalf("expected valid in-bundle symlink extraction to succeed: %v", err)
		}
	})

	t.Run("validateExtractParent error branches", func(t *testing.T) {
		dir := t.TempDir()
		loopA := filepath.Join(dir, "loopA")
		loopB := filepath.Join(dir, "loopB")
		if err := os.Symlink(loopB, loopA); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(loopA, loopB); err != nil {
			t.Fatal(err)
		}
		if err := validateExtractParent(filepath.Join(loopA, "f.txt"), loopA, false); err == nil {
			t.Fatal("expected EvalSymlinks error on symlink loop destDir")
		}

		dest := filepath.Join(dir, "dest")
		if err := os.MkdirAll(dest, 0o755); err != nil {
			t.Fatal(err)
		}
		blocker := filepath.Join(dest, "blocker")
		if err := os.WriteFile(blocker, []byte("file"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := validateExtractParent(filepath.Join(blocker, "child", "f.txt"), dest, false); err == nil {
			t.Fatal("expected lstat ENOTDIR error when path component is a regular file")
		}
	})
}
