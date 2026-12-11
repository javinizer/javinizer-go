package canine

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"sync"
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

func buildSyntheticSafetensors(t *testing.T, abstainBias float32, prefixes []string, stripValues []int) string {
	t.Helper()
	return buildSyntheticSafetensorsCustom(t, abstainBias, prefixes, stripValues, nil)
}

func buildSyntheticSafetensorsCustom(t *testing.T, abstainBias float32, prefixes []string, stripValues []int, shapeOverrides map[string][]int) string {
	t.Helper()

	const (
		hidden   = 16
		heads    = 4
		inter    = 32
		buckets  = 32
		nHash    = 2
		maxLen   = 20
		charDim  = 4
		typeDim  = 2
		biaffDim = 4
		featDim  = hidden + charDim + typeDim
		rate     = 4
		upKernel = 4
	)

	itos := []string{"<pad>", "<cls>"}
	for c := 32; c < 127; c++ {
		itos = append(itos, string(rune(c)))
	}
	itos = append(itos, "<cjk>", "<kana>", "<hangul>", "<other>")

	var dataBuf bytes.Buffer
	header := make(map[string]any)

	addQ8 := func(name string, rows, cols int) {
		qStart := dataBuf.Len()
		for r := range rows {
			for c := range cols {
				dataBuf.WriteByte(byte(int8(((r*7 + c*13) % 21) - 10)))
			}
		}
		qEnd := dataBuf.Len()
		header[name] = map[string]any{
			"dtype":        "I8",
			"shape":        []int{rows, cols},
			"data_offsets": []int{qStart, qEnd},
		}

		sStart := dataBuf.Len()
		for r := range rows {
			var b [4]byte
			scale := float32(0.01) + float32(r%5)*0.002
			binary.LittleEndian.PutUint32(b[:], math.Float32bits(scale))
			dataBuf.Write(b[:])
		}
		sEnd := dataBuf.Len()
		header[name+".scale"] = map[string]any{
			"dtype":        "F32",
			"shape":        []int{rows},
			"data_offsets": []int{sStart, sEnd},
		}
	}
	addF32 := func(name string, shape []int, fillFn func(idx int) float32) {
		elems := 1
		for _, d := range shape {
			elems *= d
		}
		start := dataBuf.Len()
		for i := range elems {
			var v float32
			if fillFn != nil {
				v = fillFn(i)
			}
			var b [4]byte
			binary.LittleEndian.PutUint32(b[:], math.Float32bits(v))
			dataBuf.Write(b[:])
		}
		end := dataBuf.Len()
		header[name] = map[string]any{
			"dtype":        "F32",
			"shape":        shape,
			"data_offsets": []int{start, end},
		}
	}
	addBert := func(prefix string) {
		for _, part := range []string{
			"attention.self.query", "attention.self.key", "attention.self.value",
			"attention.output.dense", "output.dense",
		} {
			cols := hidden
			if part == "output.dense" {
				cols = inter
			}
			addQ8(prefix+"."+part+".weight", hidden, cols)
			addF32(prefix+"."+part+".bias", []int{hidden}, func(i int) float32 { return float32(i%3) * 0.01 })
		}
		addQ8(prefix+".intermediate.dense.weight", inter, hidden)
		addF32(prefix+".intermediate.dense.bias", []int{inter}, func(i int) float32 { return float32(i%4) * 0.01 })
		for _, ln := range []string{"attention.output.LayerNorm", "output.LayerNorm"} {
			addF32(prefix+"."+ln+".weight", []int{hidden}, func(int) float32 { return 1 })
			addF32(prefix+"."+ln+".bias", []int{hidden}, nil)
		}
	}

	for i := range nHash {
		addQ8("char_embeddings.hash_"+string(rune('0'+i))+".weight", buckets, hidden/nHash)
	}
	addF32("char_embeddings.pos_plus_type0", []int{maxLen, hidden}, func(i int) float32 {
		return float32((i%11)-5) * 0.02
	})
	addF32("char_embeddings.LayerNorm.weight", []int{hidden}, func(int) float32 { return 1 })
	addF32("char_embeddings.LayerNorm.bias", []int{hidden}, nil)
	addBert("initial_char_encoder.layer.0")
	addQ8("chars_to_molecules.conv.weight", hidden, rate*hidden)
	addF32("chars_to_molecules.conv.bias", []int{hidden}, nil)
	addF32("chars_to_molecules.LayerNorm.weight", []int{hidden}, func(int) float32 { return 1 })
	addF32("chars_to_molecules.LayerNorm.bias", []int{hidden}, nil)
	addBert("encoder.layer.0")
	addQ8("projection.conv.weight", hidden, upKernel*2*hidden)
	addF32("projection.conv.bias", []int{hidden}, nil)
	addF32("projection.LayerNorm.weight", []int{hidden}, func(int) float32 { return 1 })
	addF32("projection.LayerNorm.bias", []int{hidden}, nil)
	addBert("final_char_encoder.layer.0")

	addF32("head.ch.weight", []int{len(itos), charDim}, func(i int) float32 { return float32(i%7) * 0.01 })
	addF32("head.ty.weight", []int{8, typeDim}, func(i int) float32 { return float32(i%5) * 0.01 })
	addSpanPair := func(wName, bName string, defaultShape []int, fillFn func(idx int) float32) {
		shape := defaultShape
		if ov, ok := shapeOverrides[wName]; ok {
			shape = ov
		}
		addF32(wName, shape, fillFn)
		addF32(bName, []int{shape[0]}, nil)
	}
	addSpanPair("head.span.0.weight", "head.span.0.bias", []int{8, featDim}, func(i int) float32 { return float32((i%5)-2) * 0.02 })
	addSpanPair("head.span.2.weight", "head.span.2.bias", []int{2, 8}, func(i int) float32 { return float32((i%3)-1) * 0.02 })
	addSpanPair("head.start_proj.weight", "head.start_proj.bias", []int{biaffDim, featDim}, func(i int) float32 { return float32((i%7)-3) * 0.01 })
	addSpanPair("head.end_proj.weight", "head.end_proj.bias", []int{biaffDim, featDim}, func(i int) float32 { return float32((i%5)-2) * 0.01 })
	addF32("head.biaff_w", []int{biaffDim, biaffDim}, func(i int) float32 { return float32((i%3)-1) * 0.05 })
	addF32("head.prefix.weight", []int{len(prefixes), hidden}, nil)
	addF32("head.prefix.bias", []int{len(prefixes)}, func(i int) float32 {
		if len(prefixes) > 1 && i == 1 {
			return 2.0
		}
		return -float32(i)
	})
	addF32("head.strip.weight", []int{len(stripValues), hidden}, nil)
	addF32("head.strip.bias", []int{len(stripValues)}, func(i int) float32 {
		return float32(len(stripValues) - i)
	})

	meta := map[string]any{
		"model":                  "synthetic-test",
		"max_len":                maxLen,
		"hidden_size":            hidden,
		"num_heads":              heads,
		"intermediate_size":      inter,
		"num_layers":             1,
		"num_hash_buckets":       buckets,
		"num_hash_functions":     nHash,
		"hash_primes":            []int{31, 43},
		"downsampling_rate":      rate,
		"upsampling_kernel_size": upKernel,
		"local_stride":           6,
		"layer_norm_eps":         1e-12,
		"char_dim":               charDim,
		"type_dim":               typeDim,
		"biaff_dim":              biaffDim,
		"abstain_bias":           abstainBias,
		"itos":                   itos,
		"prefixes":               prefixes,
		"strip_values":           stripValues,
	}
	cfgJSON, err := json.Marshal(meta)
	require.NoError(t, err)
	header["__metadata__"] = map[string]string{"config_json": string(cfgJSON)}

	hdrBytes, err := json.Marshal(header)
	require.NoError(t, err)

	var out bytes.Buffer
	_ = binary.Write(&out, binary.LittleEndian, uint64(len(hdrBytes)))
	out.Write(hdrBytes)
	out.Write(dataBuf.Bytes())

	p := filepath.Join(t.TempDir(), "synthetic_canine.safetensors")
	require.NoError(t, os.WriteFile(p, out.Bytes(), 0600))
	return p
}

