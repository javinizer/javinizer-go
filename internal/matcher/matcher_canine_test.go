package matcher

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/matcher/canine"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeTinyTestModel(t *testing.T, abstainBias float32) string {
	t.Helper()

	const (
		hidden   = 16
		heads    = 4
		inter    = 32
		buckets  = 32
		nHash    = 2
		maxLen   = 16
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
		dataBuf.Write(make([]byte, rows*cols))
		qEnd := dataBuf.Len()
		header[name] = map[string]any{
			"dtype":        "I8",
			"shape":        []int{rows, cols},
			"data_offsets": []int{qStart, qEnd},
		}

		sStart := dataBuf.Len()
		for range rows {
			var b [4]byte
			binary.LittleEndian.PutUint32(b[:], 0)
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
			addF32(prefix+"."+part+".bias", []int{hidden}, nil)
		}
		addQ8(prefix+".intermediate.dense.weight", inter, hidden)
		addF32(prefix+".intermediate.dense.bias", []int{inter}, nil)
		for _, ln := range []string{"attention.output.LayerNorm", "output.LayerNorm"} {
			addF32(prefix+"."+ln+".weight", []int{hidden}, func(int) float32 { return 1 })
			addF32(prefix+"."+ln+".bias", []int{hidden}, nil)
		}
	}

	for i := range nHash {
		addQ8("char_embeddings.hash_"+string(rune('0'+i))+".weight", buckets, hidden/nHash)
	}
	addF32("char_embeddings.pos_plus_type0", []int{maxLen, hidden}, nil)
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

	addF32("head.ch.weight", []int{len(itos), charDim}, nil)
	addF32("head.ty.weight", []int{8, typeDim}, nil)
	addF32("head.span.0.weight", []int{8, featDim}, nil)
	addF32("head.span.0.bias", []int{8}, nil)
	addF32("head.span.2.weight", []int{2, 8}, nil)
	addF32("head.span.2.bias", []int{2}, nil)
	addF32("head.start_proj.weight", []int{biaffDim, featDim}, nil)
	addF32("head.start_proj.bias", []int{biaffDim}, nil)
	addF32("head.end_proj.weight", []int{biaffDim, featDim}, nil)
	addF32("head.end_proj.bias", []int{biaffDim}, nil)
	addF32("head.biaff_w", []int{biaffDim, biaffDim}, nil)
	addF32("head.prefix.weight", []int{2, hidden}, nil)
	addF32("head.prefix.bias", []int{2}, func(i int) float32 { return float32(-i) })
	addF32("head.strip.weight", []int{3, hidden}, nil)
	addF32("head.strip.bias", []int{3}, nil)

	meta := map[string]any{
		"model":                  "tiny-test",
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
		"local_stride":           maxLen,
		"layer_norm_eps":         1e-12,
		"char_dim":               charDim,
		"type_dim":               typeDim,
		"biaff_dim":              biaffDim,
		"abstain_bias":           abstainBias,
		"itos":                   itos,
		"prefixes":               []string{"", "CARIB"},
		"strip_values":           []int{-1, 0, 1},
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

	p := filepath.Join(t.TempDir(), "tiny_canine.safetensors")
	require.NoError(t, os.WriteFile(p, out.Bytes(), 0600))
	return p
}

