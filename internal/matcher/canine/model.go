package canine

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
)

const (
	scaleSuffix     = ".scale"
	maxCachedModels = 2
)

type cacheKey struct {
	path    string
	size    int64
	modNano int64
}

type cachedModelEntry struct {
	model    *Model
	lastUsed atomic.Uint64
}

var (
	modelCacheMu   sync.RWMutex
	modelCache     = make(map[cacheKey]*cachedModelEntry)
	modelCacheTick atomic.Uint64
)

// Meta describes the CANINE-C architecture and inference parameters embedded in safetensors metadata.
type Meta struct {
	Model                string   `json:"model"`
	MaxLen               int      `json:"max_len"`
	HiddenSize           int      `json:"hidden_size"`
	NumHeads             int      `json:"num_heads"`
	IntermediateSize     int      `json:"intermediate_size"`
	NumLayers            int      `json:"num_layers"`
	NumHashBuckets       int      `json:"num_hash_buckets"`
	NumHashFunctions     int      `json:"num_hash_functions"`
	HashPrimes           []int    `json:"hash_primes"`
	DownsamplingRate     int      `json:"downsampling_rate"`
	UpsamplingKernelSize int      `json:"upsampling_kernel_size"`
	LocalStride          int      `json:"local_stride"`
	LayerNormEps         float32  `json:"layer_norm_eps"`
	CharDim              int      `json:"char_dim"`
	TypeDim              int      `json:"type_dim"`
	BiaffDim             int      `json:"biaff_dim"`
	AbstainBias          float32  `json:"abstain_bias"`
	Itos                 []string `json:"itos"`
	Prefixes             []string `json:"prefixes"`
	StripValues          []int    `json:"strip_values"`
}

type safetensorsEntry struct {
	Dtype       string `json:"dtype"`
	Shape       []int  `json:"shape"`
	DataOffsets [2]int `json:"data_offsets"`
}

type q8Matrix struct {
	Rows    int
	Cols    int
	Q       []int8
	Scales  []float32
	RowSums []int32
}

type f32Tensor struct {
	Shape []int
	Data  []float32
}

type linearLayer struct {
	Weight q8Matrix
	Bias   []float32
}

type f32Linear struct {
	Rows   int
	Cols   int
	Weight []float32
	Bias   []float32
}

type layerNormParams struct {
	Weight []float32
	Bias   []float32
}

type bertLayerWeights struct {
	Query   linearLayer
	Key     linearLayer
	Value   linearLayer
	AttnOut linearLayer
	AttnLN  layerNormParams
	Inter   linearLayer
	OutFF   linearLayer
	OutLN   layerNormParams
}

// Model holds read-only quantized CANINE-C backbone weights and task heads for concurrent CPU inference.
type Model struct {
	Meta Meta

	hashTables   []q8Matrix
	posPlusType0 []float32
	embLN        layerNormParams
	initEncoder  bertLayerWeights
	c2mConvW     q8Matrix
	c2mConvBias  []float32
	c2mLN        layerNormParams
	encoder      []bertLayerWeights
	projConvW    q8Matrix
	projConvBias []float32
	projLN       layerNormParams
	finalEncoder bertLayerWeights

	chEmb      []float32
	tyEmb      []float32
	span0      f32Linear
	span2      f32Linear
	startProj  f32Linear
	endProj    f32Linear
	biaffW     []float32
	biaffScale float32
	prefixHead f32Linear
	stripHead  f32Linear

	stoi map[rune]int
	pad  int
	cls  int
	cjk  int
	kana int
	hang int
	oth  int
}

