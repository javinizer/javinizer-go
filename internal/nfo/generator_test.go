package nfo

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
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
	testActressThumb  = "https://example.test/actress.jpg"
	testPosterThumb   = "https://example.test/poster.jpg"
	badNestedTemplate = "<IF:A><IF:B><IF:C><IF:D><IF:E><IF:F><IF:G><IF:H><IF:I><IF:J><IF:K><IF:L><IF:M><IF:N><IF:O><IF:P><IF:Q><IF:R><IF:S><IF:T><IF:U><IF:V><IF:W><IF:X><IF:Y><IF:Z><IF:AA><IF:AB><IF:AC><IF:AD><IF:AE><IF:AF><IF:AG>x</IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF></IF>"
)

type hookFs struct {
	afero.Fs
	writeErr, closeErr, renameErr error
}
type hookFile struct {
	afero.File
	writeErr, closeErr error
}

func (fs *hookFs) wrap(f afero.File, err error) (afero.File, error) {
	if err != nil {
		return nil, err
	}
	return &hookFile{f, fs.writeErr, fs.closeErr}, nil
}
func (fs *hookFs) Create(n string) (afero.File, error) { return fs.wrap(fs.Fs.Create(n)) }
func (fs *hookFs) OpenFile(n string, fl int, p os.FileMode) (afero.File, error) {
	return fs.wrap(fs.Fs.OpenFile(n, fl, p))
}
func (fs *hookFs) Rename(o, n string) error {
	if fs.renameErr != nil {
		return fs.renameErr
	}
	return fs.Fs.Rename(o, n)
}
func (f *hookFile) Write(p []byte) (int, error) {
	if f.writeErr != nil {
		return 0, f.writeErr
	}
	return f.File.Write(p)
}
func (f *hookFile) WriteString(s string) (int, error) {
	if f.writeErr != nil {
		return 0, f.writeErr
	}
	return f.File.WriteString(s)
}
func (f *hookFile) Close() error {
	err := f.File.Close()
	if f.closeErr != nil {
		return f.closeErr
	}
	return err
}

type failAfterNWriter struct{ remaining int }

func (w *failAfterNWriter) Write(p []byte) (int, error) {
	if w.remaining <= 0 {
		return 0, errors.New("write failed")
	}
	n := min(len(p), w.remaining)
	w.remaining -= n
	if n < len(p) {
		return n, errors.New("write failed")
	}
	return n, nil
}

type cancelAfterFirstErrContext struct {
	context.Context
	calls int
}

func (c *cancelAfterFirstErrContext) Err() error {
	if c.calls++; c.calls > 1 {
		return context.Canceled
	}
	return nil
}

func mustWriteNFO(t *testing.T, nfo *Movie) string {
	t.Helper()
	fs := afero.NewMemMapFs()
	require.NoError(t, NewGenerator(fs, &Config{}).WriteNFO(nfo, "/test.nfo"))
	data, err := afero.ReadFile(fs, "/test.nfo")
	require.NoError(t, err)
	return string(data)
}

func taglineTestMovie() *models.Movie {
	return &models.Movie{ID: "IPX-535", Title: "Beautiful Day", Maker: "Idea Pocket", Actresses: []models.Actress{
		{FirstName: "Momo", LastName: "Sakura", JapaneseName: "桜空もも"}, {FirstName: "Test", LastName: "Actress"},
	}}
}

