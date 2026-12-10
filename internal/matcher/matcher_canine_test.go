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
		in   string
		want string
	}{
		{in: "FC-2-1178700", want: "FC2-1178700"},
		{in: "1-PONDO-012345-678", want: "1PONDO-012345-678"},
		{in: "10-MUSUME-103117-01", want: "10MUSUME-103117-01"},
		{in: "1000-GIRI-130225-SAYA", want: "1000GIRI-130225-SAYA"},
		{in: "T-28-567", want: "T28-567"},
		{in: "T-38-065", want: "T38-065"},
		{in: "259-LUXU-1683", want: "259LUXU-1683"},
		{in: "300-MIUM-1387", want: "300MIUM-1387"},
		{in: "IPX-535", want: "IPX-535"},
		{in: "HEYZO-1140", want: "HEYZO-1140"},
		{in: "CARIB-050317-423", want: "CARIB-050317-423"},
		{in: "050317-423", want: "050317-423"},
		{in: "", want: ""},
	}
	for _, tc := range cases {
		assert.Equal(t, tc.want, formatCanineIDForScraper(tc.in), "input=%q", tc.in)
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
		got := realM.MatchFile(models.FileMatchInfo{
			Path:      "/nas/AV/IPX-535-pt1.mp4",
			Name:      "IPX-535-pt1.mp4",
			Extension: ".mp4",
		})
		require.NotNil(t, got)
		assert.Equal(t, canine.Canonical("IPX-535"), got.ID)
		assert.Equal(t, StrategyCanine, got.MatchedBy)
		assert.True(t, got.IsMultiPart)
		assert.Equal(t, 1, got.PartNumber)

		assert.Equal(t, "259LUXU-1683", realM.MatchString("259LUXU-1683-uncensored-HD"))
		assert.Equal(t, "FC2-1178700", realM.MatchString("FC2-PPV-1178700.mp4"))
	}
}