func TestSyntheticModelEndToEndAndLoadCached(t *testing.T) {
	_, err := LoadCached(filepath.Join(t.TempDir(), "missing.safetensors"))
	require.Error(t, err)

	// Positive abstain_bias abstains cleanly.
	absPath := buildSyntheticSafetensors(t, 50.0, []string{"", "CARIB"}, []int{0, 1})
	absModel, err := LoadCached(absPath)
	require.NoError(t, err)
	absModel2, err := LoadCached(filepath.Join(filepath.Dir(absPath), ".", filepath.Base(absPath)))
	require.NoError(t, err)
	assert.Same(t, absModel, absModel2)
	absPred := absModel.Predict("IPX-535.mp4")
	assert.Equal(t, "", absPred.Code)
	assert.Equal(t, 0, absPred.SpanStart)

	// Touch mtime to verify cache invalidation.
	future := time.Now().Add(2 * time.Second)
	require.NoError(t, os.Chtimes(absPath, future, future))
	absModel3, err := LoadCached(absPath)
	require.NoError(t, err)
	assert.NotSame(t, absModel, absModel3)

	// Negative abstain_bias decodes non-empty span and exercises prefix/strip/char classes.
	activePath := buildSyntheticSafetensors(t, -50.0, []string{"", "CARIB"}, []int{-1, 0, 1})
	m, err := Load(activePath)
	require.NoError(t, err)

	shortPred := m.Predict("a")
	assert.NotZero(t, shortPred.Confidence)

	asciiPred := m.Predict("IPX-535.mp4")
	assert.Greater(t, asciiPred.SpanStart, 0)
	assert.GreaterOrEqual(t, asciiPred.SpanEnd, asciiPred.SpanStart)
	assert.Equal(t, "CARIB", asciiPred.Prefix)
	assert.Equal(t, -1, asciiPred.Strip)

	// Cover CJK, katakana/hiragana, hangul, non-ASCII symbol fallback, and MaxLen truncation.
	mixedPred := m.Predict("中文カナかな한글€ABCDEFGHIJKLMNOPQRSTUVWXYZ-0123456789")
	assert.NotZero(t, mixedPred.Confidence)
}