func TestGenerateOptionsAndMergeTranslations(t *testing.T) {
	for _, inc := range []bool{true, false} {
		fs := afero.NewMemMapFs()
		g := NewGenerator(fs, &Config{FilenameTemplate: "<ID>.nfo", FirstNameOrder: true, IncludeActressImages: inc})
		m := &models.Movie{ID: "ABC-123", DisplayTitle: "Toggle Test", Poster: models.PosterState{CoverURL: testPosterThumb}, Actresses: []models.Actress{{FirstName: "Yui", LastName: "Hatano", ThumbURL: testActressThumb, Verified: true}}}
		require.NoError(t, g.Generate(context.Background(), m, "/output", "", "", nil))
		raw, err := afero.ReadFile(fs, "/output/ABC-123.nfo")
		require.NoError(t, err)
		assert.True(t, strings.Contains(string(raw), testPosterThumb) && strings.Contains(string(raw), testActressThumb) == inc)
	}

	scraped := &models.Movie{ID: "IPX-123", ContentID: "ipx00123", Title: "Scraped Title", Poster: models.PosterState{CroppedPosterURL: "/api/v1/temp/posters/job/IPX-123.jpg"}, Translations: []models.MovieTranslation{{Language: "en", Title: "English Title"}}}
	existing := &models.Movie{ID: "IPX-123", ContentID: "ipx00123", Title: "NFO Title", Poster: models.PosterState{CroppedPosterURL: "/old/nfo.jpg"}, Translations: []models.MovieTranslation{{Language: "zh", Title: "Chinese Title"}}}
	merged, err := MergeMovieMetadataWithOptions(scraped, existing, PreferNFO, true)
	require.True(t, err == nil && len(merged.Merged.Translations) == 2)
	assert.Equal(t, []string{"en", "zh", "merged", "/api/v1/temp/posters/job/IPX-123.jpg", "scraper"}, []string{merged.Merged.Translations[0].Language, merged.Merged.Translations[1].Language, merged.Provenance["Translations"].Source, merged.Merged.Poster.CroppedPosterURL, merged.Provenance["CroppedPosterURL"].Source})
	preserved, err := MergeMovieMetadataWithOptions(scraped, &models.Movie{ID: "IPX-123", ContentID: "ipx00123", Title: "NFO Title"}, PreferNFO, false)
	require.True(t, err == nil && len(preserved.Merged.Translations) == 1)
	assert.Equal(t, []string{"en", "scraper"}, []string{preserved.Merged.Translations[0].Language, preserved.Provenance["Translations"].Source})

	assert.Nil(t, ConfigFromAppConfig(nil, NFONameConfig{}))
	cfg := &config.Config{Metadata: config.MetadataConfig{NFO: config.NFOConfig{Feature: config.NFOFeatureConfig{UseCreditedName: true}, Format: config.NFOFormatConfig{FilenameTemplate: "{id}", FirstNameOrder: true}}}}
	res := ConfigFromAppConfig(cfg, NFONameConfigFromAppConfig(cfg))
	require.NotNil(t, res)
	assert.Equal(t, []any{"{id}", true, true}, []any{res.FilenameTemplate, res.FirstNameOrder, res.UseCreditedName})
}

