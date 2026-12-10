package canine

import (
	"encoding/binary"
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

func TestLoadShapeInvariants(t *testing.T) {
	writeInvalidMeta := func(hidden, nHash, heads int) string {
		meta := map[string]any{
			"model":                  "invalid",
			"max_len":                16,
			"hidden_size":            hidden,
			"num_heads":              heads,
			"intermediate_size":      32,
			"num_layers":             1,
			"num_hash_buckets":       32,
			"num_hash_functions":     nHash,
			"hash_primes":            []int{31, 43},
			"downsampling_rate":      4,
			"upsampling_kernel_size": 4,
			"local_stride":           16,
			"layer_norm_eps":         1e-12,
			"char_dim":               4,
			"type_dim":               2,
			"biaff_dim":              4,
			"itos":                   []string{"<pad>", "<cls>", "<cjk>", "<kana>", "<hangul>", "<other>"},
			"prefixes":               []string{""},
			"strip_values":           []int{0},
		}
		cfgJSON, err := json.Marshal(meta)
		require.NoError(t, err)
		hdr, err := json.Marshal(map[string]any{
			"__metadata__": map[string]string{"config_json": string(cfgJSON)},
		})
		require.NoError(t, err)
		var buf []byte
		buf = binary.LittleEndian.AppendUint64(buf, uint64(len(hdr)))
		buf = append(buf, hdr...)
		p := filepath.Join(t.TempDir(), "bad_meta.safetensors")
		require.NoError(t, os.WriteFile(p, buf, 0600))
		return p
	}

	_, err := Load(writeInvalidMeta(15, 2, 3))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "hidden_size")

	_, err = Load(writeInvalidMeta(16, 2, 3))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "num_heads")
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
		baseTol := 1e-2
		if useW8A8 {
			baseTol = 0.25
		}
		bestTol := math.Max(baseTol, math.Abs(float64(gv.BestScore))*1e-5)
		absTol := math.Max(baseTol, math.Abs(float64(gv.AbstainScore))*1e-5)
		assert.InDelta(t, gv.BestScore, got.BestScore, bestTol, "idx=%d raw=%q best_score delta", i, gv.Raw)
		assert.InDelta(t, gv.AbstainScore, got.AbstainScore, absTol, "idx=%d raw=%q abstain_score delta", i, gv.Raw)
	}
}

func TestDotQ8Parity(t *testing.T) {
	lengths := []int{0, 1, 2, 3, 7, 8, 9, 15, 16, 17, 31, 32, 33, 64, 127, 256, 768, 3072}
	maxN := lengths[len(lengths)-1]

	x0 := make([]float32, maxN)
	x1 := make([]float32, maxN)
	x2 := make([]float32, maxN)
	x3 := make([]float32, maxN)
	q := make([]int8, maxN)

	// Deterministic pseudo-random inputs covering full int8 range [-128, 127] and signed float32.
	state := uint32(0x13579bdf)
	nextF32 := func() float32 {
		state = state*1664525 + 1013904223
		v := int32(state>>16) - 32768
		return float32(v) * 0.00125
	}
	for i := range maxN {
		x0[i] = nextF32()
		x1[i] = nextF32()
		x2[i] = nextF32()
		x3[i] = nextF32()
		q[i] = int8(int32((i*37+int(state>>24))%256) - 128)
	}
	// Ensure exact boundary int8 extrema appear in short prefixes too.
	q[0], q[1], q[7], q[15] = -128, 127, -128, 127

	for _, n := range lengths {
		var pX0, pX1, pX2, pX3 *float32
		var pQ *int8
		if n > 0 {
			pX0, pX1, pX2, pX3, pQ = &x0[0], &x1[0], &x2[0], &x3[0], &q[0]
		}

		want1 := dotQ8x1Scalar(pX0, pQ, n)
		got1 := dotQ8x1(pX0, pQ, n)
		if n == 0 {
			assert.Equal(t, float32(0), got1, "n=%d dotQ8x1", n)
		} else {
			tol := math.Max(1e-3, math.Abs(float64(want1))*1e-5)
			assert.InDelta(t, want1, got1, tol, "n=%d dotQ8x1", n)
		}

		var want4, got4 [4]float32
		dotQ8x4Scalar(pX0, pX1, pX2, pX3, pQ, n, &want4)
		dotQ8x4(pX0, pX1, pX2, pX3, pQ, n, &got4)
		for lane := range 4 {
			if n == 0 {
				assert.Equal(t, float32(0), got4[lane], "n=%d lane=%d dotQ8x4", n, lane)
			} else {
				tol := math.Max(1e-3, math.Abs(float64(want4[lane]))*1e-5)
				assert.InDelta(t, want4[lane], got4[lane], tol, "n=%d lane=%d dotQ8x4", n, lane)
			}
		}
	}
}

func TestDotU7I8Parity(t *testing.T) {
	lengths := []int{0, 1, 2, 3, 7, 8, 15, 16, 17, 31, 32, 33, 63, 64, 65, 127, 256, 768, 3072}
	maxN := lengths[len(lengths)-1]

	u0 := make([]uint8, maxN)
	u1 := make([]uint8, maxN)
	u2 := make([]uint8, maxN)
	u3 := make([]uint8, maxN)
	q := make([]int8, maxN)

	state := uint32(0x2468ace1)
	nextByte := func() uint32 {
		state = state*1664525 + 1013904223
		return state >> 24
	}
	for i := range maxN {
		u0[i] = uint8(nextByte() & 0x7f)
		u1[i] = uint8(nextByte() & 0x7f)
		u2[i] = uint8(nextByte() & 0x7f)
		u3[i] = uint8(nextByte() & 0x7f)
		q[i] = int8(int32(nextByte()) - 128)
	}

	// Cover saturation-boundary extrema across 64-byte SIMD prefixes.
	for i := 0; i < 64 && i < maxN; i++ {
		u0[i] = 127
		u1[i] = 127
		q[i] = 127
		if i%2 == 1 {
			u2[i] = 127
		} else {
			u2[i] = 0
		}
		if i < 32 {
			u3[i] = 127
		}
	}
	q[1] = -128
	q[15] = -128
	q[31] = -128
	q[33] = -128

	for _, n := range lengths {
		var pU0, pU1, pU2, pU3 *uint8
		var pQ *int8
		if n > 0 {
			pU0, pU1, pU2, pU3, pQ = &u0[0], &u1[0], &u2[0], &u3[0], &q[0]
		}
		want1 := dotU7I8x1Scalar(pU0, pQ, n)
		got1 := dotU7I8x1(pU0, pQ, n)
		assert.Equal(t, want1, got1, "n=%d dotU7I8x1", n)

		var want4, got4 [4]int32
		dotU7I8x4Scalar(pU0, pU1, pU2, pU3, pQ, n, &want4)
		dotU7I8x4(pU0, pU1, pU2, pU3, pQ, n, &got4)
		assert.Equal(t, want4, got4, "n=%d dotU7I8x4", n)
	}
}

func TestFastGELUParity(t *testing.T) {
	in := make([]float32, 321)
	want := make([]float32, 321)
	for i := range in {
		v := float32(-8.0) + float32(i)*float32(0.05)
		in[i] = v
		want[i] = float32(0.5 * float64(v) * (1.0 + math.Erf(float64(v)/math.Sqrt2)))
	}
	applyGELU(in)
	for i := range in {
		assert.InDelta(t, want[i], in[i], 1e-5, "idx=%d", i)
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
