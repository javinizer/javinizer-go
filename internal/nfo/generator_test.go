package nfo

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/mediainfo"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/template"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testActressThumb = "https://example.test/actress.jpg"
	testPosterThumb  = "https://example.test/poster.jpg"
)

func actressImagesConfig(include bool) *Config {
	return &Config{
		FilenameTemplate:     "<ID>.nfo",
		FirstNameOrder:       true,
		IncludeActressImages: include,
	}
}

func TestGenerateRespectsIncludeActressImages(t *testing.T) {
	for _, include := range []bool{true, false} {
		t.Run(fmt.Sprintf("include=%t", include), func(t *testing.T) {
			fs := afero.NewMemMapFs()
			g := NewGenerator(fs, actressImagesConfig(include))
			movie := &models.Movie{
				ID:           "ABC-123",
				DisplayTitle: "Toggle Test",
				Actresses: []models.Actress{{
					FirstName: "Yui",
					LastName:  "Hatano",
					ThumbURL:  testActressThumb,
					Verified:  true,
				}},
				Poster: models.PosterState{CoverURL: testPosterThumb},
			}

			require.NoError(t, g.Generate(context.Background(), movie, "/output", "", "", nil))
			raw, err := afero.ReadFile(fs, "/output/ABC-123.nfo")
			require.NoError(t, err)
			content := string(raw)

			assert.Contains(t, content, testPosterThumb, "movie poster thumb stays independent of the actress toggle")
			if include {
				assert.Contains(t, content, testActressThumb)
			} else {
				assert.NotContains(t, content, testActressThumb)
			}
		})
	}
}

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

func TestConfigFromAppConfig_NFO(t *testing.T) {
	t.Run("nil config returns nil", func(t *testing.T) {
		assert.Nil(t, ConfigFromAppConfig(nil, NFONameConfig{}))
	})

	t.Run("extracts NFO config", func(t *testing.T) {
		cfg := &config.Config{
			Metadata: config.MetadataConfig{
				NFO: config.NFOConfig{
					Feature: config.NFOFeatureConfig{UseCreditedName: true},
					Format: config.NFOFormatConfig{
						FilenameTemplate: "{id}",
						FirstNameOrder:   true,
					},
				},
			},
		}
		result := ConfigFromAppConfig(cfg, NFONameConfigFromAppConfig(cfg))
		require.NotNil(t, result)
		assert.Equal(t, "{id}", result.FilenameTemplate)
		assert.True(t, result.FirstNameOrder)
		assert.True(t, result.UseCreditedName)
	})
}

// TestWriteNFO_ErrorPaths tests error handling in WriteNFO
func TestWriteNFO_ErrorPaths(t *testing.T) {
	gen := NewGenerator(afero.NewOsFs(), defaultConfig())

	t.Run("Invalid directory path", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("/dev/null is not a special path on Windows")
		}

		nfo := &Movie{
			Title: "Test",
			ID:    "TEST-001",
		}

		// Try to write to a path that can't be created (invalid parent)
		invalidPath := "/dev/null/subdir/test.nfo"
		err := gen.WriteNFO(nfo, invalidPath)

		// Should fail (can't create directory inside /dev/null)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "failed to create output directory")
	})

	t.Run("Read-only directory", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("Windows does not enforce Unix-style directory permissions")
		}
		if os.Getuid() == 0 {
			t.Skip("Skipping test when running as root")
		}

		tmpDir := t.TempDir()
		readOnlyDir := filepath.Join(tmpDir, "readonly")
		err := os.Mkdir(readOnlyDir, 0555) // Read + execute, no write
		require.NoError(t, err)

		// Restore permissions in cleanup
		t.Cleanup(func() {
			_ = os.Chmod(readOnlyDir, 0755)
		})

		nfo := &Movie{
			Title: "Test",
			ID:    "TEST-001",
		}

		outputPath := filepath.Join(readOnlyDir, "test.nfo")
		err = gen.WriteNFO(nfo, outputPath)

		// Should fail to create file in read-only directory
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "failed to create NFO file")
	})
}

// failingWriter is an io.Writer that always returns an error.
type failingWriter struct{}

func (failingWriter) Write(p []byte) (int, error) {
	return 0, errors.New("write failed")
}

// failAfterNWriter succeeds for the first N bytes then fails.
type failAfterNWriter struct {
	remaining int
}

func (w *failAfterNWriter) Write(p []byte) (int, error) {
	if w.remaining <= 0 {
		return 0, errors.New("write failed")
	}
	n := len(p)
	if n > w.remaining {
		n = w.remaining
	}
	w.remaining -= n
	if n < len(p) {
		return n, errors.New("write failed")
	}
	return n, nil
}

// failingWriteFs wraps an afero.Fs and returns files that fail on Write.
type failingWriteFs struct {
	afero.Fs
}

type failingWriteFile struct {
	afero.File
}

func (fs *failingWriteFs) Create(name string) (afero.File, error) {
	f, err := fs.Fs.Create(name)
	if err != nil {
		return nil, err
	}
	return &failingWriteFile{File: f}, nil
}

func (fs *failingWriteFs) OpenFile(name string, flag int, perm os.FileMode) (afero.File, error) {
	f, err := fs.Fs.OpenFile(name, flag, perm)
	if err != nil {
		return nil, err
	}
	return &failingWriteFile{File: f}, nil
}

func (f *failingWriteFile) Write(p []byte) (int, error) {
	return 0, errors.New("disk full")
}

func (f *failingWriteFile) WriteString(s string) (int, error) {
	return 0, errors.New("disk full")
}