// LoadCached returns a shared read-only Model keyed by cleaned file path, size, and mtime.
func LoadCached(path string) (*Model, error) {
	cleanPath := filepath.Clean(path)
	info, err := os.Stat(cleanPath)
	if err != nil {
		return nil, fmt.Errorf("stat canine model %q failed, %w", path, err)
	}
	key := cacheKey{
		path:    cleanPath,
		size:    info.Size(),
		modNano: info.ModTime().UnixNano(),
	}

	// Fast path: reuse already decoded immutable model when file metadata matches.
	modelCacheMu.RLock()
	cached := modelCache[key]
	if cached != nil {
		cached.lastUsed.Store(modelCacheTick.Add(1))
	}
	modelCacheMu.RUnlock()
	if cached != nil {
		return cached.model, nil
	}

	// Decode outside lock, then double-check, evict stale revisions / LRU entries across paths, and store.
	loaded, err := Load(cleanPath)
	if err != nil {
		return nil, err
	}

	modelCacheMu.Lock()
	defer modelCacheMu.Unlock()
	if existing := modelCache[key]; existing != nil {
		existing.lastUsed.Store(modelCacheTick.Add(1))
		return existing.model, nil
	}
	for k := range modelCache {
		if k.path == cleanPath {
			delete(modelCache, k)
		}
	}
	for len(modelCache) >= maxCachedModels {
		var lruKey cacheKey
		var lruUsed uint64
		first := true
		for k, entry := range modelCache {
			used := entry.lastUsed.Load()
			if first || used < lruUsed {
				lruKey = k
				lruUsed = used
				first = false
			}
		}
		delete(modelCache, lruKey)
	}
	entry := &cachedModelEntry{model: loaded}
	entry.lastUsed.Store(modelCacheTick.Add(1))
	modelCache[key] = entry
	return loaded, nil
}

// Load reads a pruned per-channel INT8 model from a standard safetensors file.
func Load(path string) (*Model, error) {
	// Read safetensors file and validate 8-byte header length prefix.
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read canine model %q failed, %w", path, err)
	}
	if len(raw) < 10 {
		return nil, fmt.Errorf("invalid safetensors file %q: too short", path)
	}
	hdrLen := binary.LittleEndian.Uint64(raw[:8])
	if hdrLen == 0 || hdrLen > uint64(len(raw)-8) {
		return nil, fmt.Errorf("corrupt safetensors header length %d in %q", hdrLen, path)
	}

	// Parse header entries and extract model metadata from __metadata__.config_json.
	var header map[string]json.RawMessage
	if err := json.Unmarshal(raw[8:8+hdrLen], &header); err != nil {
		return nil, fmt.Errorf("decode safetensors header failed, %w", err)
	}
	meta, err := parseMetadata(header["__metadata__"])
	if err != nil {
		return nil, fmt.Errorf("parse safetensors metadata failed, %w", err)
	}
	dataBuf := raw[8+hdrLen:]

	// Index tensor descriptors and decode quantized/float32 payloads.
	entries := make(map[string]safetensorsEntry, len(header))
	for name, rawEntry := range header {
		if name == "__metadata__" {
			continue
		}
		var e safetensorsEntry
		if err := json.Unmarshal(rawEntry, &e); err != nil {
			return nil, fmt.Errorf("decode safetensors entry %q failed, %w", name, err)
		}
		entries[name] = e
	}

	q8Map := make(map[string]q8Matrix, 128)
	f32Map := make(map[string]f32Tensor, 256)
	for name, e := range entries {
		switch e.Dtype {
		case "I8":
			scaleEntry, ok := entries[name+scaleSuffix]
			if !ok {
				return nil, fmt.Errorf("missing per-channel scale tensor %q", name+scaleSuffix)
			}
			qm, err := decodeSafetensorsQ8(e, scaleEntry, dataBuf)
			if err != nil {
				return nil, fmt.Errorf("decode q8 tensor %q failed, %w", name, err)
			}
			q8Map[name] = qm
		case "F32":
			if strings.HasSuffix(name, scaleSuffix) {
				continue
			}
			ft, err := decodeSafetensorsF32(e, dataBuf)
			if err != nil {
				return nil, fmt.Errorf("decode f32 tensor %q failed, %w", name, err)
			}
			f32Map[name] = ft
		default:
			return nil, fmt.Errorf("unsupported tensor dtype %q for %q", e.Dtype, name)
		}
	}

	m := &Model{Meta: meta}
	if err := m.bindWeights(q8Map, f32Map); err != nil {
		return nil, fmt.Errorf("bind canine weights failed, %w", err)
	}
	m.buildCharVocab()
	return m, nil
}