func TestFormatCanineIDForScraper(t *testing.T) {
	cases := []struct {
		name string
		pred canine.Prediction
		want string
	}{
		{name: "standard", pred: canine.Prediction{RawSpan: "ipx-535"}, want: "IPX-535"},
		{name: "glued", pred: canine.Prediction{RawSpan: "ipx535"}, want: "IPX-535"},
		{name: "glued_short_ab", pred: canine.Prediction{RawSpan: "ab567"}, want: "AB567"},
		{name: "glued_hybrid_s2m", pred: canine.Prediction{RawSpan: "s2m012"}, want: "S2M-012"},
		{name: "glued_hybrid_3dsvr", pred: canine.Prediction{RawSpan: "3dsvr0123"}, want: "3DSVR-0123"},
		{name: "glued_hybrid_259luxu", pred: canine.Prediction{RawSpan: "259luxu1683"}, want: "259LUXU-1683"},
		{name: "underscore", pred: canine.Prediction{RawSpan: "ipx_535"}, want: "IPX-535"},
		{name: "native_underscore_dmmmg", pred: canine.Prediction{RawSpan: "dmmmg_0571"}, want: "DMMMG_0571"},
		{name: "native_underscore_kiray", pred: canine.Prediction{RawSpan: "kiray_039"}, want: "KIRAY_039"},
		{name: "native_underscore_scute", pred: canine.Prediction{RawSpan: "scute_705"}, want: "SCUTE_705"},
		{name: "native_underscore_channel_h", pred: canine.Prediction{RawSpan: "h_244rsama340r"}, want: "H_244RSAMA340R"},
		{name: "native_underscore_channel_n", pred: canine.Prediction{RawSpan: "n_1422ftbd018sp"}, want: "N_1422FTBD018SP"},
		{name: "native_underscore_channel_a", pred: canine.Prediction{RawSpan: "a_hrkd02"}, want: "A_HRKD02"},
		{name: "zero_padded", pred: canine.Prediction{RawSpan: "ipx00535"}, want: "IPX00535"},
		{name: "alnum_prefix_S2M", pred: canine.Prediction{RawSpan: "S2M-012"}, want: "S2M-012"},
		{name: "alnum_suffix_MKBD", pred: canine.Prediction{RawSpan: "MKBD-S120"}, want: "MKBD-S120"},
		{name: "num_alpha_3DSVR", pred: canine.Prediction{RawSpan: "3DSVR-0123"}, want: "3DSVR-0123"},
		{name: "tokyohot_n1234", pred: canine.Prediction{RawSpan: "n1234"}, want: "N1234"},
		{name: "1pondo_underscore", pred: canine.Prediction{RawSpan: "1pondo-120419_001", Prefix: "1-PONDO"}, want: "1PONDO-120419_001"},
		{name: "1pondo_glued", pred: canine.Prediction{RawSpan: "1pondo120419_001"}, want: "1PONDO-120419_001"},
		{name: "carib_glued", pred: canine.Prediction{RawSpan: "carib050317-423"}, want: "CARIB-050317-423"},
		{name: "10musume_glued", pred: canine.Prediction{RawSpan: "10musume103117_01"}, want: "10MUSUME-103117_01"},
		{name: "1pondo_suffix", pred: canine.Prediction{RawSpan: "120419_001-1pon", Prefix: "1-PONDO"}, want: "120419_001-1PON"},
		{name: "10musume_pref", pred: canine.Prediction{RawSpan: "010120_01", Prefix: "10-MUSUME"}, want: "10MUSUME-010120_01"},
		{name: "1000giri_pref", pred: canine.Prediction{RawSpan: "130225_saya", Prefix: "1000-GIRI"}, want: "1000GIRI-130225-SAYA"},
		{name: "t28_pref", pred: canine.Prediction{RawSpan: "631", Prefix: "T-28"}, want: "T28-631"},
		{name: "t38_pref", pred: canine.Prediction{RawSpan: "065", Prefix: "T-38"}, want: "T38-065"},
		{name: "hyphenated_studio_1pondo", pred: canine.Prediction{RawSpan: "1-PONDO-120419_001"}, want: "1PONDO-120419_001"},
		{name: "hyphenated_259_luxu", pred: canine.Prediction{RawSpan: "259-LUXU-1683"}, want: "259LUXU-1683"},
		{name: "fallback_to_code", pred: canine.Prediction{Code: "IPX-535"}, want: "IPX-535"},
		{name: "punctuation_only", pred: canine.Prediction{RawSpan: "---", Code: "..."}, want: ""},
		{name: "carib_missing_prefix", pred: canine.Prediction{RawSpan: "050317-423", Prefix: "CARIB"}, want: "CARIB-050317-423"},
		{name: "catalog_suffix_z", pred: canine.Prediction{RawSpan: "abp-123z"}, want: "ABP-123Z"},
		{name: "fc2_ppv", pred: canine.Prediction{RawSpan: "FC2-PPV-1178700", Prefix: "FC-2"}, want: "FC2-PPV-1178700"},
		{name: "fc2ppv_hyphen", pred: canine.Prediction{RawSpan: "FC2PPV-1234567"}, want: "FC2-PPV-1234567"},
		{name: "fc2ppv_underscore", pred: canine.Prediction{RawSpan: "fc2ppv_1234567"}, want: "FC2-PPV-1234567"},
		{name: "fc2ppv_glued", pred: canine.Prediction{RawSpan: "FC2PPV1234567"}, want: "FC2-PPV-1234567"},
		{name: "t28_glued", pred: canine.Prediction{RawSpan: "T28631"}, want: "T28-631"},
		{name: "numprefix_259LUXU", pred: canine.Prediction{RawSpan: "259LUXU-1683"}, want: "259LUXU-1683"},
		{name: "abstain", pred: canine.Prediction{}, want: ""},
	}
	for _, tc := range cases {
		assert.Equal(t, tc.want, formatCanineIDForScraper(tc.pred), "case=%s", tc.name)
	}
}