func TestOpsAndCanonicalCoverage(t *testing.T) {
	// Zero-span quantization path + matMulQ8Rows W8A32 path + fastExpF32 clamping + matMulF32 no-bias path.
	qs := acquireQuantScratch(5, 16)
	zeros := make([]float32, 5*16)
	quantizeRowsU7(zeros, 5, 16, qs)
	assert.Equal(t, float32(0), qs.scales[0])

	x := make([]float32, 5*16)
	for i := range x {
		x[i] = float32((i%9)-4) * 0.125
	}
	quantizeRowsU7(x, 5, 16, qs)
	releaseQuantScratch(qs)

	q := make([]int8, 4*16)
	scales := []float32{0.5, 0.25, 0.75, 1.0}
	rowSums := make([]int32, 4)
	for r := range 4 {
		for c := range 16 {
			v := int8(((r + c) % 15) - 7)
			q[r*16+c] = v
			rowSums[r] += int32(v)
		}
	}
	qm := q8Matrix{Rows: 4, Cols: 16, Q: q, Scales: scales, RowSums: rowSums}
	outW8A32 := make([]float32, 5*4)
	matMulQ8Rows(x, 5, qm, nil, outW8A32, 0, 4)
	matMulQ8Rows(x, 0, qm, nil, outW8A32, 0, 4)
	matMulQ8RowsW8A8(qs, 0, qm, nil, outW8A32, 0, 4)
	matMulQ8(x, 0, qm, nil, outW8A32)

	// Exercise parallel worker tiling path (work >= 1_000_000) and activePredicts > 1 throttling.
	const pSeq, pIn, pOut = 128, 128, 128
	bigX := make([]float32, pSeq*pIn)
	for i := range bigX {
		bigX[i] = float32(i%7) * 0.1
	}
	bigW := q8Matrix{
		Rows:    pOut,
		Cols:    pIn,
		Q:       make([]int8, pOut*pIn),
		Scales:  make([]float32, pOut),
		RowSums: make([]int32, pOut),
	}
	for i := range bigW.Scales {
		bigW.Scales[i] = 0.01
	}
	bigOut1 := make([]float32, pSeq*pOut)
	matMulQ8(bigX, pSeq, bigW, nil, bigOut1)

	activePredicts.Add(2)
	bigOut2 := make([]float32, pSeq*pOut)
	matMulQ8(bigX, pSeq, bigW, nil, bigOut2)
	activePredicts.Add(-2)
	assert.Equal(t, bigOut1, bigOut2)

	// Cover parallel matMulQ8Rows W8A32 fallback workers with no RowSums.
	noRowSumW := bigW
	noRowSumW.RowSums = nil
	bigOut3 := make([]float32, pSeq*pOut)
	matMulQ8(bigX, pSeq, noRowSumW, nil, bigOut3)

	// Scalar parity sanity with empty slice & parallel Predict concurrency smoke.
	assert.Equal(t, int32(0), dotU7I8x1Scalar(nil, nil, 0))
	var zero4 [4]int32
	dotU7I8x4Scalar(nil, nil, nil, nil, nil, 0, &zero4)
	assert.Equal(t, [4]int32{}, zero4)
	assert.Equal(t, float32(0), fastExpF32(-100))
	assert.Greater(t, fastExpF32(100), float32(1e30))

	f32Out := make([]float32, 4)
	matMulF32([]float32{1, 2, 3, 4, 5}, 1, f32Linear{Rows: 4, Cols: 5, Weight: make([]float32, 20)}, f32Out)

	assert.Equal(t, "", Assemble("", "", 0))
	assert.Equal(t, "", Canonical(""))
	assert.Equal(t, "ABC-0001", Assemble("abc-01", "", -2))
	assert.Equal(t, "ABC-1", Assemble("abc-001", "", 5))

	// Smoke concurrent Predict under activePredicts > 1 throttling.
	path := buildSyntheticSafetensors(t, 50.0, []string{""}, []int{0})
	m, err := Load(path)
	require.NoError(t, err)
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = m.Predict("IPX-535.mp4")
		}()
	}
	wg.Wait()
}

