package movie

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/poster"
)

type stubPosterGen struct {
	id string
}

func (s *stubPosterGen) GeneratePoster(context.Context, string, *models.Movie) error {
	return nil
}

func (s *stubPosterGen) CleanupJob(string) error {
	return nil
}

func TestMovieDeps_LiveHotReloadGetters(t *testing.T) {
	dirs := []string{"/initial"}
	first := &stubPosterGen{id: "first"}
	second := &stubPosterGen{id: "second"}
	var pg poster.PosterGenerator = first

	deps := NewMovieDeps(nil,
		func(d *MovieDeps) { d.AllowedDirs = []string{"/static"} },
		func(d *MovieDeps) { d.AllowedDirsFn = func() []string { return dirs } },
		func(d *MovieDeps) { d.PosterGen = &stubPosterGen{id: "static"} },
		WithPosterGenFn(func() poster.PosterGenerator { return pg }),
	)

	assert.Equal(t, []string{"/initial"}, deps.getAllowedDirs())
	assert.Same(t, first, deps.getPosterGen())

	dirs = []string{"/reloaded"}
	pg = second

	assert.Equal(t, []string{"/reloaded"}, deps.getAllowedDirs())
	assert.Same(t, second, deps.getPosterGen())
}