func parseMetadata(rawMeta json.RawMessage) (Meta, error) {
	if len(rawMeta) == 0 {
		return Meta{}, fmt.Errorf("missing __metadata__ section")
	}
	var kv map[string]string
	if err := json.Unmarshal(rawMeta, &kv); err != nil {
		return Meta{}, fmt.Errorf("decode __metadata__ failed, %w", err)
	}
	cfgJSON, ok := kv["config_json"]
	if !ok || cfgJSON == "" {
		return Meta{}, fmt.Errorf("missing __metadata__.config_json")
	}
	var meta Meta
	if err := json.Unmarshal([]byte(cfgJSON), &meta); err != nil {
		return Meta{}, fmt.Errorf("decode config_json failed, %w", err)
	}
	if err := validateMeta(&meta); err != nil {
		return Meta{}, err
	}
	return meta, nil
}

func validateMeta(m *Meta) error {
	if m.HiddenSize <= 0 || m.IntermediateSize <= 0 || m.NumHeads <= 0 || m.HiddenSize%m.NumHeads != 0 {
		return fmt.Errorf("invalid hidden_size=%d intermediate_size=%d num_heads=%d", m.HiddenSize, m.IntermediateSize, m.NumHeads)
	}
	if m.NumHashFunctions <= 0 || m.HiddenSize%m.NumHashFunctions != 0 {
		return fmt.Errorf("invalid hidden_size=%d num_hash_functions=%d", m.HiddenSize, m.NumHashFunctions)
	}
	if m.NumLayers <= 0 || m.MaxLen < 4 {
		return fmt.Errorf("invalid num_layers=%d max_len=%d", m.NumLayers, m.MaxLen)
	}
	if len(m.HashPrimes) != m.NumHashFunctions || m.NumHashBuckets <= 0 {
		return fmt.Errorf("invalid hash config functions=%d buckets=%d", m.NumHashFunctions, m.NumHashBuckets)
	}
	for _, p := range m.HashPrimes {
		if p <= 0 {
			return fmt.Errorf("invalid hash_prime=%d", p)
		}
	}
	if m.DownsamplingRate <= 0 || m.DownsamplingRate > m.MaxLen || m.UpsamplingKernelSize <= 0 || m.LocalStride <= 0 {
		return fmt.Errorf("invalid conv/local stride params rate=%d max_len=%d", m.DownsamplingRate, m.MaxLen)
	}
	if m.LayerNormEps <= 0 || math.IsNaN(float64(m.LayerNormEps)) || math.IsInf(float64(m.LayerNormEps), 0) {
		return fmt.Errorf("invalid layer_norm_eps=%v", m.LayerNormEps)
	}
	if m.CharDim <= 0 || m.TypeDim <= 0 || m.BiaffDim <= 0 {
		return fmt.Errorf("invalid head dims char_dim=%d type_dim=%d biaff_dim=%d", m.CharDim, m.TypeDim, m.BiaffDim)
	}
	if len(m.Prefixes) == 0 || len(m.StripValues) == 0 || len(m.Itos) < 6 {
		return fmt.Errorf("missing vocab/prefix/strip metadata")
	}
	return nil
}