func TestWriteNFO_SpecialCharactersNotNumericEscaped(t *testing.T) {
	fs := afero.NewMemMapFs()
	gen := NewGenerator(fs, &Config{})
	nfo := &Movie{
		Title:  `Test "Quote" 'Apostrophe' <Tag> & Ampersand`,
		Plot:   `She said "hello" & he didn't <3 it`,
		Studio: `Studio's "Best" & <Co>`,
	}

	err := gen.WriteNFO(nfo, "/test.nfo")
	require.NoError(t, err)

	data, err := afero.ReadFile(fs, "/test.nfo")
	require.NoError(t, err)
	output := string(data)

	assert.Contains(t, output, `"Quote"`, `double quotes should be literal, not &#34;`)
	assert.Contains(t, output, `'Apostrophe'`, `single quotes should be literal, not &#39;`)
	assert.Contains(t, output, `didn't`, `apostrophes in text should be literal`)
	assert.Contains(t, output, `Studio's`, `apostrophes in studio should be literal`)
	assert.NotContains(t, output, `&#34;`, "numeric quote escaping should not appear in element text")
	assert.NotContains(t, output, `&#39;`, "numeric apostrophe escaping should not appear in element text")

	assert.Contains(t, output, "&lt;Tag&gt;", "angle brackets must still be escaped")
	assert.Contains(t, output, "&amp; Ampersand", "ampersands must still be escaped")
	assert.Contains(t, output, "&lt;3", "angle brackets in plot must be escaped")
}

func TestWriteNFO_LiteralNumericEntityInSource(t *testing.T) {
	fs := afero.NewMemMapFs()
	gen := NewGenerator(fs, &Config{})
	nfo := &Movie{
		Title: `Literal &#34; in source`,
	}

	err := gen.WriteNFO(nfo, "/test.nfo")
	require.NoError(t, err)

	data, err := afero.ReadFile(fs, "/test.nfo")
	require.NoError(t, err)
	output := string(data)

	assert.Contains(t, output, "&amp;#34;", "literal &#34; in source must have its & escaped to &amp;")
}

func TestWriteNFO_QuoteInAttributeNotCorrupted(t *testing.T) {
	fs := afero.NewMemMapFs()
	gen := NewGenerator(fs, &Config{})
	nfo := &Movie{
		Title: `He said "hi"`,
		Thumb: []Thumb{{
			Aspect:  "poster",
			Preview: `Bob"s preview`, // attribute value containing a quote
			Value:   `He said "hi"`,  // element text containing a quote
		}},
		Ratings: ratings{Rating: []rating{{
			Name:  `Mary's rating`, // attribute value containing an apostrophe
			Value: 9.5,
		}}},
	}

	err := gen.WriteNFO(nfo, "/test.nfo")
	require.NoError(t, err)

	data, err := afero.ReadFile(fs, "/test.nfo")
	require.NoError(t, err)
	output := string(data)

	// Element text: quotes/apostrophes MUST be unescaped.
	assert.Contains(t, output, `He said "hi"`, "element text quotes must be unescaped")

	// Attribute values: quotes/apostrophes MUST stay escaped (not corrupted).
	assert.Contains(t, output, `preview="Bob&#34;s preview"`, "attribute quotes must stay escaped")
	assert.Contains(t, output, `name="Mary&#39;s rating"`, "attribute apostrophes must stay escaped")
	assert.NotContains(t, output, `Bob"s preview`, "attribute value must not be corrupted by global unescape")
	assert.NotContains(t, output, `Mary's rating`, "attribute apostrophe must not be corrupted")
}

func TestUnescapeQuotesInText(t *testing.T) {
	testCases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "element text quotes unescaped",
			in:   `<title>He said &#34;hi&#34;</title>`,
			want: `<title>He said "hi"</title>`,
		},
		{
			name: "element text apostrophes unescaped",
			in:   `<plot>didn&#39;t</plot>`,
			want: `<plot>didn't</plot>`,
		},
		{
			name: "attribute quotes preserved",
			in:   `<genre name="Bob&#34;s"></genre>`,
			want: `<genre name="Bob&#34;s"></genre>`,
		},
		{
			name: "attribute apostrophes preserved",
			in:   `<genre name="Mary&#39;s"></genre>`,
			want: `<genre name="Mary&#39;s"></genre>`,
		},
		{
			name: "xml declaration untouched",
			in:   `<?xml version="1.0" encoding="UTF-8"?><r>&#34;</r>`,
			want: `<?xml version="1.0" encoding="UTF-8"?><r>"</r>`,
		},
		{
			name: "gt inside quoted attribute does not end tag",
			in:   `<tag attr="a>b">x&#34;y</tag>`,
			want: `<tag attr="a>b">x"y</tag>`,
		},
		{
			name: "self-closing tag",
			in:   `<empty/>&#34;`,
			want: `<empty/>"`,
		},
		{
			name: "no entities",
			in:   `<title>plain text</title>`,
			want: `<title>plain text</title>`,
		},
		{
			name: "truncated entity left intact",
			in:   `<r>&#3</r>`,
			want: `<r>&#3</r>`,
		},
		{
			name: "ampersand already escaped stays escaped",
			in:   `<r>&amp; &#34;</r>`,
			want: `<r>&amp; "</r>`,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, unescapeQuotesInText(tc.in))
		})
	}
}