func TestNewMatcher_CanineStrategyValidation(t *testing.T) {
	// Missing model path must fail fast when strategy is "canine".
	_, err := NewMatcher(&Config{Strategy: StrategyCanine})
	require.Error(t, err)

	// Invalid strategy must fail fast.
	_, err = NewMatcher(&Config{Strategy: "unknown-strategy"})
	require.Error(t, err)

	// Invalid model path must wrap canine load error.
	_, err = NewMatcher(&Config{Strategy: StrategyCanine, CanineModelPath: "/no/such/model.safetensors"})
	require.Error(t, err)
}

func TestMatcher_CanineStrategyRouting(t *testing.T) {
	modelPath := writeTinyTestModel(t, 1.0)
	m, err := NewMatcher(&Config{
		RegexEnabled:    true,
		RegexPattern:    `CUSTOM-(\d+)`,
		Strategy:        StrategyCanine,
		CanineModelPath: modelPath,
	})
	require.NoError(t, err)

	// Custom regex remains highest priority over CANINE strategy.
	res := m.MatchFile(models.FileMatchInfo{
		Name:      "CUSTOM-42.mp4",
		Extension: ".mp4",
	})
	require.NotNil(t, res)
	assert.Equal(t, "42", res.ID)
	assert.Equal(t, "regex", res.MatchedBy)

	// When custom regex does not match, CANINE handles the file and positive abstain bias causes clean abstention.
	res = m.MatchFile(models.FileMatchInfo{
		Path:      "/media/library/IPX-535.mp4",
		Name:      "IPX-535.mp4",
		Extension: ".mp4",
	})
	assert.Nil(t, res)
	assert.Equal(t, "", m.MatchString("IPX-535.mp4"))

	// Default regex strategy remains unaffected when strategy is empty or "regex".
	appCfg := config.DefaultConfig(nil, nil)
	mCfg := ConfigFromAppConfig(appCfg)
	assert.Equal(t, StrategyRegex, mCfg.Strategy)
	defaultMatcher, err := NewMatcher(mCfg)
	require.NoError(t, err)
	assert.Equal(t, "IPX-535", defaultMatcher.MatchString("IPX-535.mp4"))

	// Optional integration smoke check when real safetensors model is provided.
	if realPath := os.Getenv("CANINE_MODEL_PATH"); realPath != "" {
		realM, err := NewMatcher(&Config{Strategy: StrategyCanine, CanineModelPath: realPath})
		require.NoError(t, err)

		// Multipart consistency across formatted/glued/underscored/zero-padded/FC2 inputs.
		mpCases := []struct {
			path    string
			name    string
			wantID  string
			wantNum int
			wantSuf string
		}{
			{path: "/nas/AV/IPX-535-cd1.mp4", name: "IPX-535-cd1.mp4", wantID: "IPX-535", wantNum: 1, wantSuf: "-cd1"},
			{path: "/nas/AV/ipx535-cd1.mp4", name: "ipx535-cd1.mp4", wantID: "IPX-535", wantNum: 1, wantSuf: "-cd1"},
			{path: "/nas/AV/ipx_535_cd2.mp4", name: "ipx_535_cd2.mp4", wantID: "IPX-535", wantNum: 2, wantSuf: "-cd2"},
			{path: "/nas/AV/ipx00535-pt1.mp4", name: "ipx00535-pt1.mp4", wantID: "IPX00535", wantNum: 1, wantSuf: "-pt1"},
			{path: "/nas/AV/FC2-PPV-1234567-1.mp4", name: "FC2-PPV-1234567-1.mp4", wantID: "FC2-PPV-1234567", wantNum: 1, wantSuf: "-1"},
		}
		for _, tc := range mpCases {
			got := realM.MatchFile(models.FileMatchInfo{
				Path:      tc.path,
				Name:      tc.name,
				Extension: ".mp4",
			})
			require.NotNil(t, got, "path=%s", tc.path)
			assert.Equal(t, tc.wantID, got.ID, "path=%s", tc.path)
			assert.Equal(t, StrategyCanine, got.MatchedBy, "path=%s", tc.path)
			assert.True(t, got.IsMultiPart, "path=%s", tc.path)
			assert.Equal(t, PatternExplicit, got.MultipartPattern, "path=%s", tc.path)
			assert.Equal(t, tc.wantNum, got.PartNumber, "path=%s", tc.path)
			assert.Equal(t, tc.wantSuf, got.PartSuffix, "path=%s", tc.path)
		}

		// Native scraper format preservation and filename-vs-parent-directory precedence.
		fmtCases := []struct {
			path   string
			name   string
			wantID string
		}{
			{path: "/lib/S2M-012.mp4", name: "S2M-012.mp4", wantID: "S2M-012"},
			{path: "/lib/MKBD-S120.mp4", name: "MKBD-S120.mp4", wantID: "MKBD-S120"},
			{path: "/lib/3DSVR-0123.mp4", name: "3DSVR-0123.mp4", wantID: "3DSVR-0123"},
			{path: "/lib/n1234.mp4", name: "n1234.mp4", wantID: "N1234"},
			{path: "/lib/Tokyo-Hot-n1234.mp4", name: "Tokyo-Hot-n1234.mp4", wantID: "N1234"},
			{path: "/lib/1pondo-120419_001.mp4", name: "1pondo-120419_001.mp4", wantID: "1PONDO-120419_001"},
			{path: "/lib/120419_001-1pon.mp4", name: "120419_001-1pon.mp4", wantID: "1PONDO-120419_001"},
			{path: "/lib/abp-123z.mp4", name: "abp-123z.mp4", wantID: "ABP-123Z"},
			{path: "/lib/SSIS-001/IPX-535.mp4", name: "IPX-535.mp4", wantID: "IPX-535"},
			{path: "/lib/IPX-535/random.mp4", name: "random.mp4", wantID: "IPX-535"},
		}
		for _, tc := range fmtCases {
			got := realM.MatchFile(models.FileMatchInfo{
				Path:      tc.path,
				Name:      tc.name,
				Extension: ".mp4",
			})
			require.NotNil(t, got, "path=%s", tc.path)
			assert.Equal(t, tc.wantID, got.ID, "path=%s", tc.path)
			assert.Equal(t, tc.wantID, realM.MatchString(tc.path), "MatchString path=%s", tc.path)
			if tc.name == "abp-123z.mp4" {
				assert.Equal(t, 0, got.PartNumber, "abp-123z should keep Z as catalog suffix")
				assert.Equal(t, PatternNone, got.MultipartPattern)
			}
		}

		assert.Equal(t, "259LUXU-1683", realM.MatchString("259LUXU-1683-uncensored-HD"))
		assert.Equal(t, "FC2-PPV-1178700", realM.MatchString("FC2-PPV-1178700.mp4"))
		assert.Equal(t, "FC2-PPV-1234567", realM.MatchString("fc2ppv_1234567_2.mp4"))
		assert.Equal(t, "IPX00535", realM.MatchString("ipx00535.mp4"))
		assert.Equal(t, "ABP-123Z", realM.MatchString("abp-123z"))
		assert.Equal(t, "SDJS-223Z", realM.MatchString("SDJS-223Z.mp4"))
		assert.Equal(t, "KTRA-303E", realM.MatchString("KTRA-303E.mp4"))
		assert.Equal(t, "", realM.MatchString("random"))
		assert.Equal(t, "", realM.MatchString("sample"))

		remRes := realM.MatchFile(models.FileMatchInfo{
			Path:      "/lib/IPX-535H.mp4",
			Name:      "IPX-535H.mp4",
			Extension: ".mp4",
		})
		require.NotNil(t, remRes)
		assert.Equal(t, "IPX-535H", remRes.ID)
		assert.Equal(t, "H", remRes.RemasterMarker)
		assert.Equal(t, 0, remRes.PartNumber)
		assert.Equal(t, "IPX-535H", realM.MatchString("IPX-535H.mp4"))
	}
}

