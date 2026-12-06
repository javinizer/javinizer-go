package nfo

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
)

type failingCloseFs struct {
	afero.Fs
}

type failingCloseFile struct {
	afero.File
}

func (fs *failingCloseFs) OpenFile(name string, flag int, perm os.FileMode) (afero.File, error) {
	f, err := fs.Fs.OpenFile(name, flag, perm)
	if err != nil {
		return nil, err
	}
	return &failingCloseFile{File: f}, nil
}

func (f *failingCloseFile) Close() error {
	_ = f.File.Close()
	return errors.New("close failed")
}

type failingRenameFs struct {
	afero.Fs
}

func (fs *failingRenameFs) Rename(_, _ string) error {
	return errors.New("rename failed")
}

func TestMergeMovieMetadataWithOptions_PreservesTranslationsAndDedupsCroppedPosterStats(t *testing.T) {
	scraped := &models.Movie{
		ID:        "IPX-123",
		ContentID: "ipx00123",
		Title:     "Scraped Title",
		Poster: models.PosterState{
			CroppedPosterURL: "/api/v1/temp/posters/job/IPX-123.jpg",
		},
		Translations: []models.MovieTranslation{
			{Language: "en", Title: "English Title"},
		},
	}
	existing := &models.Movie{
		ID:        "IPX-123",
		ContentID: "ipx00123",
		Title:     "NFO Title",
		Poster: models.PosterState{
			CroppedPosterURL: "/old/nfo.jpg",
		},
		Translations: []models.MovieTranslation{
			{Language: "zh", Title: "Chinese Title"},
		},
	}

	merged, err := MergeMovieMetadataWithOptions(scraped, existing, PreferNFO, true)
	require.NoError(t, err)
	require.Len(t, merged.Merged.Translations, 2)
	assert.Equal(t, "en", merged.Merged.Translations[0].Language)
	assert.Equal(t, "zh", merged.Merged.Translations[1].Language)
	assert.Equal(t, "merged", merged.Provenance["Translations"].Source)
	assert.Equal(t, "/api/v1/temp/posters/job/IPX-123.jpg", merged.Merged.Poster.CroppedPosterURL)
	assert.Equal(t, "scraper", merged.Provenance["CroppedPosterURL"].Source)

	nfoOnlyNoTrans := &models.Movie{
		ID:        "IPX-123",
		ContentID: "ipx00123",
		Title:     "NFO Title",
	}
	preserved, err := MergeMovieMetadataWithOptions(scraped, nfoOnlyNoTrans, PreferNFO, false)
	require.NoError(t, err)
	require.Len(t, preserved.Merged.Translations, 1)
	assert.Equal(t, "en", preserved.Merged.Translations[0].Language)
	assert.Equal(t, "scraper", preserved.Provenance["Translations"].Source)
}

func TestWriteNFO_AtomicPreservesExistingAndChecksCloseAndRenameErrors(t *testing.T) {
	t.Run("write error preserves existing NFO", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, afero.WriteFile(base, "/out/IPX-123.nfo", []byte("<movie><id>OLD</id></movie>"), 0o644))
		gen := NewGenerator(&failingWriteFs{Fs: base}, &Config{})

		err := gen.WriteNFO(&Movie{ID: "NEW"}, "/out/IPX-123.nfo")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to write NFO file")

		data, readErr := afero.ReadFile(base, "/out/IPX-123.nfo")
		require.NoError(t, readErr)
		assert.Equal(t, "<movie><id>OLD</id></movie>", string(data))
	})

	t.Run("close error preserves existing NFO and cleans temp", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, afero.WriteFile(base, "/out/IPX-123.nfo", []byte("<movie><id>OLD</id></movie>"), 0o644))
		gen := NewGenerator(&failingCloseFs{Fs: base}, &Config{})

		err := gen.WriteNFO(&Movie{ID: "NEW"}, "/out/IPX-123.nfo")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to close NFO file")

		data, readErr := afero.ReadFile(base, "/out/IPX-123.nfo")
		require.NoError(t, readErr)
		assert.Equal(t, "<movie><id>OLD</id></movie>", string(data))

		entries, listErr := afero.ReadDir(base, "/out")
		require.NoError(t, listErr)
		assert.Len(t, entries, 1)
	})

	t.Run("rename error preserves existing NFO and cleans temp", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, afero.WriteFile(base, "/out/IPX-123.nfo", []byte("<movie><id>OLD</id></movie>"), 0o644))
		gen := NewGenerator(&failingRenameFs{Fs: base}, &Config{})

		err := gen.WriteNFO(&Movie{ID: "NEW"}, "/out/IPX-123.nfo")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to replace NFO file")

		data, readErr := afero.ReadFile(base, "/out/IPX-123.nfo")
		require.NoError(t, readErr)
		assert.Equal(t, "<movie><id>OLD</id></movie>", string(data))

		entries, listErr := afero.ReadDir(base, "/out")
		require.NoError(t, listErr)
		assert.Len(t, entries, 1)
	})
}

func TestParseNFO_EmptyAndTruncatedFilesNotReportedAsOversized(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/empty.nfo", nil, 0o644))
	require.NoError(t, afero.WriteFile(fs, "/truncated.nfo", []byte("<movie><title>unclosed"), 0o644))

	_, err := ParseNFO(fs, "/empty.nfo")
	require.Error(t, err)
	assert.ErrorIs(t, err, io.EOF)
	assert.NotContains(t, err.Error(), "exceeds maximum size")

	_, err = ParseNFO(fs, "/truncated.nfo")
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "exceeds maximum size")
}

func TestGenerate_ThreadsPartSuffixIntoMovieToNFO(t *testing.T) {
	fs := afero.NewMemMapFs()
	gen := NewGenerator(fs, &Config{
		Tagline:        "<ID><PARTSUFFIX><IF:MULTIPART> mp</IF>",
		PerFile:        true,
		FirstNameOrder: true,
	})
	movie := &models.Movie{ID: "IPX-123", Title: "Title"}

	require.NoError(t, gen.Generate(context.Background(), movie, "/out", "-pt1", "", nil))

	data, err := afero.ReadFile(fs, "/out/IPX-123-pt1.nfo")
	require.NoError(t, err)
	assert.Contains(t, string(data), "<tagline>IPX-123-pt1 mp</tagline>")
}

func TestRenderConfiguredText_ValidatesBeforeExecute(t *testing.T) {
	fs := afero.NewMemMapFs()
	gen := NewGenerator(fs, &Config{
		Tagline:        "<PART:999999999>",
		FirstNameOrder: true,
	})
	movie := &models.Movie{ID: "IPX-123", Title: "Title"}
	nfoDoc, err := gen.movieToNFO(context.Background(), movie, "", "-pt1", 1, true, nil)
	require.NoError(t, err)
	assert.Equal(t, "", nfoDoc.Tagline)
}

func TestWriteNFO_BoundedTempFilenameForLongBasename(t *testing.T) {
	dir := t.TempDir()
	longBase := strings.Repeat("a", 246) + ".nfo"
	require.Equal(t, 250, len(longBase))
	target := filepath.Join(dir, longBase)

	gen := NewGenerator(afero.NewOsFs(), &Config{FirstNameOrder: true})
	require.NoError(t, gen.WriteNFO(&Movie{ID: "LONG-001", Title: "Long"}, target))

	data, err := os.ReadFile(target)
	require.NoError(t, err)
	assert.Contains(t, string(data), "<id>LONG-001</id>")
}