func TestWriteNFOXML_HeaderWriteError(t *testing.T) {
	err := writeNFOXML(failingWriter{}, &Movie{Title: "test"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to write XML header")
}

func TestWriteNFOXML_EncodeError(t *testing.T) {
	w := &failAfterNWriter{remaining: len(xml.Header)}
	err := writeNFOXML(w, &Movie{Title: "test"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to encode NFO")
}

func TestWriteNFOXML_NewlineWriteError(t *testing.T) {
	nfo := &Movie{Title: "test"}
	var buf bytes.Buffer
	require.NoError(t, writeNFOXML(&buf, nfo))
	totalSize := buf.Len()

	w := &failAfterNWriter{remaining: totalSize - 1}
	err := writeNFOXML(w, nfo)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to write final newline")
}

func TestWriteNFO_WriteFailure(t *testing.T) {
	fs := &failingWriteFs{Fs: afero.NewMemMapFs()}
	gen := NewGenerator(fs, &Config{})
	nfo := &Movie{Title: `Test`}

	err := gen.WriteNFO(nfo, "/test.nfo")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to write NFO file")
}

func TestWriteNFO_EncodeFailure(t *testing.T) {
	fs := afero.NewMemMapFs()
	gen := NewGenerator(fs, &Config{})
	gen.encodeFunc = func(io.Writer, *Movie) error {
		return fmt.Errorf("injected encode failure")
	}

	err := gen.WriteNFO(&Movie{Title: "test"}, "/test.nfo")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "injected encode failure")
}

// Filename resolution is also used to capture the NFO for Undo. A fallback
// must therefore name exactly the safe sidecar that Generate actually writes.
func TestNFOFilenameFallbackMatchesGeneratedSidecar(t *testing.T) {
	for _, tc := range []struct {
		name     string
		template string
		movieID  string
		wantBase string
	}{
		{"empty sanitized template uses sanitized ID", " ?* .. ", " SAFE/001?* ", "SAFE-001"},
		{"empty sanitized template and ID use default", " ?* .. ", " ?* .. ", "metadata"},
		{"extension only uses sanitized ID", ".nfo", " SAFE\\001?* ", "SAFE-001"},
		{"extension only and empty sanitized ID use default", ".NFO", " ?* .. ", "metadata"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, perFile := range []bool{false, true} {
				name := "shared sidecar"
				if perFile {
					name = "multipart sidecar"
				}
				t.Run(name, func(t *testing.T) {
					fs := afero.NewMemMapFs()
					cfg := &Config{FilenameTemplate: tc.template, PerFile: perFile}
					movie := &models.Movie{ID: tc.movieID, DisplayTitle: "A & B <original>"}
					const suffix = "-pt2"
					want := tc.wantBase + ".nfo"
					if perFile {
						want = tc.wantBase + suffix + ".nfo"
					}
					resolved := ResolveNFOFilename(template.NewEngine(), movie, cfg.ToNFONameConfig(true, suffix, 2))
					require.Equal(t, want, resolved)
					require.Equal(t, resolved, filepath.Base(resolved))
					require.NotContains(t, resolved, "/")
					require.NotContains(t, resolved, "\\")

					root := t.TempDir()
					outputDir := filepath.Join(root, "sidecars")
					require.NoError(t, NewGenerator(fs, cfg).Generate(context.Background(), movie, outputDir, suffix, "", []string{"preserved tag"}))
					entries, err := afero.ReadDir(fs, outputDir)
					require.NoError(t, err)
					require.Len(t, entries, 1)
					require.Equal(t, resolved, entries[0].Name())
					require.False(t, entries[0].IsDir())
					parentEntries, err := afero.ReadDir(fs, root)
					require.NoError(t, err)
					require.Len(t, parentEntries, 1, "generation must not escape the sidecar directory")
					require.Equal(t, "sidecars", parentEntries[0].Name())

					data, err := afero.ReadFile(fs, filepath.Join(outputDir, resolved))
					require.NoError(t, err)
					var decoded Movie
					require.NoError(t, xml.Unmarshal(data, &decoded), "filename fallback must still write valid NFO XML")
					require.Equal(t, "movie", decoded.XMLName.Local)
					require.Equal(t, movie.ID, decoded.ID)
					require.Equal(t, movie.DisplayTitle, decoded.Title)
					require.Equal(t, []string{"preserved tag"}, decoded.Tags)
				})
			}
		})
	}
}

func TestGenerate_BadTemplateReturnsError(t *testing.T) {
	fs := afero.NewMemMapFs()
	cfg := &Config{FilenameTemplate: "<IF:A><IF:B><IF:C><IF:D><IF:E><IF:F><IF:G><IF:H><IF:I><IF:J><IF:K><IF:L><IF:M><IF:N><IF:O><IF:P><IF:Q><IF:R><IF:S><IF:T><IF:U><IF:V><IF:W><IF:X><IF:Y><IF:Z><IF:AA><IF:AB><IF:AC><IF:AD><IF:AE><IF:AF><IF:AG>x</IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF>"}
	g := NewGenerator(fs, cfg)

	movie := &models.Movie{ID: "BAD-001", ContentID: "b1", DisplayTitle: "Bad Template"}
	err := g.Generate(context.Background(), movie, "/output", "", "", nil)
	assert.Error(t, err)
}

func TestMovieToNFO_OriginalPath(t *testing.T) {
	fs := afero.NewMemMapFs()
	cfg := &Config{FirstNameOrder: true, IncludeOriginalPath: true}
	g := NewGenerator(fs, cfg)

	movie := &models.Movie{ID: "OP-001", ContentID: "op1", OriginalFileName: "original_file.mp4"}
	nfo, _ := g.movieToNFO(context.Background(), movie, "", "", 0, false, nil)
	assert.Equal(t, "original_file.mp4", nfo.OriginalPath)
}

func TestMovieToNFO_ReleaseYearOnly(t *testing.T) {
	fs := afero.NewMemMapFs()
	cfg := &Config{FirstNameOrder: true}
	g := NewGenerator(fs, cfg)

	movie := &models.Movie{ID: "RY-001", ContentID: "ry1", ReleaseYear: 2023}
	nfo, _ := g.movieToNFO(context.Background(), movie, "", "", 0, false, nil)
	assert.Equal(t, 2023, nfo.Year)
	assert.Empty(t, nfo.ReleaseDate, "ReleaseDate should be empty when only ReleaseYear is set")
}

func TestResolveAndGenerate_BrokenTemplateSkips(t *testing.T) {
	fs := afero.NewMemMapFs()
	g := NewGenerator(fs, &Config{FirstNameOrder: true})

	movie := &models.Movie{ID: "SKIP-001", ContentID: "s1", DisplayTitle: "Skip"}
	nameCfg := NFONameConfig{FilenameTemplate: "<IF:A><IF:B><IF:C><IF:D><IF:E><IF:F><IF:G><IF:H><IF:I><IF:J><IF:K><IF:L><IF:M><IF:N><IF:O><IF:P><IF:Q><IF:R><IF:S><IF:T><IF:U><IF:V><IF:W><IF:X><IF:Y><IF:Z><IF:AA><IF:AB><IF:AC><IF:AD><IF:AE><IF:AF><IF:AG>x</IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF>"}
	nfoPath, err := g.ResolveAndGenerate(context.Background(), movie, "/out", nameCfg, "", nil)
	require.NoError(t, err)
	assert.Empty(t, nfoPath)
}

func TestAnalyzeVideo_NonExistent(t *testing.T) {
	gen := NewGenerator(nil, &Config{IncludeStreamDetails: true})
	info, fi := gen.analyzeVideo(context.Background(), "/nonexistent/video.mp4")
	assert.Nil(t, info)
	assert.Nil(t, fi)
}

// TestBuildActors_DMMIDDedup covers DMMID dedup
func TestBuildActors_DMMIDDedup_Partial(t *testing.T) {
	fs := afero.NewMemMapFs()
	cfg := &Config{FirstNameOrder: true}
	g := NewGenerator(fs, cfg)

	// Two actresses with same DMMID should dedup
	actors := g.buildActors([]models.Actress{
		{DMMID: 10, FirstName: "Actress", LastName: "A"},
		{DMMID: 10, FirstName: "Actress", LastName: "A Duplicate"},
	})
	assert.Len(t, actors, 1)
	assert.Equal(t, "Actress A", actors[0].Name)
}

// TestBuildActors_AddGenericRole covers AddGenericRole config
func TestBuildActors_AddGenericRole_Partial(t *testing.T) {
	fs := afero.NewMemMapFs()
	cfg := &Config{FirstNameOrder: true, AddGenericRole: true}
	g := NewGenerator(fs, cfg)

	actors := g.buildActors([]models.Actress{
		{FirstName: "Actress", LastName: "A"},
	})
	require.Len(t, actors, 1)
	assert.Equal(t, "Actress", actors[0].Role)
}

// TestBuildActors_AltNameRole covers AltNameRole config
func TestBuildActors_AltNameRole_Partial(t *testing.T) {
	fs := afero.NewMemMapFs()
	cfg := &Config{FirstNameOrder: true, AltNameRole: true}
	g := NewGenerator(fs, cfg)

	actors := g.buildActors([]models.Actress{
		{FirstName: "Actress", LastName: "A", JapaneseName: "日本名"},
	})
	require.Len(t, actors, 1)
	assert.Equal(t, "日本名", actors[0].Role)
}

// TestMergeTags_ActressAsTag covers ActressAsTag config
func TestMergeTags_ActressAsTag_Partial(t *testing.T) {
	fs := afero.NewMemMapFs()
	cfg := &Config{FirstNameOrder: true, ActressAsTag: true}
	g := NewGenerator(fs, cfg)

	tags, _ := g.mergeTags(context.Background(), nil, []actor{{Name: "Actress A"}}, nil)
	assert.Contains(t, tags, "Actress A")
}

// TestMovieToNFO_Credits covers credits config
func TestMovieToNFO_Credits_Partial(t *testing.T) {
	fs := afero.NewMemMapFs()
	cfg := &Config{FirstNameOrder: true, Credits: []string{"Writer A", "Writer B"}}
	g := NewGenerator(fs, cfg)

	nfo, _ := g.movieToNFO(context.Background(), &models.Movie{ID: "CR-001", DisplayTitle: "Test"}, "", "", 0, false, nil)
	assert.Equal(t, "Writer A, Writer B", nfo.Credits)
}

// TestResolveNFOFilename_InvalidTemplateFallback covers template error fallback
func TestResolveNFOFilename_InvalidTemplateFallback_Partial(t *testing.T) {
	engine := template.NewEngine()
	movie := &models.Movie{ID: "FALL-001"}

	result := ResolveNFOFilename(engine, movie, NFONameConfig{
		FilenameTemplate: "<IF:A><IF:B><IF:C><IF:D><IF:E><IF:F><IF:G><IF:H><IF:I><IF:J><IF:K><IF:L><IF:M><IF:N><IF:O><IF:P><IF:Q><IF:R><IF:S><IF:T><IF:U><IF:V><IF:W><IF:X><IF:Y><IF:Z><IF:AA><IF:AB><IF:AC><IF:AD><IF:AE><IF:AF><IF:AG>x</IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF>",
	})
	assert.Equal(t, "FALL-001.nfo", result)
}

func TestAnalyzeVideo_WithStubAnalyzerNilOrEmptyDetails(t *testing.T) {
	gen := NewGenerator(nil, &Config{IncludeStreamDetails: true})
	gen.mediaInfoAnalyze = func(_ context.Context, _ string) (*mediainfo.VideoInfo, error) {
		return nil, nil
	}
	info, fi := gen.analyzeVideo(context.Background(), "/fake/path.mp4")
	assert.Nil(t, info)
	assert.Nil(t, fi)

	gen.mediaInfoAnalyze = func(_ context.Context, _ string) (*mediainfo.VideoInfo, error) {
		return &mediainfo.VideoInfo{}, nil
	}
	info, fi = gen.analyzeVideo(context.Background(), "/fake/path.mp4")
	assert.NotNil(t, info)
	assert.Nil(t, fi)
}

func TestAnalyzeVideo_CancelledContext(t *testing.T) {
	gen := NewGenerator(nil, &Config{IncludeStreamDetails: true})
	gen.mediaInfoAnalyze = func(_ context.Context, _ string) (*mediainfo.VideoInfo, error) {
		t.Fatal("should not invoke analyzer on canceled context")
		return nil, nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	info, fi := gen.analyzeVideo(ctx, "/fake/path.mp4")
	assert.Nil(t, info)
	assert.Nil(t, fi)
}

func TestDefaultAnalyzerMapsPlayableAVI(t *testing.T) {
	// Checked-in synthetic black video and silent PCM audio, with actual movi
	// chunks and an index. No media executable is needed when running this test.
	info, err := mediainfo.Analyze(t.Context(), filepath.Join("testdata", "native-black-silence.avi"))
	require.NoError(t, err)
	details := videoInfoToStreamDetails(info)
	require.NotNil(t, details)
	require.Len(t, details.Video, 1)
	require.Equal(t, "mjpeg", details.Video[0].Codec)
	require.Equal(t, 32, details.Video[0].Width)
	require.Equal(t, 24, details.Video[0].Height)
	require.InDelta(t, 4.0/3, details.Video[0].Aspect, 0.00001)
	require.Equal(t, 1, details.Video[0].DurationInSeconds)
	require.Len(t, details.Audio, 1)
	require.Equal(t, "pcm", details.Audio[0].Codec)
	require.Equal(t, 1, details.Audio[0].Channels)
}

// TestNFOWithManyScreenshots tests handling of many screenshots
func TestNFOWithManyScreenshots(t *testing.T) {
	screenshots := make([]string, 15)
	for i := 0; i < 15; i++ {
		screenshots[i] = "https://example.com/screenshot.jpg"
	}

	movie := &models.Movie{
		ID:          "SCR-001",
		Title:       "Many Screenshots",
		Screenshots: screenshots,
	}

	gen := NewGenerator(afero.NewOsFs(), defaultConfig())
	nfo, _ := gen.movieToNFO(context.Background(), movie, "", "", 0, false, nil)

	require.NotNil(t, nfo.Fanart)
	require.Len(t, nfo.Fanart.Thumbs, 15)
}

// TestNFOTrailerDisabled tests trailer generation when disabled
func TestNFOTrailerDisabled(t *testing.T) {
	movie := &models.Movie{
		ID:         "TRL-001",
		Title:      "No Trailer",
		TrailerURL: "https://example.com/trailer.mp4",
	}

	cfg := defaultConfig()
	cfg.IncludeTrailer = false

	gen := NewGenerator(afero.NewOsFs(), cfg)
	nfo, _ := gen.movieToNFO(context.Background(), movie, "", "", 0, false, nil)

	assert.Empty(t, nfo.Trailer)

	// Test enabled (default behavior)
	cfgEnabled := defaultConfig()
	genEnabled := NewGenerator(afero.NewOsFs(), cfgEnabled)
	nfoEnabled, _ := genEnabled.movieToNFO(context.Background(), movie, "", "", 0, false, nil)

	assert.Equal(t, "https://example.com/trailer.mp4", nfoEnabled.Trailer)
}

// BenchmarkNFOGenerate measures the performance of NFO generation with 5 actresses and 10 genres
// This benchmark is for observation only - not a pass/fail gate
// Expected baseline: ~5ms per operation for full Movie
func BenchmarkNFOGenerate(b *testing.B) {
	// Setup: Create in-memory filesystem
	fs := afero.NewMemMapFs()
	cfg := defaultConfig()
	gen := NewGenerator(fs, cfg)

	// Setup: Create test movie with 5 actresses and 10 genres
	releaseDate := time.Date(2023, 5, 15, 0, 0, 0, 0, time.UTC)
	movie := &models.Movie{
		ID:            "IPX-123",
		ContentID:     "ipx00123",
		Title:         "Test Movie Title",
		OriginalTitle: "テストムービータイトル",
		Description:   "This is a comprehensive test movie description for benchmark testing.",
		ReleaseDate:   &releaseDate,
		Runtime:       150,
		Director:      "Test Director",
		Maker:         "Test Studio",
		Label:         "Test Label",
		Series:        "Test Series",
		RatingScore:   8.7,
		RatingVotes:   250,
		Actresses: []models.Actress{
			{FirstName: "Yui", LastName: "Hatano", JapaneseName: "波多野結衣"},
			{FirstName: "Momo", LastName: "Sakura", JapaneseName: "桜空もも"},
			{FirstName: "Aika", LastName: "Yumeno", JapaneseName: "夢乃あいか"},
			{FirstName: "Mia", LastName: "Nanasawa", JapaneseName: "七沢みあ"},
			{FirstName: "Sora", LastName: "Amakawa", JapaneseName: "天川そら"},
		},
		Genres: []models.Genre{
			{Name: "Drama"},
			{Name: "Romance"},
			{Name: "4HR+"},
			{Name: "Big Tits"},
			{Name: "Beautiful Girl"},
			{Name: "Slender"},
			{Name: "Creampie"},
			{Name: "Blowjob"},
			{Name: "Threesome"},
			{Name: "Digital Mosaic"},
		},
	}

	outputPath := "/tmp/benchmark/test.nfo"
	partSuffix := ""
	videoFilePath := "/tmp/benchmark/IPX-123.mp4"

	b.ResetTimer()

	// Benchmark loop
	for i := 0; i < b.N; i++ {
		err := gen.Generate(context.Background(), movie, outputPath, partSuffix, videoFilePath, nil)
		if err != nil {
			b.Fatalf("Generate failed: %v", err)
		}
	}
}

func TestResolveNFOPath(t *testing.T) {
	movie := &models.Movie{ID: "ABC-123"}

	testCases := []struct {
		name            string
		baseDir         string
		movie           *models.Movie
		cfg             NFONameConfig
		videoFilePath   string
		wantNFOPath     string
		wantLegacyCount int
	}{
		{
			name:            "default template",
			baseDir:         "/movies",
			movie:           movie,
			cfg:             NFONameConfig{FilenameTemplate: "<ID>.nfo"},
			wantNFOPath:     "/movies/ABC-123.nfo",
			wantLegacyCount: 0,
		},
		{
			name:            "custom template produces legacy path",
			baseDir:         "/movies",
			movie:           &models.Movie{ID: "ABC-123", Title: "Test Title"},
			cfg:             NFONameConfig{FilenameTemplate: "[<ID>] <Title>.nfo"},
			wantNFOPath:     "/movies/[ABC-123] Test Title.nfo",
			wantLegacyCount: 1,
		},
		{
			name:            "multi-part with perFile",
			baseDir:         "/movies",
			movie:           movie,
			cfg:             NFONameConfig{FilenameTemplate: "<ID>.nfo", PerFile: true, IsMultiPart: true, PartSuffix: "-pt1"},
			videoFilePath:   "/movies/ABC-123-pt1.mp4",
			wantNFOPath:     "/movies/ABC-123-pt1.nfo",
			wantLegacyCount: 1,
		},
		{
			name:            "multi-part without perFile",
			baseDir:         "/movies",
			movie:           movie,
			cfg:             NFONameConfig{FilenameTemplate: "<ID>.nfo", IsMultiPart: true, PartSuffix: "-pt1"},
			videoFilePath:   "/movies/ABC-123-pt1.mp4",
			wantNFOPath:     "/movies/ABC-123.nfo",
			wantLegacyCount: 0,
		},
		{
			name:            "video-name legacy path for non-default filename",
			baseDir:         "/movies",
			movie:           &models.Movie{ID: "ABC-123", Title: "Test Title"},
			cfg:             NFONameConfig{FilenameTemplate: "[<ID>] <Title>.nfo", PerFile: true, IsMultiPart: true, PartSuffix: "-pt1"},
			videoFilePath:   "/movies/ABC-123-pt1.mp4",
			wantNFOPath:     "/movies/[ABC-123] Test Title-pt1.nfo",
			wantLegacyCount: 2,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			nfoPath, legacyPaths := ResolveNFOPath(tc.baseDir, tc.movie, tc.cfg, tc.videoFilePath, nil)
			if filepath.ToSlash(nfoPath) != tc.wantNFOPath {
				t.Errorf("resolveNFOPath nfoPath = %q, want %q", filepath.ToSlash(nfoPath), tc.wantNFOPath)
			}
			if len(legacyPaths) != tc.wantLegacyCount {
				t.Errorf("resolveNFOPath legacyPaths count = %d, want %d (got %v)", len(legacyPaths), tc.wantLegacyCount, legacyPaths)
			}
		})
	}
}

func TestFindNFOFile(t *testing.T) {
	movie := &models.Movie{ID: "ABC-123"}

	testCases := []struct {
		name          string
		setupFS       func(fs afero.Fs)
		baseDir       string
		cfg           NFONameConfig
		videoFilePath string
		wantPath      string
	}{
		{
			name: "primary path found",
			setupFS: func(fs afero.Fs) {
				_ = fs.MkdirAll("/movies", 0755)
				_ = afero.WriteFile(fs, "/movies/ABC-123.nfo", []byte("<test/>"), 0644)
			},
			baseDir:  "/movies",
			cfg:      NFONameConfig{FilenameTemplate: "<ID>.nfo"},
			wantPath: "/movies/ABC-123.nfo",
		},
		{
			name: "legacy path found",
			setupFS: func(fs afero.Fs) {
				_ = fs.MkdirAll("/movies", 0755)
				_ = afero.WriteFile(fs, "/movies/ABC-123.nfo", []byte("<legacy/>"), 0644)
			},
			baseDir:  "/movies",
			cfg:      NFONameConfig{FilenameTemplate: "[<ID>].nfo"},
			wantPath: "/movies/ABC-123.nfo",
		},
		{
			name: "nothing found",
			setupFS: func(fs afero.Fs) {
				_ = fs.MkdirAll("/movies", 0755)
			},
			baseDir:  "/movies",
			cfg:      NFONameConfig{FilenameTemplate: "<ID>.nfo"},
			wantPath: "",
		},
		{
			name: "video-name legacy path found",
			setupFS: func(fs afero.Fs) {
				_ = fs.MkdirAll("/movies", 0755)
				_ = afero.WriteFile(fs, "/movies/ABC-123-pt1.nfo", []byte("<video-nfo/>"), 0644)
			},
			baseDir:       "/movies",
			cfg:           NFONameConfig{FilenameTemplate: "<ID>.nfo", PerFile: true, IsMultiPart: true, PartSuffix: "-pt1"},
			videoFilePath: "/movies/ABC-123-pt1.mp4",
			wantPath:      "/movies/ABC-123-pt1.nfo",
		},
		{
			name: "title-changed template falls back to video sidecar",
			setupFS: func(fs afero.Fs) {
				_ = fs.MkdirAll("/movies", 0755)
				_ = afero.WriteFile(fs, "/movies/[IPX-535] New.nfo", []byte("<old-sidecar/>"), 0644)
			},
			baseDir:       "/movies",
			cfg:           NFONameConfig{FilenameTemplate: "[<ID>] <TITLE>.nfo"},
			videoFilePath: "/movies/[IPX-535] New.mp4",
			wantPath:      "/movies/[IPX-535] New.nfo",
		},
		{
			name: "unrelated NFO in shared directory is not picked",
			setupFS: func(fs afero.Fs) {
				_ = fs.MkdirAll("/movies", 0755)
				_ = afero.WriteFile(fs, "/movies/B.nfo", []byte("<unrelated/>"), 0644)
			},
			baseDir:       "/movies",
			cfg:           NFONameConfig{FilenameTemplate: "[<ID>] <TITLE>.nfo"},
			videoFilePath: "/movies/A.mp4",
			wantPath:      "",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			fs := afero.NewMemMapFs()
			if tc.setupFS != nil {
				tc.setupFS(fs)
			}

			got := findNFOFile(fs, tc.baseDir, movie, tc.cfg, tc.videoFilePath, nil)
			if filepath.ToSlash(got) != tc.wantPath {
				t.Errorf("findNFOFile = %q, want %q", filepath.ToSlash(got), tc.wantPath)
			}
		})
	}
}

func TestSetString_UnmarshalUnknownChildrenBeforeName(t *testing.T) {
	xmlStr := `<movie><set><overview>Extra</overview><name>Real Series</name></set></movie>`
	var movie Movie
	err := xml.Unmarshal([]byte(xmlStr), &movie)
	require.NoError(t, err)
	assert.Equal(t, "Real Series", string(movie.Set))
}

func TestSetString_MarshalXMLEmptyDirectCall(t *testing.T) {
	err := SetString("").MarshalXML(xml.NewEncoder(failingWriter{}), xml.StartElement{Name: xml.Name{Local: "set"}})
	require.NoError(t, err, "empty SetString returns nil before touching the encoder")
}

func TestSetString_UnmarshalXMLTokenError(t *testing.T) {
	var s SetString
	// After consuming <set>, the trailing "<" is not a valid token, so the
	// d.Token() call inside UnmarshalXML returns a syntax error.
	d := xml.NewDecoder(bytes.NewReader([]byte("<set><")))
	d.Token()
	err := s.UnmarshalXML(d, xml.StartElement{Name: xml.Name{Local: "set"}})
	require.Error(t, err, "invalid token input should surface a Token error")
}

func TestSetString_UnmarshalXMLUnknownChildSkipError(t *testing.T) {
	var s SetString
	d := xml.NewDecoder(bytes.NewReader([]byte("<set><bad><nested></name></set>")))
	d.Token()
	err := s.UnmarshalXML(d, xml.StartElement{Name: xml.Name{Local: "set"}})
	require.Error(t, err, "malformed unknown child should surface a Skip error")
}

func TestSetString_UnmarshalXMLNameDecodeError(t *testing.T) {
	var s SetString
	// <name> with a mismatched nested element fails d.DecodeElement.
	d := xml.NewDecoder(bytes.NewReader([]byte("<set><name><unclosed></name></set>")))
	d.Token()
	err := s.UnmarshalXML(d, xml.StartElement{Name: xml.Name{Local: "set"}})
	require.Error(t, err, "malformed <name> child should surface a DecodeElement error")
}

// Issue #184: docs/UI advertised the tagline (and custom tags) as templates,
// but they were written verbatim. They are now expanded per movie; static
// text stays byte-identical and broken templates are dropped with a warning
// instead of failing NFO generation.

func taglineTestMovie() *models.Movie {
	return &models.Movie{
		ID:    "IPX-535",
		Title: "Beautiful Day",
		Maker: "Idea Pocket",
		Actresses: []models.Actress{
			{FirstName: "Momo", LastName: "Sakura", JapaneseName: "桜空もも"},
			{FirstName: "Test", LastName: "Actress"},
		},
	}
}

func TestMovieToNFO_DeadlineExceededPropagatesConfigTag(t *testing.T) {
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	g := NewGenerator(afero.NewMemMapFs(), &Config{Tag: []string{"<ID>"}, FirstNameOrder: true})
	nfo, err := g.movieToNFO(ctx, taglineTestMovie(), "", "", 0, false, nil)
	assert.Error(t, err)
	assert.Nil(t, nfo)
}

func TestMovieToNFO_ConfigTagWithUnknownTokenDropped(t *testing.T) {
	g := NewGenerator(afero.NewMemMapFs(), &Config{Tag: []string{"Featured: <TITEL>", "Kept"}, FirstNameOrder: true})
	nfo, _ := g.movieToNFO(context.Background(), taglineTestMovie(), "", "", 0, false, nil)
	assert.NotContains(t, nfo.Tags, "Featured: ")
	assert.NotContains(t, nfo.Tags, "Featured: <TITEL>")
	assert.Contains(t, nfo.Tags, "Kept")
}

func TestResolveAndGenerate_CanceledContextReturnsError(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	g := NewGenerator(afero.NewMemMapFs(), &Config{Tagline: "<ID>", FirstNameOrder: true})
	nameCfg := NFONameConfig{FilenameTemplate: "<ID>"}
	nfoPath, err := g.ResolveAndGenerate(ctx, taglineTestMovie(), "/out", nameCfg, "", nil)
	assert.Error(t, err)
	assert.Equal(t, "", nfoPath)
}

func TestGenerate_LegacyPathPropagatesCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	g := NewGenerator(afero.NewMemMapFs(), &Config{Tagline: "<ID>", PerFile: true, FirstNameOrder: true, FilenameTemplate: "<ID>"})
	err := g.Generate(ctx, taglineTestMovie(), "/out", "", "", nil)
	assert.Error(t, err)
}

