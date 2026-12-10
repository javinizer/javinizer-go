package canine

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type goldenVector struct {
	Raw          string    `json:"raw"`
	Gold         string    `json:"gold"`
	Pred         string    `json:"pred"`
	Span         [2]int    `json:"span"`
	PrefixIdx    int       `json:"prefix_idx"`
	StripIdx     int       `json:"strip_idx"`
	AbstainScore float32   `json:"abstain_score"`
	BestScore    float32   `json:"best_score"`
	PrefixTop3   []float32 `json:"prefix_logits_top3"`
	StripLogits  []float32 `json:"strip_logits"`
}

func TestAssembleAndCanonical(t *testing.T) {
	assert.Equal(t, "HM-009", Assemble("HM 09", "", -1))
	assert.Equal(t, "AGAV-058", Assemble("agav00058", "", 2))
	assert.Equal(t, "T38-065", Assemble("T38065", "", 0))
	assert.Equal(t, "T28-631", Assemble("T-28631", "", 0))
	assert.Equal(t, "1000-GIRI-130225-SAYA", Assemble("1000-GIRI-130225-SAYA", "1000-GIRI", 0))
	assert.Equal(t, "CARIB-050317-423", Assemble("050317-423", "CARIB", 0))
	assert.Equal(t, "FC-2-1178700", Canonical("FC2-PPV-1178700"))
}

func TestLoadErrors(t *testing.T) {
	_, err := Load(filepath.Join(t.TempDir(), "missing.safetensors"))
	require.Error(t, err)

	shortPath := filepath.Join(t.TempDir(), "short.safetensors")
	require.NoError(t, os.WriteFile(shortPath, []byte("short"), 0600))
	_, err = Load(shortPath)
	require.Error(t, err)

	badHdrPath := filepath.Join(t.TempDir(), "badhdr.safetensors")
	require.NoError(t, os.WriteFile(badHdrPath, []byte{0xff, 0xff, 0, 0, 0, 0, 0, 0, '{', '}'}, 0600))
	_, err = Load(badHdrPath)
	require.Error(t, err)
}

func TestLoadCached(t *testing.T) {
	modelPath := os.Getenv("CANINE_MODEL_PATH")
	if modelPath == "" {
		t.Skip("CANINE_MODEL_PATH not set")
	}

	// Copy the safetensors file to a temp location to test hit reuse and mtime invalidation.
	raw, err := os.ReadFile(modelPath)
	require.NoError(t, err)
	tmpPath := filepath.Join(t.TempDir(), "cached.safetensors")
	require.NoError(t, os.WriteFile(tmpPath, raw, 0600))

	m1, err := LoadCached(tmpPath)
	require.NoError(t, err)
	m2, err := LoadCached(filepath.Join(filepath.Dir(tmpPath), ".", filepath.Base(tmpPath)))
	require.NoError(t, err)
	assert.Same(t, m1, m2)

	// Touch file mtime to confirm stale cache entries reload transparently.
	future := time.Now().Add(2 * time.Second)
	require.NoError(t, os.Chtimes(tmpPath, future, future))
	m3, err := LoadCached(tmpPath)
	require.NoError(t, err)
	assert.NotSame(t, m1, m3)
}

func TestGoldenVectorsParity(t *testing.T) {
	modelPath := os.Getenv("CANINE_MODEL_PATH")
	goldenPath := os.Getenv("CANINE_GOLDEN_PATH")
	if modelPath == "" || goldenPath == "" {
		t.Skip("CANINE_MODEL_PATH or CANINE_GOLDEN_PATH not set")
	}

	m, err := Load(modelPath)
	require.NoError(t, err)

	rawGV, err := os.ReadFile(goldenPath)
	require.NoError(t, err)
	var vectors []goldenVector
	require.NoError(t, json.Unmarshal(rawGV, &vectors))
	require.NotEmpty(t, vectors)

	for i, gv := range vectors {
		got := m.Predict(gv.Raw)
		assert.Equal(t, gv.Pred, got.Code, "idx=%d raw=%q pred mismatch", i, gv.Raw)
		assert.Equal(t, gv.Span[0], got.SpanStart, "idx=%d raw=%q span start mismatch", i, gv.Raw)
		assert.Equal(t, gv.Span[1], got.SpanEnd, "idx=%d raw=%q span end mismatch", i, gv.Raw)
		if gv.Span[0] > 0 {
			assert.Equal(t, gv.PrefixIdx, got.PrefixIdx, "idx=%d raw=%q prefix mismatch", i, gv.Raw)
			assert.Equal(t, gv.StripIdx, got.StripIdx, "idx=%d raw=%q strip mismatch", i, gv.Raw)
		}
		bestTol := math.Max(1e-2, math.Abs(float64(gv.BestScore))*1e-5)
		absTol := math.Max(1e-2, math.Abs(float64(gv.AbstainScore))*1e-5)
		assert.InDelta(t, gv.BestScore, got.BestScore, bestTol, "idx=%d raw=%q best_score delta", i, gv.Raw)
		assert.InDelta(t, gv.AbstainScore, got.AbstainScore, absTol, "idx=%d raw=%q abstain_score delta", i, gv.Raw)
	}
}

func BenchmarkPredict(b *testing.B) {
	modelPath := os.Getenv("CANINE_MODEL_PATH")
	if modelPath == "" {
		b.Skip("CANINE_MODEL_PATH not set")
	}
	m, err := Load(modelPath)
	require.NoError(b, err)

	inputs := []string{
		"IPX-535.mp4",
		"[Thz.la]011917_011-paco-720p.mp4",
		"合集目录/第一會所新片@SIS001@(SOD)(STAR-409)橘梨紗_AV_DEBUT_[1080p].mp4",
	}
	b.ResetTimer()
	for i := range b.N {
		p := m.Predict(inputs[i%len(inputs)])
		if p.Code == "" {
			b.Fatalf("unexpected empty prediction for %q", inputs[i%len(inputs)])
		}
	}
}
