package batch

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Handler level: an outstanding crop witness for the same poster fences the
// crop endpoint with a 409 until the witness is reconciled.
func TestPosterCrop_FencedByOutstandingCropWitness(t *testing.T) {
	_, job, router := cropJobFixture(t, "FENCE-001")
	witnessDir := filepath.Join("data/temp/posters", job.GetID())
	require.NoError(t, os.MkdirAll(witnessDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(witnessDir, ".crop-FENCE-001.crop-old.json"),
		[]byte(`{"poster_id":"FENCE-001","result_id":"res","stage_id":"FENCE-001.crop-old","cropped_url":"x","prev_revision":0}`), 0o644))

	w := postCrop(t, router, job, "FENCE-001", contracts.PosterCropRequest{X: 10, Y: 10, Width: 200, Height: 200})
	require.Equal(t, 409, w.Code, "body: %s", w.Body.String())
	assert.Contains(t, w.Body.String(), "crop witness")
}

// codex P2: a NON-absence read error on the canonical full-size source must
// abort the crop (409) rather than silently falling back to the cropped leg
// while the UI measured coordinates against full size.
func TestPosterCrop_StagingSourceReadError(t *testing.T) {
	deps, job, router := cropJobFixture(t, "RDERR-1")
	deps.Fs = &brokenFS{Fs: deps.GetFs(), failOpen: func(n string) bool {
		return strings.HasSuffix(n, "-full.jpg")
	}}
	w := postCrop(t, router, job, "RDERR-1", contracts.PosterCropRequest{X: 0, Y: 0, Width: 100, Height: 100})
	require.Equal(t, 409, w.Code, "body: %s", w.Body.String())
	assert.Contains(t, w.Body.String(), "staging source")
}