func TestResolveCanineIDAndRemainder_RemasterMarker(t *testing.T) {
	id, rem, marker := resolveCanineIDAndRemainder("IPX-535H.mp4", "IPX-535H", 0, canine.Prediction{
		Code:      "IPX-535",
		RawSpan:   "IPX-535",
		SpanStart: 1,
		SpanEnd:   7,
	})
	assert.Equal(t, "IPX-535H", id)
	assert.Equal(t, "", rem)
	assert.Equal(t, "H", marker)

	id, rem, marker = resolveCanineIDAndRemainder("IPX-535-Z-HD-60.mp4", "IPX-535-Z-HD-60", 0, canine.Prediction{
		Code:      "IPX-535",
		RawSpan:   "IPX-535",
		SpanStart: 1,
		SpanEnd:   7,
	})
	assert.Equal(t, "IPX-535ZH", id)
	assert.Equal(t, "HD", marker)
	num, suf, _, _ := DetectPartSuffix(rem, "")
	assert.True(t, isFPSLikeBarePartNumber(num, suf))

	id, rem, marker = resolveCanineIDAndRemainder("259LUXU-1683-uncensored-HD", "259LUXU-1683-uncensored-HD", 0, canine.Prediction{
		Code:      "259-LUXU-1683",
		RawSpan:   "259LUXU-1683",
		SpanStart: 1,
		SpanEnd:   12,
	})
	assert.Equal(t, "259LUXU-1683", id)
	assert.Equal(t, "-uncensored-HD", rem)
	assert.Equal(t, "", marker)
}