func TestWriteNFO_AtomicErrorsAndEscaping(t *testing.T) {
	const old = "<movie><id>OLD</id></movie>"
	for _, tc := range []struct {
		wantErr             string
		existing, checkTemp bool
		hook                hookFs
	}{
		{"failed to write NFO file", true, false, hookFs{writeErr: errors.New("disk full")}},
		{"failed to close NFO file", true, true, hookFs{closeErr: errors.New("close failed")}},
		{"failed to replace NFO file", true, true, hookFs{renameErr: errors.New("rename failed")}},
		{"failed to write NFO file", false, false, hookFs{writeErr: errors.New("disk full")}},
	} {
		base := afero.NewMemMapFs()
		if tc.existing {
			require.NoError(t, afero.WriteFile(base, "/out/IPX-123.nfo", []byte(old), 0o644))
		}
		h := tc.hook
		h.Fs = base
		require.ErrorContains(t, NewGenerator(&h, &Config{}).WriteNFO(&Movie{ID: "NEW"}, "/out/IPX-123.nfo"), tc.wantErr)
		if tc.existing {
			data, _ := afero.ReadFile(base, "/out/IPX-123.nfo")
			assert.Equal(t, old, string(data))
		}
		if tc.checkTemp {
			entries, _ := afero.ReadDir(base, "/out")
			assert.Len(t, entries, 1)
		}
	}
	gen := NewGenerator(afero.NewMemMapFs(), &Config{})
	gen.encodeFunc = func(io.Writer, *Movie) error { return errors.New("injected encode failure") }
	require.ErrorContains(t, gen.WriteNFO(&Movie{Title: "test"}, "/test.nfo"), "injected encode failure")

	osGen, doc := NewGenerator(afero.NewOsFs(), defaultConfig()), &Movie{Title: "Test", ID: "TEST-001"}
	if runtime.GOOS != "windows" {
		assert.ErrorContains(t, osGen.WriteNFO(doc, "/dev/null/subdir/test.nfo"), "failed to create output directory")
		if os.Getuid() != 0 {
			ro := filepath.Join(t.TempDir(), "readonly")
			require.NoError(t, os.Mkdir(ro, 0555))
			t.Cleanup(func() { _ = os.Chmod(ro, 0755) })
			assert.ErrorContains(t, osGen.WriteNFO(doc, filepath.Join(ro, "test.nfo")), "failed to create NFO file")
		}
	}

	for _, tc := range []struct {
		movie              *Movie
		contains, excludes []string
	}{
		{&Movie{Title: `Test "Quote" 'Apostrophe' <Tag> & Ampersand`, Plot: `She said "hello" & he didn't <3 it`, Studio: `Studio's "Best" & <Co>`}, []string{`"Quote"`, `'Apostrophe'`, `didn't`, `Studio's`, `&lt;Tag&gt;`, `&amp; Ampersand`, `&lt;3`}, []string{`&#34;`, `&#39;`}},
		{&Movie{Title: `Literal &#34; in source`}, []string{`&amp;#34;`}, nil},
		{&Movie{Title: `He said "hi"`, Thumb: []Thumb{{Aspect: "poster", Preview: `Bob"s preview`, Value: `He said "hi"`}}, Ratings: ratings{Rating: []rating{{Name: `Mary's rating`, Value: 9.5}}}}, []string{`He said "hi"`, `preview="Bob&#34;s preview"`, `name="Mary&#39;s rating"`}, []string{`Bob"s preview`, `Mary's rating`}},
	} {
		out := mustWriteNFO(t, tc.movie)
		for _, s := range tc.contains {
			assert.Contains(t, out, s)
		}
		for _, s := range tc.excludes {
			assert.NotContains(t, out, s)
		}
	}

	for _, tc := range [][2]string{
		{`<title>He said &#34;hi&#34;</title>`, `<title>He said "hi"</title>`}, {`<plot>didn&#39;t</plot>`, `<plot>didn't</plot>`},
		{`<genre name="Bob&#34;s"></genre>`, `<genre name="Bob&#34;s"></genre>`}, {`<genre name="Mary&#39;s"></genre>`, `<genre name="Mary&#39;s"></genre>`},
		{`<?xml version="1.0" encoding="UTF-8"?><r>&#34;</r>`, `<?xml version="1.0" encoding="UTF-8"?><r>"</r>`},
		{`<tag attr="a>b">x&#34;y</tag>`, `<tag attr="a>b">x"y</tag>`}, {`<empty/>&#34;`, `<empty/>"`},
		{`<title>plain text</title>`, `<title>plain text</title>`}, {`<r>&#3</r>`, `<r>&#3</r>`}, {`<r>&amp; &#34;</r>`, `<r>&amp; "</r>`},
	} {
		assert.Equal(t, tc[1], unescapeQuotesInText(tc[0]))
	}

	var buf bytes.Buffer
	require.NoError(t, writeNFOXML(&buf, &Movie{Title: "test"}))
	for _, tc := range []struct {
		rem  int
		want string
	}{{0, "failed to write XML header"}, {len(xml.Header), "failed to encode NFO"}, {buf.Len() - 1, "failed to write final newline"}} {
		require.ErrorContains(t, writeNFOXML(&failAfterNWriter{tc.rem}, &Movie{Title: "test"}), tc.want)
	}
}

