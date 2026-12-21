package organizer

import (
	"context"
	"errors"
	"testing"

	"github.com/javinizer/javinizer-go/internal/template"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
)

type organizeFixture struct {
	fs       afero.Fs
	cfg      *Config
	linker   *mockLinker
	strategy *organizeStrategy
}

func newOrganizeFixture(t *testing.T, opts ...func(*organizeFixture)) *organizeFixture {
	t.Helper()
	f := &organizeFixture{
		fs:     afero.NewMemMapFs(),
		cfg:    &Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true},
		linker: &mockLinker{},
	}
	for _, opt := range opts {
		opt(f)
	}
	f.strategy = newOrganizeStrategy(f.fs, f.cfg, nil, f.linker)
	return f
}

func (f *organizeFixture) seedFile(t *testing.T, path string, data ...byte) {
	t.Helper()
	if len(data) == 0 {
		data = []byte("video")
	}
	require.NoError(t, afero.WriteFile(f.fs, path, data, 0o644))
}

func defaultOrganizePlan(linkMode LinkMode, moveFiles bool) *OrganizePlan {
	return &OrganizePlan{
		SourcePath: "/source/ABC-123.mp4",
		TargetDir:  "/dest/ABC-123",
		TargetPath: "/dest/ABC-123/ABC-123.mp4",
		TargetFile: "ABC-123.mp4",
		WillMove:   true,
		moveFiles:  moveFiles,
		LinkMode:   linkMode,
		Conflicts:  []PlanConflict{},
	}
}

type hookEngine struct {
	execFn         func(tmpl string, ctx *template.Context) (string, error)
	execMaxBytesFn func(tmpl string, ctx *template.Context, maxBytes int) (string, error)
}

func (e *hookEngine) Execute(tmpl string, ctx *template.Context) (string, error) {
	if e.execFn != nil {
		return e.execFn(tmpl, ctx)
	}
	return template.NewEngine().Execute(tmpl, ctx)
}

func (e *hookEngine) ExecuteWithContext(_ context.Context, tmpl string, ctx *template.Context) (string, error) {
	return e.Execute(tmpl, ctx)
}

func (e *hookEngine) ExecuteWithMaxBytes(tmpl string, ctx *template.Context, maxBytes int) (string, error) {
	if e.execMaxBytesFn != nil {
		return e.execMaxBytesFn(tmpl, ctx, maxBytes)
	}
	return template.NewEngine().ExecuteWithMaxBytes(tmpl, ctx, maxBytes)
}

func (e *hookEngine) TruncateTitle(title string, _ int) string      { return title }
func (e *hookEngine) TruncateTitleBytes(title string, _ int) string { return title }
func (e *hookEngine) ValidatePathLength(_ string, _ int) error      { return nil }
func (e *hookEngine) ValidateTags(_ string) error                   { return nil }

func newErrEngine(msg string) *hookEngine {
	err := errors.New(msg)
	return &hookEngine{
		execFn:         func(string, *template.Context) (string, error) { return "", err },
		execMaxBytesFn: func(string, *template.Context, int) (string, error) { return "", err },
	}
}