func TestCanineRemasterMarkerAndDirectoryDemotion(t *testing.T) {
	assert.Equal(t, "H", canineRemasterMarker("IPX-535H"))
	assert.Equal(t, "HD", canineRemasterMarker("IPX-535HD"))
	assert.Equal(t, "AI", canineRemasterMarker("IPX-535AI"))
	assert.Equal(t, "H", canineRemasterMarker("IPX-535ZH"))
	assert.Equal(t, "", canineRemasterMarker("ABP-123Z"))
	assert.Equal(t, "", canineRemasterMarker("IPX-535"))

	assert.False(t, isASCIIAllDigits(""))
	assert.False(t, isASCIIAllDigits("12A"))
	assert.True(t, isASCIIAllDigits("259"))
	assert.False(t, isASCIIAllUpper(""))
	assert.False(t, isASCIIAllUpper("Luxu"))
	assert.True(t, isASCIIAllUpper("LUXU"))

	dir := "/lib/IPX-535"
	in := []MatchResult{
		{
			File:             models.FileMatchInfo{Path: filepath.Join(dir, "IPX-535-A.mp4"), Name: "IPX-535-A.mp4"},
			ID:               "IPX-535",
			PartNumber:       1,
			PartSuffix:       "-A",
			MultipartPattern: PatternLetter,
			MatchedBy:        StrategyCanine,
		},
		{
			File:             models.FileMatchInfo{Path: filepath.Join(dir, "IPX-535-B.mp4"), Name: "IPX-535-B.mp4"},
			ID:               "IPX-535",
			PartNumber:       2,
			PartSuffix:       "-B",
			MultipartPattern: PatternLetter,
			MatchedBy:        StrategyCanine,
		},
		{
			File:             models.FileMatchInfo{Path: filepath.Join(dir, "IPX-535H.mp4"), Name: "IPX-535H.mp4"},
			ID:               "IPX-535H",
			RemasterMarker:   canineRemasterMarker("IPX-535H"),
			MultipartPattern: PatternNone,
			MatchedBy:        StrategyCanine,
		},
	}
	out := ValidateMultipartInDirectory(in)
	require.Len(t, out, 3)
	assert.Equal(t, "IPX-535", out[2].ID)
	assert.True(t, out[2].IsMultiPart)
	assert.Equal(t, 8, out[2].PartNumber)
}

func TestMatcher_CanineActiveAndParentDirFallback(t *testing.T) {
	// With negative abstain_bias, tiny model predicts non-empty spans when alphanumeric chars exist,
	// while punctuation-only basenames abstain and trigger immediate parent-directory fallback.
	activePath := writeTinyTestModel(t, -10.0)
	m, err := NewMatcher(&Config{
		Strategy:        StrategyCanine,
		CanineModelPath: activePath,
	})
	require.NoError(t, err)

	res := m.MatchFile(models.FileMatchInfo{
		Path:      "/lib/IPX-535.mp4",
		Name:      "IPX-535.mp4",
		Extension: ".mp4",
	})
	require.NotNil(t, res)
	assert.Equal(t, StrategyCanine, res.MatchedBy)
	assert.NotEmpty(t, res.ID)
	assert.NotEmpty(t, m.MatchString("IPX-535.mp4"))

	// Punctuation-only basename yields empty Assemble code -> retries with parent directory name.
	fallbackRes := m.MatchFile(models.FileMatchInfo{
		Path:      "/lib/IPX535/---.mp4",
		Name:      "---.mp4",
		Extension: ".mp4",
	})
	require.NotNil(t, fallbackRes)
	assert.Equal(t, StrategyCanine, fallbackRes.MatchedBy)
	assert.NotEmpty(t, fallbackRes.ID)
	assert.NotEmpty(t, m.MatchString("/lib/IPX535/---.mp4"))
}