func decodeSafetensorsQ8(we, se safetensorsEntry, buf []byte) (q8Matrix, error) {
	if len(we.Shape) != 2 {
		return q8Matrix{}, fmt.Errorf("expected 2D q8 shape, got %v", we.Shape)
	}
	rows, cols := we.Shape[0], we.Shape[1]
	wStart, wEnd := we.DataOffsets[0], we.DataOffsets[1]
	sStart, sEnd := se.DataOffsets[0], se.DataOffsets[1]
	if se.Dtype != "F32" || len(se.Shape) != 1 || se.Shape[0] != rows {
		return q8Matrix{}, fmt.Errorf("invalid scale shape %v dtype %q for rows=%d", se.Shape, se.Dtype, rows)
	}
	if wStart < 0 || wEnd < wStart || wEnd > len(buf) || wEnd-wStart != rows*cols ||
		sStart < 0 || sEnd < sStart || sEnd > len(buf) || sEnd-sStart != rows*4 {
		return q8Matrix{}, fmt.Errorf("out-of-bounds q8 slice (%d, %d)", rows, cols)
	}

	q := make([]int8, rows*cols)
	rowSums := make([]int32, rows)
	rawW := buf[wStart:wEnd]
	for r := range rows {
		rowOff := r * cols
		var sum int32
		for c := range cols {
			v := int8(rawW[rowOff+c])
			q[rowOff+c] = v
			sum += int32(v)
		}
		rowSums[r] = sum
	}
	scales := make([]float32, rows)
	sRaw := buf[sStart:sEnd]
	for i := range rows {
		scales[i] = math.Float32frombits(binary.LittleEndian.Uint32(sRaw[i*4 : i*4+4]))
	}
	return q8Matrix{Rows: rows, Cols: cols, Q: q, Scales: scales, RowSums: rowSums}, nil
}

func decodeSafetensorsF32(e safetensorsEntry, buf []byte) (f32Tensor, error) {
	elems := 1
	for _, d := range e.Shape {
		elems *= d
	}
	start, end := e.DataOffsets[0], e.DataOffsets[1]
	if start < 0 || end < start || end > len(buf) || end-start != elems*4 {
		return f32Tensor{}, fmt.Errorf("out-of-bounds f32 slice shape=%v offsets=%v", e.Shape, e.DataOffsets)
	}
	out := make([]float32, elems)
	raw := buf[start:end]
	for i := range elems {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[i*4 : i*4+4]))
	}
	return f32Tensor{Shape: e.Shape, Data: out}, nil
}