func TestModelErrorBranches(t *testing.T) {
	writeRawHeader := func(hdr map[string]any, payload []byte) string {
		hb, err := json.Marshal(hdr)
		require.NoError(t, err)
		var out bytes.Buffer
		_ = binary.Write(&out, binary.LittleEndian, uint64(len(hb)))
		out.Write(hb)
		out.Write(payload)
		p := filepath.Join(t.TempDir(), "err.safetensors")
		require.NoError(t, os.WriteFile(p, out.Bytes(), 0600))
		return p
	}

	_, err := Load(writeRawHeader(map[string]any{}, nil))
	require.ErrorContains(t, err, "__metadata__")

	_, err = parseMetadata(json.RawMessage(`"not-map"`))
	require.Error(t, err)

	_, err = parseMetadata(json.RawMessage(`{}`))
	require.ErrorContains(t, err, "config_json")

	_, err = parseMetadata(json.RawMessage(`{"config_json":"{bad"}`))
	require.Error(t, err)

	_, err = Load(writeRawHeader(map[string]any{
		"__metadata__": map[string]string{"config_json": `{"hidden_size":16,"num_heads":4,"num_hash_functions":2,"num_layers":0,"max_len":16}`},
	}, nil))
	require.Error(t, err)

	_, err = Load(writeRawHeader(map[string]any{
		"__metadata__": map[string]string{"config_json": `{"hidden_size":16,"num_heads":4,"num_hash_functions":2,"hash_primes":[31,43],"num_hash_buckets":0,"num_layers":1,"max_len":16}`},
	}, nil))
	require.Error(t, err)

	_, err = Load(writeRawHeader(map[string]any{
		"__metadata__": map[string]string{"config_json": `{"hidden_size":16,"num_heads":4,"num_hash_functions":2,"hash_primes":[31,43],"num_hash_buckets":32,"num_layers":1,"max_len":16,"downsampling_rate":0}`},
	}, nil))
	require.Error(t, err)

	_, err = Load(writeRawHeader(map[string]any{
		"__metadata__": map[string]string{"config_json": `{"hidden_size":16,"num_heads":4,"num_hash_functions":2,"hash_primes":[31,43],"num_hash_buckets":32,"num_layers":1,"max_len":16,"downsampling_rate":4,"upsampling_kernel_size":4,"local_stride":4}`},
	}, nil))
	require.Error(t, err)

	_, err = decodeSafetensorsQ8(safetensorsEntry{Shape: []int{4}}, safetensorsEntry{}, nil)
	require.Error(t, err)
	_, err = decodeSafetensorsQ8(safetensorsEntry{Shape: []int{2, 2}}, safetensorsEntry{Dtype: "F16"}, nil)
	require.Error(t, err)
	_, err = decodeSafetensorsQ8(safetensorsEntry{Shape: []int{2, 2}, DataOffsets: [2]int{0, 4}}, safetensorsEntry{Dtype: "F32", Shape: []int{2}, DataOffsets: [2]int{0, 8}}, make([]byte, 2))
	require.Error(t, err)
	_, err = decodeSafetensorsF32(safetensorsEntry{Shape: []int{2}, DataOffsets: [2]int{0, 8}}, make([]byte, 4))
	require.Error(t, err)

	validMeta := map[string]string{"config_json": `{"hidden_size":16,"intermediate_size":32,"num_heads":4,"num_hash_functions":2,"hash_primes":[31,43],"num_hash_buckets":32,"num_layers":1,"max_len":16,"downsampling_rate":4,"upsampling_kernel_size":4,"local_stride":4,"layer_norm_eps":1e-12,"char_dim":4,"type_dim":2,"biaff_dim":4,"itos":["<pad>","<cls>","<cjk>","<kana>","<hangul>","<other>"],"prefixes":[""],"strip_values":[0]}`}
	_, err = Load(writeRawHeader(map[string]any{
		"__metadata__": validMeta,
		"t":            map[string]any{"dtype": "I8", "shape": []int{1, 1}, "data_offsets": []int{0, 1}},
	}, make([]byte, 4)))
	require.ErrorContains(t, err, "scale")

	_, err = Load(writeRawHeader(map[string]any{
		"__metadata__": validMeta,
		"t":            map[string]any{"dtype": "BF16", "shape": []int{1}, "data_offsets": []int{0, 2}},
	}, make([]byte, 4)))
	require.ErrorContains(t, err, "unsupported tensor dtype")

	_, err = Load(writeRawHeader(map[string]any{
		"__metadata__": validMeta,
	}, nil))
	require.ErrorContains(t, err, "bind canine weights failed")

	_, err = Load(writeRawHeader(map[string]any{
		"__metadata__": map[string]string{"config_json": `{"hidden_size":16,"intermediate_size":32,"num_heads":4,"num_hash_functions":2,"hash_primes":[31,43],"num_hash_buckets":32,"num_layers":1,"max_len":16,"downsampling_rate":4,"upsampling_kernel_size":4,"local_stride":4,"layer_norm_eps":1e-12,"char_dim":4,"type_dim":2,"biaff_dim":0,"itos":["<pad>","<cls>","<cjk>","<kana>","<hangul>","<other>"],"prefixes":[""],"strip_values":[0]}`},
	}, nil))
	require.ErrorContains(t, err, "invalid head dims")

	_, err = Load(writeRawHeader(map[string]any{
		"__metadata__": map[string]string{"config_json": `{"hidden_size":16,"intermediate_size":0,"num_heads":4,"num_hash_functions":2,"hash_primes":[31,43],"num_hash_buckets":32,"num_layers":1,"max_len":16,"downsampling_rate":4,"upsampling_kernel_size":4,"local_stride":4,"layer_norm_eps":1e-12,"char_dim":4,"type_dim":2,"biaff_dim":4,"itos":["<pad>","<cls>","<cjk>","<kana>","<hangul>","<other>"],"prefixes":[""],"strip_values":[0]}`},
	}, nil))
	require.ErrorContains(t, err, "intermediate_size")

	_, err = Load(writeRawHeader(map[string]any{
		"__metadata__": map[string]string{"config_json": `{"hidden_size":16,"intermediate_size":32,"num_heads":4,"num_hash_functions":2,"hash_primes":[31,43],"num_hash_buckets":32,"num_layers":1,"max_len":16,"downsampling_rate":20,"upsampling_kernel_size":4,"local_stride":4,"layer_norm_eps":1e-12,"char_dim":4,"type_dim":2,"biaff_dim":4,"itos":["<pad>","<cls>","<cjk>","<kana>","<hangul>","<other>"],"prefixes":[""],"strip_values":[0]}`},
	}, nil))
	require.ErrorContains(t, err, "conv/local stride")

	_, err = Load(writeRawHeader(map[string]any{
		"__metadata__": map[string]string{"config_json": `{"hidden_size":16,"intermediate_size":32,"num_heads":4,"num_hash_functions":2,"hash_primes":[31,0],"num_hash_buckets":32,"num_layers":1,"max_len":16,"downsampling_rate":4,"upsampling_kernel_size":4,"local_stride":4,"layer_norm_eps":1e-12,"char_dim":4,"type_dim":2,"biaff_dim":4,"itos":["<pad>","<cls>","<cjk>","<kana>","<hangul>","<other>"],"prefixes":[""],"strip_values":[0]}`},
	}, nil))
	require.ErrorContains(t, err, "hash_prime")

	_, err = Load(writeRawHeader(map[string]any{
		"__metadata__": map[string]string{"config_json": `{"hidden_size":16,"intermediate_size":32,"num_heads":4,"num_hash_functions":2,"hash_primes":[31,43],"num_hash_buckets":32,"num_layers":1,"max_len":16,"downsampling_rate":4,"upsampling_kernel_size":4,"local_stride":4,"layer_norm_eps":0,"char_dim":4,"type_dim":2,"biaff_dim":4,"itos":["<pad>","<cls>","<cjk>","<kana>","<hangul>","<other>"],"prefixes":[""],"strip_values":[0]}`},
	}, nil))
	require.ErrorContains(t, err, "layer_norm_eps")
}