func TestMovieToNFO_StreamDetailsEnabledAnalyzesOnceAndSeedsMediaCache(t *testing.T) {
	calls := 0
	gen := NewGenerator(afero.NewMemMapFs(), &Config{Tagline: "<RESOLUTION>", IncludeStreamDetails: true, FirstNameOrder: true})
	gen.mediaInfoAnalyze = func(_ context.Context, _ string) (*mediainfo.VideoInfo, error) {
		calls++
		return &mediainfo.VideoInfo{VideoCodec: "h264", Width: 1920, Height: 1080}, nil
	}
	nfo, err := gen.movieToNFO(context.Background(), taglineTestMovie(), "/fake/path.mp4", "", 0, false, nil)
	assert.NoError(t, err)
	assert.Equal(t, 1, calls, "mediainfo.Analyze must run at most once per video")
	assert.Equal(t, "1080p", nfo.Tagline)
	if assert.NotNil(t, nfo.FileInfo) && assert.NotNil(t, nfo.FileInfo.StreamDetails) {
		assert.Len(t, nfo.FileInfo.StreamDetails.Video, 1)
	}
}

type cancelAfterFirstErrContext struct {
	context.Context
	calls int
}

func (c *cancelAfterFirstErrContext) Err() error {
	c.calls++
	if c.calls > 1 {
		return context.Canceled
	}
	return nil
}