func (m *Model) bindWeights(q8Map map[string]q8Matrix, f32Map map[string]f32Tensor) error {
	getQ8 := func(name string, rows, cols int) (q8Matrix, error) {
		qm, ok := q8Map[name]
		if !ok {
			return q8Matrix{}, fmt.Errorf("missing tensor %q", name)
		}
		if rows > 0 && (qm.Rows != rows || qm.Cols != cols) {
			return q8Matrix{}, fmt.Errorf("tensor %q shape mismatch: got [%d,%d], want [%d,%d]", name, qm.Rows, qm.Cols, rows, cols)
		}
		return qm, nil
	}
	getF32 := func(name string, wantLen int) ([]float32, error) {
		ft, ok := f32Map[name]
		if !ok {
			return nil, fmt.Errorf("missing tensor %q", name)
		}
		if wantLen > 0 && len(ft.Data) != wantLen {
			return nil, fmt.Errorf("tensor %q len=%d, want %d", name, len(ft.Data), wantLen)
		}
		return ft.Data, nil
	}
	getF32Linear := func(wName, bName string) (f32Linear, error) {
		wt, ok := f32Map[wName]
		if !ok || len(wt.Shape) != 2 {
			return f32Linear{}, fmt.Errorf("missing/invalid 2D tensor %q", wName)
		}
		b, err := getF32(bName, wt.Shape[0])
		if err != nil {
			return f32Linear{}, err
		}
		return f32Linear{Rows: wt.Shape[0], Cols: wt.Shape[1], Weight: wt.Data, Bias: b}, nil
	}

	h := m.Meta.HiddenSize
	inter := m.Meta.IntermediateSize

	// Bind character and position embeddings.
	m.hashTables = make([]q8Matrix, m.Meta.NumHashFunctions)
	shardDim := h / m.Meta.NumHashFunctions
	for i := range m.Meta.NumHashFunctions {
		qm, err := getQ8(fmt.Sprintf("char_embeddings.hash_%d.weight", i), m.Meta.NumHashBuckets, shardDim)
		if err != nil {
			return err
		}
		m.hashTables[i] = qm
	}
	var err error
	if m.posPlusType0, err = getF32("char_embeddings.pos_plus_type0", m.Meta.MaxLen*h); err != nil {
		return err
	}
	if m.embLN.Weight, err = getF32("char_embeddings.LayerNorm.weight", h); err != nil {
		return err
	}
	if m.embLN.Bias, err = getF32("char_embeddings.LayerNorm.bias", h); err != nil {
		return err
	}

	bindBert := func(prefix string) (bertLayerWeights, error) {
		var bw bertLayerWeights
		var e error
		bindLin := func(part string, rows, cols int) (linearLayer, error) {
			w, err := getQ8(prefix+"."+part+".weight", rows, cols)
			if err != nil {
				return linearLayer{}, err
			}
			b, err := getF32(prefix+"."+part+".bias", rows)
			if err != nil {
				return linearLayer{}, err
			}
			return linearLayer{Weight: w, Bias: b}, nil
		}
		if bw.Query, e = bindLin("attention.self.query", h, h); e != nil {
			return bw, e
		}
		if bw.Key, e = bindLin("attention.self.key", h, h); e != nil {
			return bw, e
		}
		if bw.Value, e = bindLin("attention.self.value", h, h); e != nil {
			return bw, e
		}
		if bw.AttnOut, e = bindLin("attention.output.dense", h, h); e != nil {
			return bw, e
		}
		if bw.AttnLN.Weight, e = getF32(prefix+".attention.output.LayerNorm.weight", h); e != nil {
			return bw, e
		}
		if bw.AttnLN.Bias, e = getF32(prefix+".attention.output.LayerNorm.bias", h); e != nil {
			return bw, e
		}
		if bw.Inter, e = bindLin("intermediate.dense", inter, h); e != nil {
			return bw, e
		}
		if bw.OutFF, e = bindLin("output.dense", h, inter); e != nil {
			return bw, e
		}
		if bw.OutLN.Weight, e = getF32(prefix+".output.LayerNorm.weight", h); e != nil {
			return bw, e
		}
		if bw.OutLN.Bias, e = getF32(prefix+".output.LayerNorm.bias", h); e != nil {
			return bw, e
		}
		return bw, nil
	}

	// Bind initial encoder, conv downsampler, deep encoder layers, upsampling projection, and final encoder.
	if m.initEncoder, err = bindBert("initial_char_encoder.layer.0"); err != nil {
		return err
	}
	if m.c2mConvW, err = getQ8("chars_to_molecules.conv.weight", h, m.Meta.DownsamplingRate*h); err != nil {
		return err
	}
	if m.c2mConvBias, err = getF32("chars_to_molecules.conv.bias", h); err != nil {
		return err
	}
	if m.c2mLN.Weight, err = getF32("chars_to_molecules.LayerNorm.weight", h); err != nil {
		return err
	}
	if m.c2mLN.Bias, err = getF32("chars_to_molecules.LayerNorm.bias", h); err != nil {
		return err
	}

	m.encoder = make([]bertLayerWeights, m.Meta.NumLayers)
	for i := range m.Meta.NumLayers {
		if m.encoder[i], err = bindBert(fmt.Sprintf("encoder.layer.%d", i)); err != nil {
			return err
		}
	}

	if m.projConvW, err = getQ8("projection.conv.weight", h, m.Meta.UpsamplingKernelSize*2*h); err != nil {
		return err
	}
	if m.projConvBias, err = getF32("projection.conv.bias", h); err != nil {
		return err
	}
	if m.projLN.Weight, err = getF32("projection.LayerNorm.weight", h); err != nil {
		return err
	}
	if m.projLN.Bias, err = getF32("projection.LayerNorm.bias", h); err != nil {
		return err
	}
	if m.finalEncoder, err = bindBert("final_char_encoder.layer.0"); err != nil {
		return err
	}

	// Bind task-specific biaffine span, prefix, and strip heads.
	if m.chEmb, err = getF32("head.ch.weight", len(m.Meta.Itos)*m.Meta.CharDim); err != nil {
		return err
	}
	if m.tyEmb, err = getF32("head.ty.weight", 8*m.Meta.TypeDim); err != nil {
		return err
	}
	featDim := h + m.Meta.CharDim + m.Meta.TypeDim
	if m.span0, err = getF32Linear("head.span.0.weight", "head.span.0.bias"); err != nil {
		return err
	}
	if m.span0.Rows <= 0 || m.span0.Cols != featDim {
		return fmt.Errorf("head.span.0.weight shape [%d,%d] mismatches feat_dim=%d", m.span0.Rows, m.span0.Cols, featDim)
	}
	if m.span2, err = getF32Linear("head.span.2.weight", "head.span.2.bias"); err != nil {
		return err
	}
	if m.span2.Rows != 2 || m.span2.Cols != m.span0.Rows {
		return fmt.Errorf("head.span.2.weight shape [%d,%d] mismatches [2,%d]", m.span2.Rows, m.span2.Cols, m.span0.Rows)
	}
	if m.startProj, err = getF32Linear("head.start_proj.weight", "head.start_proj.bias"); err != nil {
		return err
	}
	if m.startProj.Rows != m.Meta.BiaffDim || m.startProj.Cols != featDim {
		return fmt.Errorf("head.start_proj.weight shape [%d,%d] mismatches [%d,%d]",
			m.startProj.Rows, m.startProj.Cols, m.Meta.BiaffDim, featDim)
	}
	if m.endProj, err = getF32Linear("head.end_proj.weight", "head.end_proj.bias"); err != nil {
		return err
	}
	if m.endProj.Rows != m.Meta.BiaffDim || m.endProj.Cols != featDim {
		return fmt.Errorf("head.end_proj.weight shape [%d,%d] mismatches [%d,%d]",
			m.endProj.Rows, m.endProj.Cols, m.Meta.BiaffDim, featDim)
	}
	if m.biaffW, err = getF32("head.biaff_w", m.Meta.BiaffDim*m.Meta.BiaffDim); err != nil {
		return err
	}
	m.biaffScale = float32(1.0 / math.Sqrt(float64(m.Meta.BiaffDim)))
	if m.prefixHead, err = getF32Linear("head.prefix.weight", "head.prefix.bias"); err != nil {
		return err
	}
	if m.prefixHead.Rows != len(m.Meta.Prefixes) || m.prefixHead.Cols != h {
		return fmt.Errorf("head.prefix.weight shape [%d,%d] mismatches prefixes=%d hidden=%d",
			m.prefixHead.Rows, m.prefixHead.Cols, len(m.Meta.Prefixes), h)
	}
	if m.stripHead, err = getF32Linear("head.strip.weight", "head.strip.bias"); err != nil {
		return err
	}
	if m.stripHead.Rows != len(m.Meta.StripValues) || m.stripHead.Cols != h {
		return fmt.Errorf("head.strip.weight shape [%d,%d] mismatches strip_values=%d hidden=%d",
			m.stripHead.Rows, m.stripHead.Cols, len(m.Meta.StripValues), h)
	}
	return nil
}

func (m *Model) buildCharVocab() {
	m.stoi = make(map[rune]int, len(m.Meta.Itos))
	for i, tok := range m.Meta.Itos {
		switch tok {
		case "<pad>":
			m.pad = i
		case "<cls>":
			m.cls = i
		case "<cjk>":
			m.cjk = i
		case "<kana>":
			m.kana = i
		case "<hangul>":
			m.hang = i
		case "<other>":
			m.oth = i
		default:
			rs := []rune(tok)
			if len(rs) == 1 {
				m.stoi[rs[0]] = i
			}
		}
	}
}