func TestLoadCachedEvictsAcrossPaths(t *testing.T) {
	modelCacheMu.Lock()
	clear(modelCache)
	modelCacheMu.Unlock()
	t.Cleanup(func() {
		modelCacheMu.Lock()
		clear(modelCache)
		modelCacheMu.Unlock()
	})

	p1 := buildSyntheticSafetensors(t, 1.0, []string{""}, []int{0})
	p2 := buildSyntheticSafetensors(t, 2.0, []string{""}, []int{0})
	p3 := buildSyntheticSafetensors(t, 3.0, []string{""}, []int{0})

	m1, err := LoadCached(p1)
	require.NoError(t, err)
	m2, err := LoadCached(p2)
	require.NoError(t, err)

	// Touch p1 so p2 becomes least-recently-used.
	m1Touch, err := LoadCached(p1)
	require.NoError(t, err)
	assert.Same(t, m1, m1Touch)

	m3, err := LoadCached(p3)
	require.NoError(t, err)

	modelCacheMu.RLock()
	cacheCount := len(modelCache)
	modelCacheMu.RUnlock()
	assert.LessOrEqual(t, cacheCount, maxCachedModels)

	m1After, err := LoadCached(p1)
	require.NoError(t, err)
	assert.Same(t, m1, m1After)

	m3After, err := LoadCached(p3)
	require.NoError(t, err)
	assert.Same(t, m3, m3After)

	// p2 was evicted when p3 arrived and must reload as a fresh *Model instance.
	m2Reloaded, err := LoadCached(p2)
	require.NoError(t, err)
	assert.NotSame(t, m2, m2Reloaded)
}

func TestBindWeightsHeadDimensionValidation(t *testing.T) {
	cases := []struct {
		name      string
		overrides map[string][]int
		wantErr   string
	}{
		{
			name:      "span2_wrong_rows",
			overrides: map[string][]int{"head.span.2.weight": {3, 8}},
			wantErr:   "head.span.2.weight shape",
		},
		{
			name:      "span2_wrong_cols",
			overrides: map[string][]int{"head.span.2.weight": {2, 6}},
			wantErr:   "head.span.2.weight shape",
		},
		{
			name:      "span0_wrong_cols",
			overrides: map[string][]int{"head.span.0.weight": {8, 20}},
			wantErr:   "head.span.0.weight shape",
		},
		{
			name:      "start_proj_wrong_shape",
			overrides: map[string][]int{"head.start_proj.weight": {5, 22}},
			wantErr:   "head.start_proj.weight shape",
		},
		{
			name:      "end_proj_wrong_shape",
			overrides: map[string][]int{"head.end_proj.weight": {4, 20}},
			wantErr:   "head.end_proj.weight shape",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := buildSyntheticSafetensorsCustom(t, 1.0, []string{""}, []int{0}, tc.overrides)
			_, err := Load(p)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErr)
		})
	}
}