func TestNFOFilenameFallbackAndBadTemplates(t *testing.T) {
	for _, tc := range [][3]string{{" ?* .. ", " SAFE/001?* ", "SAFE-001"}, {" ?* .. ", " ?* .. ", "metadata"}, {".nfo", " SAFE\\001?* ", "SAFE-001"}, {".NFO", " ?* .. ", "metadata"}} {
		for _, perFile := range []bool{false, true} {
			fs, cfg := afero.NewMemMapFs(), &Config{FilenameTemplate: tc[0], PerFile: perFile}
			movie := &models.Movie{ID: tc[1], DisplayTitle: "A & B <original>"}
			want := tc[2] + ".nfo"
			if perFile {
				want = tc[2] + "-pt2.nfo"
			}
			resolved := ResolveNFOFilename(template.NewEngine(), movie, cfg.ToNFONameConfig(true, "-pt2", 2))
			require.True(t, resolved == want && filepath.Base(resolved) == resolved && !strings.ContainsAny(resolved, `/\`))
			root := t.TempDir()
			outDir := filepath.Join(root, "sidecars")
			require.NoError(t, NewGenerator(fs, cfg).Generate(context.Background(), movie, outDir, "-pt2", "", []string{"preserved tag"}))
			entries, _ := afero.ReadDir(fs, outDir)
			parent, _ := afero.ReadDir(fs, root)
			require.True(t, len(entries) == 1 && entries[0].Name() == resolved && !entries[0].IsDir() && len(parent) == 1 && parent[0].Name() == "sidecars")
			data, _ := afero.ReadFile(fs, filepath.Join(outDir, resolved))
			var d Movie
			require.NoError(t, xml.Unmarshal(data, &d))
			require.Equal(t, []any{"movie", movie.ID, movie.DisplayTitle, []string{"preserved tag"}}, []any{d.XMLName.Local, d.ID, d.Title, d.Tags})
		}
	}

	fs := afero.NewMemMapFs()
	assert.Error(t, NewGenerator(fs, &Config{FilenameTemplate: badNestedTemplate}).Generate(context.Background(), &models.Movie{ID: "BAD-001", ContentID: "b1", DisplayTitle: "Bad Template"}, "/output", "", "", nil))
	p, err := NewGenerator(fs, &Config{FirstNameOrder: true}).ResolveAndGenerate(context.Background(), &models.Movie{ID: "SKIP-001", ContentID: "s1", DisplayTitle: "Skip"}, "/out", NFONameConfig{FilenameTemplate: badNestedTemplate}, "", nil)
	require.True(t, err == nil && p == "" && ResolveNFOFilename(template.NewEngine(), &models.Movie{ID: "FALL-001"}, NFONameConfig{FilenameTemplate: badNestedTemplate}) == "FALL-001.nfo")
}

func TestMovieToNFOActorsTagsAndVideo(t *testing.T) {
	ctx, fs := context.Background(), afero.NewMemMapFs()
	nfo, _ := NewGenerator(fs, &Config{FirstNameOrder: true, IncludeOriginalPath: true}).movieToNFO(ctx, &models.Movie{ID: "OP-001", ContentID: "op1", OriginalFileName: "original_file.mp4"}, "", "", 0, false, nil)
	assert.Equal(t, "original_file.mp4", nfo.OriginalPath)
	nfo, _ = NewGenerator(fs, &Config{FirstNameOrder: true}).movieToNFO(ctx, &models.Movie{ID: "RY-001", ContentID: "ry1", ReleaseYear: 2023}, "", "", 0, false, nil)
	assert.Equal(t, []any{2023, ""}, []any{nfo.Year, nfo.ReleaseDate})
	nfo, _ = NewGenerator(fs, &Config{FirstNameOrder: true, Credits: []string{"Writer A", "Writer B"}}).movieToNFO(ctx, &models.Movie{ID: "CR-001", DisplayTitle: "Test"}, "", "", 0, false, nil)
	assert.Equal(t, "Writer A, Writer B", nfo.Credits)
	nfo, _ = NewGenerator(fs, &Config{FirstNameOrder: true, Tag: []string{"Featured: <TITEL>", "Kept"}}).movieToNFO(ctx, taglineTestMovie(), "", "", 0, false, nil)
	assert.True(t, !strings.Contains(strings.Join(nfo.Tags, ","), "Featured:") && strings.Contains(strings.Join(nfo.Tags, ","), "Kept"))

	shots := make([]string, 15)
	for i := range shots {
		shots[i] = "https://example.com/screenshot.jpg"
	}
	nfo, _ = NewGenerator(afero.NewOsFs(), defaultConfig()).movieToNFO(ctx, &models.Movie{ID: "SCR-001", Title: "Many Screenshots", Screenshots: shots}, "", "", 0, false, nil)
	require.True(t, nfo.Fanart != nil && len(nfo.Fanart.Thumbs) == 15)

	trl, cfgOff := &models.Movie{ID: "TRL-001", Title: "No Trailer", TrailerURL: "https://example.com/trailer.mp4"}, defaultConfig()
	cfgOff.IncludeTrailer = false
	n1, _ := NewGenerator(afero.NewOsFs(), cfgOff).movieToNFO(ctx, trl, "", "", 0, false, nil)
	n2, _ := NewGenerator(afero.NewOsFs(), defaultConfig()).movieToNFO(ctx, trl, "", "", 0, false, nil)
	assert.Equal(t, []string{"", trl.TrailerURL}, []string{n1.Trailer, n2.Trailer})

	assert.Equal(t, []actor{{Name: "Actress A"}}, NewGenerator(fs, &Config{FirstNameOrder: true}).buildActors([]models.Actress{{DMMID: 10, FirstName: "Actress", LastName: "A"}, {DMMID: 10, FirstName: "Actress", LastName: "A Duplicate"}}))
	assert.Equal(t, "Actress", NewGenerator(fs, &Config{FirstNameOrder: true, AddGenericRole: true}).buildActors([]models.Actress{{FirstName: "Actress", LastName: "A"}})[0].Role)
	assert.Equal(t, "日本名", NewGenerator(fs, &Config{FirstNameOrder: true, AltNameRole: true}).buildActors([]models.Actress{{FirstName: "Actress", LastName: "A", JapaneseName: "日本名"}})[0].Role)
	tags, _ := NewGenerator(fs, &Config{FirstNameOrder: true, ActressAsTag: true}).mergeTags(ctx, nil, []actor{{Name: "Actress A"}}, nil)
	assert.Contains(t, tags, "Actress A")

	gen := NewGenerator(nil, &Config{IncludeStreamDetails: true})
	i1, f1 := gen.analyzeVideo(ctx, "/nonexistent/video.mp4")
	gen.mediaInfoAnalyze = func(context.Context, string) (*mediainfo.VideoInfo, error) { return nil, nil }
	i2, f2 := gen.analyzeVideo(ctx, "/fake/path.mp4")
	gen.mediaInfoAnalyze = func(context.Context, string) (*mediainfo.VideoInfo, error) { return &mediainfo.VideoInfo{}, nil }
	i3, f3 := gen.analyzeVideo(ctx, "/fake/path.mp4")
	gen.mediaInfoAnalyze = func(context.Context, string) (*mediainfo.VideoInfo, error) {
		t.Fatal("should not run")
		return nil, nil
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	i4, f4 := gen.analyzeVideo(cctx, "/fake/path.mp4")
	assert.True(t, i1 == nil && f1 == nil && i2 == nil && f2 == nil && i3 != nil && f3 == nil && i4 == nil && f4 == nil)

	avi, err := mediainfo.Analyze(t.Context(), filepath.Join("testdata", "native-black-silence.avi"))
	require.NoError(t, err)
	sd := videoInfoToStreamDetails(avi)
	require.True(t, sd != nil && len(sd.Video) == 1 && len(sd.Audio) == 1)
	require.Equal(t, []any{"mjpeg", 32, 24, 1, "pcm", 1}, []any{sd.Video[0].Codec, sd.Video[0].Width, sd.Video[0].Height, sd.Video[0].DurationInSeconds, sd.Audio[0].Codec, sd.Audio[0].Channels})
	require.InDelta(t, 4.0/3, sd.Video[0].Aspect, 0.00001)

	calls := 0
	gen = NewGenerator(fs, &Config{Tagline: "<RESOLUTION>", IncludeStreamDetails: true, FirstNameOrder: true})
	gen.mediaInfoAnalyze = func(context.Context, string) (*mediainfo.VideoInfo, error) {
		calls++
		return &mediainfo.VideoInfo{VideoCodec: "h264", Width: 1920, Height: 1080}, nil
	}
	nfo, err = gen.movieToNFO(ctx, taglineTestMovie(), "/fake/path.mp4", "", 0, false, nil)
	require.True(t, err == nil && calls == 1 && nfo.Tagline == "1080p" && nfo.FileInfo != nil && nfo.FileInfo.StreamDetails != nil && len(nfo.FileInfo.StreamDetails.Video) == 1)
}

func TestCancellationResolveFindAndSetString(t *testing.T) {
	fs := afero.NewMemMapFs()
	dlCtx, cancelDL := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancelDL()
	n, err := NewGenerator(fs, &Config{Tag: []string{"<ID>"}, FirstNameOrder: true}).movieToNFO(dlCtx, taglineTestMovie(), "", "", 0, false, nil)
	assert.True(t, err != nil && n == nil)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	p, err := NewGenerator(fs, &Config{Tagline: "<ID>", FirstNameOrder: true}).ResolveAndGenerate(ctx, taglineTestMovie(), "/out", NFONameConfig{FilenameTemplate: "<ID>"}, "", nil)
	assert.True(t, err != nil && p == "")
	assert.Error(t, NewGenerator(fs, &Config{Tagline: "<ID>", PerFile: true, FirstNameOrder: true, FilenameTemplate: "<ID>"}).Generate(ctx, taglineTestMovie(), "/out", "", "", nil))

	g, m := NewGenerator(fs, &Config{FirstNameOrder: true}), taglineTestMovie()
	m.Title = strings.Repeat("a", 16*1024)
	tmplCtx := g.movieTemplateContext(context.Background(), m, "", "", 0, false)
	r, err := g.renderConfiguredText(context.Background(), tmplCtx, "tagline", strings.Repeat("<TITLE>", 1000))
	assert.True(t, err == nil && r == "")
	r, err = g.renderConfiguredText(&cancelAfterFirstErrContext{Context: context.Background()}, tmplCtx, "tagline", "<ID>")
	assert.True(t, errors.Is(err, context.Canceled) && r == "")

	movie, titled := &models.Movie{ID: "ABC-123"}, &models.Movie{ID: "ABC-123", Title: "Test Title"}
	for _, tc := range []struct {
		vfp, want string
		m         *models.Movie
		cfg       NFONameConfig
		legacy    int
	}{
		{"", "/movies/ABC-123.nfo", movie, NFONameConfig{FilenameTemplate: "<ID>.nfo"}, 0},
		{"", "/movies/[ABC-123] Test Title.nfo", titled, NFONameConfig{FilenameTemplate: "[<ID>] <Title>.nfo"}, 1},
		{"/movies/ABC-123-pt1.mp4", "/movies/ABC-123-pt1.nfo", movie, NFONameConfig{FilenameTemplate: "<ID>.nfo", PerFile: true, IsMultiPart: true, PartSuffix: "-pt1"}, 1},
		{"/movies/ABC-123-pt1.mp4", "/movies/ABC-123.nfo", movie, NFONameConfig{FilenameTemplate: "<ID>.nfo", IsMultiPart: true, PartSuffix: "-pt1"}, 0},
		{"/movies/ABC-123-pt1.mp4", "/movies/[ABC-123] Test Title-pt1.nfo", titled, NFONameConfig{FilenameTemplate: "[<ID>] <Title>.nfo", PerFile: true, IsMultiPart: true, PartSuffix: "-pt1"}, 2},
	} {
		rp, l := ResolveNFOPath("/movies", tc.m, tc.cfg, tc.vfp, nil)
		assert.True(t, filepath.ToSlash(rp) == tc.want && len(l) == tc.legacy)
	}
	for _, tc := range []struct {
		file, vfp, want string
		cfg             NFONameConfig
	}{
		{"/movies/ABC-123.nfo", "", "/movies/ABC-123.nfo", NFONameConfig{FilenameTemplate: "<ID>.nfo"}},
		{"/movies/ABC-123.nfo", "", "/movies/ABC-123.nfo", NFONameConfig{FilenameTemplate: "[<ID>].nfo"}},
		{"", "", "", NFONameConfig{FilenameTemplate: "<ID>.nfo"}},
		{"/movies/ABC-123-pt1.nfo", "/movies/ABC-123-pt1.mp4", "/movies/ABC-123-pt1.nfo", NFONameConfig{FilenameTemplate: "<ID>.nfo", PerFile: true, IsMultiPart: true, PartSuffix: "-pt1"}},
		{"/movies/[IPX-535] New.nfo", "/movies/[IPX-535] New.mp4", "/movies/[IPX-535] New.nfo", NFONameConfig{FilenameTemplate: "[<ID>] <TITLE>.nfo"}},
		{"/movies/B.nfo", "/movies/A.mp4", "", NFONameConfig{FilenameTemplate: "[<ID>] <TITLE>.nfo"}},
	} {
		f2 := afero.NewMemMapFs()
		_ = f2.MkdirAll("/movies", 0755)
		if tc.file != "" {
			_ = afero.WriteFile(f2, tc.file, []byte("<nfo/>"), 0644)
		}
		assert.Equal(t, tc.want, filepath.ToSlash(findNFOFile(f2, "/movies", movie, tc.cfg, tc.vfp, nil)))
	}

	var doc Movie
	require.NoError(t, xml.Unmarshal([]byte(`<movie><set><overview>Extra</overview><name>Real Series</name></set></movie>`), &doc))
	assert.Equal(t, "Real Series", string(doc.Set))
	require.NoError(t, SetString("").MarshalXML(xml.NewEncoder(&failAfterNWriter{}), xml.StartElement{Name: xml.Name{Local: "set"}}))
	for _, in := range []string{"<set><", "<set><bad><nested></name></set>", "<set><name><unclosed></name></set>"} {
		var s SetString
		d := xml.NewDecoder(bytes.NewReader([]byte(in)))
		_, _ = d.Token()
		require.Error(t, s.UnmarshalXML(d, xml.StartElement{Name: xml.Name{Local: "set"}}))
	}

	f3 := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(f3, "/media/EXISTING-001.nfo", []byte("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<movie>\n  <id>EXISTING-001</id>\n  <title>Existing Title</title>\n</movie>"), 0644))
	res := NewGenerator(f3, &Config{FirstNameOrder: true, TemplateEngine: template.NewEngine()}).MergeWithExistingNFO(&models.Movie{ID: "EXISTING-001", Title: "Scraped Title"}, MergeWithExistingOptions{Match: models.FileMatchInfo{Path: "/media/EXISTING-001.mp4"}, PreserveNFO: true})
	assert.Equal(t, []any{true, "Existing Title", "", "test name", "", ""}, []any{res.Merged, res.Movie.Title, res.Movie.DisplayTitle, normalizeActressNameForDedup("  Test   Name  "), normalizeActressNameForDedup(""), normalizeActressNameForDedup("   ")})
}

func BenchmarkNFOGenerate(b *testing.B) {
	gen, rd := NewGenerator(afero.NewMemMapFs(), defaultConfig()), time.Date(2023, 5, 15, 0, 0, 0, 0, time.UTC)
	movie := &models.Movie{
		ID: "IPX-123", ContentID: "ipx00123", Title: "Test Movie Title", OriginalTitle: "テストムービータイトル",
		Description: "This is a comprehensive test movie description for benchmark testing.", ReleaseDate: &rd,
		Runtime: 150, Director: "Test Director", Maker: "Test Studio", Label: "Test Label", Series: "Test Series", RatingScore: 8.7, RatingVotes: 250,
		Actresses: []models.Actress{{FirstName: "Yui", LastName: "Hatano", JapaneseName: "波多野結衣"}, {FirstName: "Momo", LastName: "Sakura", JapaneseName: "桜空もも"}, {FirstName: "Aika", LastName: "Yumeno", JapaneseName: "夢乃あいか"}, {FirstName: "Mia", LastName: "Nanasawa", JapaneseName: "七沢みあ"}, {FirstName: "Sora", LastName: "Amakawa", JapaneseName: "天川そら"}},
		Genres:    []models.Genre{{Name: "Drama"}, {Name: "Romance"}, {Name: "4HR+"}, {Name: "Big Tits"}, {Name: "Beautiful Girl"}, {Name: "Slender"}, {Name: "Creampie"}, {Name: "Blowjob"}, {Name: "Threesome"}, {Name: "Digital Mosaic"}},
	}
	b.ResetTimer()
	for range b.N {
		if err := gen.Generate(context.Background(), movie, "/tmp/benchmark/test.nfo", "", "/tmp/benchmark/IPX-123.mp4", nil); err != nil {
			b.Fatalf("Generate failed: %v", err)
		}
	}
}

func TestParseNFO_FixturesAndHelpers(t *testing.T) {
	res, err := ParseNFO(afero.NewOsFs(), "../../testdata/nfo/complete.nfo")
	require.True(t, err == nil && res != nil && res.Movie != nil)
	m := res.Movie
	assert.Equal(t, []any{
		"Complete Test Movie", "完全なテスト映画", "Complete Test Movie", "IPX-123", "IPX-123",
		"This is a complete test movie with all metadata fields populated for comprehensive testing.",
		120, 2024, 8.5, 1250, "Test Director", "Test Maker", "Test Label", "Test Series",
		"https://example.com/poster.jpg", "https://example.com/trailer.mp4", "IPX-123-original.mp4",
	}, []any{
		m.Title, m.OriginalTitle, res.NFOTitle, m.ID, m.ContentID, m.Description,
		m.Runtime, m.ReleaseYear, m.RatingScore, m.RatingVotes, m.Director, m.Maker, m.Label, m.Series,
		m.Poster.CoverURL, m.TrailerURL, m.OriginalFileName,
	})
	require.True(t, m.ReleaseDate != nil && m.ReleaseDate.UTC().Equal(time.Date(2024, 1, 15, 0, 0, 0, 0, time.UTC)) && len(m.Actresses) == 2 && len(m.Genres) == 3 && len(m.Screenshots) == 3)
	assert.Equal(t, []string{"Yui", "Hatano", "波多野結衣", "https://example.com/actress1.jpg", "Ai", "Sayama", "佐山愛"}, []string{m.Actresses[0].FirstName, m.Actresses[0].LastName, m.Actresses[0].JapaneseName, m.Actresses[0].ThumbURL, m.Actresses[1].FirstName, m.Actresses[1].LastName, m.Actresses[1].JapaneseName})
	for _, g := range []string{"Drama", "Romance", "Comedy"} {
		assert.Contains(t, []string{m.Genres[0].Name, m.Genres[1].Name, m.Genres[2].Name}, g)
	}
	assert.Contains(t, m.Screenshots, "https://example.com/screenshot1.jpg")

	_, err = ParseNFO(afero.NewOsFs(), "../../testdata/nfo/nonexistent.nfo")
	assert.ErrorContains(t, err, "failed to read NFO file")
	res, err = ParseNFO(afero.NewOsFs(), "../../testdata/nfo/empty_fields.nfo")
	require.True(t, err == nil && res != nil && res.Movie.ReleaseDate != nil)
	assert.Equal(t, []any{"Movie With Empty Fields", "IPX-456", "", "", "", 2024, time.Month(6)}, []any{res.Movie.Title, res.Movie.ID, res.Movie.Description, res.Movie.Director, res.Movie.Maker, res.Movie.ReleaseDate.Year(), res.Movie.ReleaseDate.Month()})

	mv, warnings := nfoToMovie(&Movie{Title: "Test Movie", Ratings: ratings{Rating: []rating{{Name: "imdb", Max: 10, Value: 7.5, Votes: 100}, {Name: "themoviedb", Max: 10, Value: 8.0, Votes: 200}}}})
	assert.True(t, len(warnings) == 0 && mv.RatingScore == 7.5 && mv.RatingVotes == 100)
	parsed, err := parseDate("2024-01-15T10:30:00Z")
	require.True(t, err == nil && parsed.Year() == 2024)
	_, err = parseDate("")
	assert.Error(t, err)

	for _, tt := range []struct {
		f, l, j string
		in      actor
	}{
		{"Suzumori", "Remu", "涼森れむ", actor{Name: "涼森れむ", AltName: "Suzumori Remu", Role: "Actress"}},
		{"Yui", "Hatano", "波多野結衣", actor{Name: "Yui Hatano", Role: "波多野結衣"}},
		{"Hatano", "Yui", "波多野結衣", actor{Name: "Yui Hatano", AltName: "Hatano Yui", Role: "波多野結衣"}},
		{"", "", "涼森れむ", actor{Name: "涼森れむ"}}, {"Yui", "Hatano", "", actor{Name: "Yui Hatano"}},
		{"Remu", "Suzumori", "涼森 れむ", actor{Name: "涼森れむ", AltName: "Remu Suzumori", Role: "涼森 れむ"}},
		{"Yui", "Hatano", "波多野結衣", actor{Name: "Yui Hatano ", Role: "波多野結衣"}},
		{"Madonna", "", "マドンナ", actor{Name: "Madonna", Role: "マドンナ"}},
		{"Yui", "Hatano", "波多野結衣", actor{Name: "Yui Hatano", AltName: "波多野結衣"}},
		{"Remu", "Suzumori", "涼森 れむ", actor{Name: "Remu Suzumori", AltName: "涼森れむ", Role: "涼森 れむ"}},
		{"", "", "涼森 れむ", actor{Name: "涼森れむ", AltName: "涼森 れむ"}},
		{"Hatano", "Yui", "", actor{Name: "Yui Hatano", AltName: "Hatano Yui"}},
	} {
		a := parseActorToActress(tt.in)
		assert.Equal(t, []string{tt.f, tt.l, tt.j}, []string{a.FirstName, a.LastName, a.JapaneseName})
	}
	for _, tc := range [][3]string{
		{"  手書きの題名！  ", "", "手書きの題名！"}, {"  [OTHER-002] Imported title!  ", "ABC-001", "[OTHER-002] Imported title!"},
		{"  A manually edited title.  ", "ABC-001", "A manually edited title."}, {"  [abc-001] 題名  ", "ABC-001", "題名"},
		{"  ABC-001 - Imported title  ", "abc-001", "Imported title"},
	} {
		require.Equal(t, tc[2], stripCodePrefix(tc[0], tc[1]))
	}
}