func TestRenderConfiguredText_ExecuteErrorAndMidExecutionCancel(t *testing.T) {
	g := NewGenerator(afero.NewMemMapFs(), &Config{FirstNameOrder: true})

	movie := taglineTestMovie()
	movie.Title = strings.Repeat("a", 16*1024)
	tmplCtx := g.movieTemplateContext(context.Background(), movie, "", "", 0, false)

	rendered, err := g.renderConfiguredText(context.Background(), tmplCtx, "tagline", strings.Repeat("<TITLE>", 1000))
	assert.NoError(t, err)
	assert.Empty(t, rendered)

	cancelCtx := &cancelAfterFirstErrContext{Context: context.Background()}
	rendered, err = g.renderConfiguredText(cancelCtx, tmplCtx, "tagline", "<ID>")
	assert.ErrorIs(t, err, context.Canceled)
	assert.Empty(t, rendered)
}

func TestMergeWithExistingNFO_PreserveNFO_Uncovered(t *testing.T) {
	fs := afero.NewMemMapFs()
	nfoImpl := NewGenerator(fs, &Config{FirstNameOrder: true, TemplateEngine: template.NewEngine()})

	nfoContent := "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<movie>\n  <id>EXISTING-001</id>\n  <title>Existing Title</title>\n</movie>"
	require.NoError(t, afero.WriteFile(fs, "/media/EXISTING-001.nfo", []byte(nfoContent), 0644))

	movie := &models.Movie{ID: "EXISTING-001", Title: "Scraped Title"}
	opts := MergeWithExistingOptions{
		Match:       models.FileMatchInfo{Path: "/media/EXISTING-001.mp4"},
		PreserveNFO: true,
	}

	result := nfoImpl.MergeWithExistingNFO(movie, opts)
	// With PreserveNFO, the merge uses PreserveExisting. A manual/imported NFO
	// <title> (no movie-code prefix) is the desired base title, so it is kept in
	// Title and preserved by PreserveExisting rather than being moved to
	// DisplayTitle and overwritten by the scraped title.
	assert.True(t, result.Merged, "should have merged with existing NFO")
	assert.Equal(t, "Existing Title", result.Movie.Title, "PreserveNFO keeps the existing manual NFO <title> as the base Title")
	assert.Equal(t, "", result.Movie.DisplayTitle, "a manual NFO <title> is not remapped to DisplayTitle")
}

func TestNormalizeActressNameForDedup_Uncovered(t *testing.T) {
	assert.Equal(t, "test name", normalizeActressNameForDedup("  Test   Name  "))
	assert.Equal(t, "", normalizeActressNameForDedup(""))
	assert.Equal(t, "", normalizeActressNameForDedup("   "))
}
