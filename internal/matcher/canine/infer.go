package canine

import (
	"math"
	"regexp"
	"strings"
	"sync/atomic"
)

const maxSpanLen = 28

var (
	chunkRe        = regexp.MustCompile(`[A-Za-z]+|\d+`)
	activePredicts atomic.Int32
)

// Prediction holds the extracted JAV ID and supporting calibrated span confidence.
type Prediction struct {
	Code         string
	RawSpan      string
	Prefix       string
	Strip        int
	Confidence   float32
	SpanStart    int
	SpanEnd      int
	PrefixIdx    int
	StripIdx     int
	AbstainScore float32
	BestScore    float32
}

// Predict extracts a canonical JAV ID from a filename or path snippet using CPU INT8 weights.
func (m *Model) Predict(raw string) Prediction {
	activePredicts.Add(1)
	defer activePredicts.Add(-1)
	// Trim input and map runes into CANINE codepoints ([CLS] + runes + [SEP]),
	// padding sequences shorter than downsampling rate for Conv1d(k=4, s=4).
	runes := []rune(raw)
	maxChars := m.Meta.MaxLen - 2
	if len(runes) > maxChars {
		runes = runes[:maxChars]
	}
	tlen := len(runes) + 2
	tSeq := max(tlen, m.Meta.DownsamplingRate)
	charSeqLen := len(runes) + 1 // [CLS] + characters (without [SEP])

	h := m.Meta.HiddenSize
	inter := m.Meta.IntermediateSize
	rate := m.Meta.DownsamplingRate
	scratch := acquireScratch(tSeq, h, inter)
	defer releaseScratch(scratch)

	tok := scratch.tok
	tmask := scratch.tmask
	clear(tok)
	clear(tmask)
	tok[0] = 57344
	tmask[0] = true
	for i, r := range runes {
		tok[i+1] = int(r)
		tmask[i+1] = true
	}
	tok[len(runes)+1] = 57345
	tmask[len(runes)+1] = true

	// Build initial character embeddings (8 hash buckets + position + token_type0 + LayerNorm).
	scratch.emb = growF32(scratch.emb, tSeq*h)
	m.embedTokens(tok, tSeq, scratch.emb)

	// Run initial local encoder and downsample characters to molecule representations.
	scratch.initChar = growF32(scratch.initChar, tSeq*h)
	runBertLayer(scratch.emb, tmask, tSeq, h, m.Meta.NumHeads, inter, m.Meta.LayerNormEps,
		m.Meta.LocalStride, &m.initEncoder, scratch, scratch.initChar)

	molLen := tSeq / rate
	scratch.molecules = growF32(scratch.molecules, molLen*h)
	m.charsToMolecules(scratch.initChar, tSeq, molLen, scratch.molecules)
	if cap(scratch.molMask) < molLen {
		scratch.molMask = make([]bool, molLen)
	} else {
		scratch.molMask = scratch.molMask[:molLen]
	}
	fillDownsampleMask(tmask, tSeq, rate, molLen, scratch.molMask)

	// Run the deep BERT stack on the downsampled molecule sequence.
	scratch.molCur = growF32(scratch.molCur, molLen*h)
	scratch.molNext = growF32(scratch.molNext, molLen*h)
	molCur := scratch.molCur
	molNext := scratch.molNext
	copy(molCur, scratch.molecules)
	for i := range m.encoder {
		runBertLayer(molCur, scratch.molMask, molLen, h, m.Meta.NumHeads, inter, m.Meta.LayerNormEps,
			0, &m.encoder[i], scratch, molNext)
		molCur, molNext = molNext, molCur
	}

	// Repeat molecules back to character length, project via Conv1d, and run final char encoder.
	scratch.projIn = growF32(scratch.projIn, tSeq*2*h)
	for t := range tSeq {
		dst := scratch.projIn[t*2*h : (t+1)*2*h]
		copy(dst[:h], scratch.initChar[t*h:(t+1)*h])
		molIdx := min(t/rate+1, molLen-1)
		copy(dst[h:], molCur[molIdx*h:(molIdx+1)*h])
	}
	scratch.projOut = growF32(scratch.projOut, tSeq*h)
	m.convProjection(scratch.projIn, tSeq, scratch)
	finalChar := scratch.emb // reuse emb buffer safely
	runBertLayer(scratch.projOut, tmask, tSeq, h, m.Meta.NumHeads, inter, m.Meta.LayerNormEps,
		0, &m.finalEncoder, scratch, finalChar)

	// Concatenate fine char/type priors and decode optimal span, prefix, and zero adjustment.
	return m.decodeHeads(runes, finalChar[:charSeqLen*h], charSeqLen, scratch)
}

func (m *Model) embedTokens(tok []int, seqLen int, out []float32) {
	h := m.Meta.HiddenSize
	shardDim := h / m.Meta.NumHashFunctions
	buckets := m.Meta.NumHashBuckets
	for t := range seqLen {
		dst := out[t*h : (t+1)*h]
		cp := tok[t]
		posRow := m.posPlusType0[t*h : (t+1)*h]
		for hi, prime := range m.Meta.HashPrimes {
			bIdx := ((cp + 1) * prime) % buckets
			if bIdx < 0 {
				bIdx += buckets
			}
			qm := m.hashTables[hi]
			qRow := qm.Q[bIdx*shardDim : (bIdx+1)*shardDim]
			sc := qm.Scales[bIdx]
			off := hi * shardDim
			for d := range shardDim {
				dst[off+d] = float32(qRow[d])*sc + posRow[off+d]
			}
		}
	}
	layerNorm(out, seqLen, h, m.embLN, m.Meta.LayerNormEps, out)
}

func (m *Model) charsToMolecules(initChar []float32, tSeq, molLen int, out []float32) {
	h := m.Meta.HiddenSize
	rate := m.Meta.DownsamplingRate

	// Molecule 0 preserves the [CLS] character representation.
	copy(out[:h], initChar[:h])

	// Conv1d(k=4, s=4) produces molLen downsampled slots; Canine drops the last slot and keeps molLen-1.
	if molLen > 1 {
		downOut := out[h:]
		matMulQ8(initChar[:(molLen-1)*rate*h], molLen-1, m.c2mConvW, m.c2mConvBias, downOut)
		applyGELU(downOut)
	}
	layerNorm(out, molLen, h, m.c2mLN, m.Meta.LayerNormEps, out)
}

func fillDownsampleMask(tmask []bool, tSeq, rate, molLen int, mm []bool) {
	mm[0] = true
	for i := range molLen - 1 {
		base := i * rate
		valid := false
		for k := range rate {
			if base+k < tSeq && tmask[base+k] {
				valid = true
				break
			}
		}
		mm[i+1] = valid
	}
}

func (m *Model) convProjection(projIn []float32, tSeq int, scratch *bertScratch) {
	h := m.Meta.HiddenSize
	inCh := 2 * h
	kSize := m.Meta.UpsamplingKernelSize
	padBeg := (kSize - 1) / 2 // 1 for k=4

	// Build padded flattened windows [tSeq, kSize*inCh] matching ConstantPad1d((1,2), 0).
	winDim := kSize * inCh
	scratch.projWin = growF32(scratch.projWin, tSeq*winDim)
	windows := scratch.projWin
	clear(windows)
	for t := range tSeq {
		dst := windows[t*winDim : (t+1)*winDim]
		for kk := range kSize {
			srcIdx := t + kk - padBeg
			if srcIdx >= 0 && srcIdx < tSeq {
				copy(dst[kk*inCh:(kk+1)*inCh], projIn[srcIdx*inCh:(srcIdx+1)*inCh])
			}
		}
	}

	matMulQ8(windows, tSeq, m.projConvW, m.projConvBias, scratch.projOut)
	applyGELU(scratch.projOut)
	layerNorm(scratch.projOut, tSeq, h, m.projLN, m.Meta.LayerNormEps, scratch.projOut)
}

func (m *Model) decodeHeads(runes []rune, charHidden []float32, charLen int, scratch *bertScratch) Prediction {
	h := m.Meta.HiddenSize
	cDim := m.Meta.CharDim
	tDim := m.Meta.TypeDim
	featDim := h + cDim + tDim

	// Build concatenated feature vectors [charLen, h + charDim + typeDim].
	scratch.feat = growF32(scratch.feat, charLen*featDim)
	feat := scratch.feat
	for i := range charLen {
		dst := feat[i*featDim : (i+1)*featDim]
		copy(dst[:h], charHidden[i*h:(i+1)*h])
		var cid, cty int
		if i == 0 {
			cid = 0
			cty = 0
		} else {
			r := runes[i-1]
			cid = m.charID(r)
			cty = charType(r)
		}
		copy(dst[h:h+cDim], m.chEmb[cid*cDim:(cid+1)*cDim])
		copy(dst[h+cDim:], m.tyEmb[cty*tDim:(cty+1)*tDim])
	}

	// Evaluate span unary head: Linear(featDim->256) + GELU + Linear(256->2).
	scratch.spanMid = growF32(scratch.spanMid, charLen*m.span0.Rows)
	matMulF32(feat, charLen, m.span0, scratch.spanMid)
	applyGELU(scratch.spanMid)
	scratch.spanSE = growF32(scratch.spanSE, charLen*2)
	spanSE := scratch.spanSE
	matMulF32(scratch.spanMid, charLen, m.span2, spanSE)

	// Evaluate Biaffine start/end projections and multiply start @ biaff_w.
	bDim := m.Meta.BiaffDim
	scratch.hs = growF32(scratch.hs, charLen*bDim)
	scratch.he = growF32(scratch.he, charLen*bDim)
	scratch.hsW = growF32(scratch.hsW, charLen*bDim)
	hs, he, hsW := scratch.hs, scratch.he, scratch.hsW
	matMulF32(feat, charLen, m.startProj, hs)
	matMulF32(feat, charLen, m.endProj, he)

	for i := range charLen {
		si := hs[i*bDim : (i+1)*bDim]
		di := hsW[i*bDim : (i+1)*bDim]
		for col := range bDim {
			var acc float32
			for row := range bDim {
				acc += si[row] * m.biaffW[row*bDim+col]
			}
			di[col] = acc * m.biaffScale
		}
	}

	// Score valid spans ((0,0) abstain + 1<=s<=e<charLen with e-s<28) and track argmax + softmax denom.
	var b0 float32
	for d := range bDim {
		b0 += hsW[d] * he[d]
	}
	absScore := spanSE[0] + spanSE[1] + b0 + m.Meta.AbstainBias

	bestS, bestE := 0, 0
	bestScore := absScore
	validScores := scratch.validScore[:0]
	validScores = append(validScores, absScore)

	for s := 1; s < charLen; s++ {
		sScore := spanSE[s*2]
		swRow := hsW[s*bDim : (s+1)*bDim]
		eMax := min(charLen, s+maxSpanLen)
		for e := s; e < eMax; e++ {
			heRow := he[e*bDim : (e+1)*bDim]
			var dot float32
			for d := range bDim {
				dot += swRow[d] * heRow[d]
			}
			sc := sScore + spanSE[e*2+1] + dot
			validScores = append(validScores, sc)
			if sc > bestScore {
				bestScore = sc
				bestS = s
				bestE = e
			}
		}
	}
	scratch.validScore = validScores

	var expSum float64
	for _, sc := range validScores {
		expSum += math.Exp(float64(sc - bestScore))
	}
	conf := float32(1.0 / expSum)

	if bestS == 0 {
		return Prediction{
			Code:         "",
			Confidence:   conf,
			SpanStart:    0,
			SpanEnd:      0,
			AbstainScore: absScore,
			BestScore:    bestScore,
		}
	}

	// Decode auxiliary prefix and zero-adjustment heads from CLS representation.
	scratch.preLogits = growF32(scratch.preLogits, m.prefixHead.Rows)
	matMulF32(charHidden[:h], 1, m.prefixHead, scratch.preLogits)
	preIdx := argmaxF32(scratch.preLogits)

	scratch.stLogits = growF32(scratch.stLogits, m.stripHead.Rows)
	matMulF32(charHidden[:h], 1, m.stripHead, scratch.stLogits)
	stripIdx := argmaxF32(scratch.stLogits)

	piece := string(runes[bestS-1 : bestE])
	preWord := m.Meta.Prefixes[preIdx]
	stripVal := m.Meta.StripValues[stripIdx]
	code := Assemble(piece, preWord, stripVal)
	return Prediction{
		Code:         code,
		RawSpan:      piece,
		Prefix:       preWord,
		Strip:        stripVal,
		Confidence:   conf,
		SpanStart:    bestS,
		SpanEnd:      bestE,
		PrefixIdx:    preIdx,
		StripIdx:     stripIdx,
		AbstainScore: absScore,
		BestScore:    bestScore,
	}
}

func (m *Model) charID(r rune) int {
	if id, ok := m.stoi[r]; ok && id != 0 {
		return id
	}
	if (0x4E00 <= r && r <= 0x9FFF) || (0x3400 <= r && r <= 0x4DBF) {
		return m.cjk
	}
	if (0x3040 <= r && r <= 0x30FF) || (0x31F0 <= r && r <= 0x31FF) {
		return m.kana
	}
	if (0xAC00 <= r && r <= 0xD7AF) || (0x1100 <= r && r <= 0x11FF) {
		return m.hang
	}
	return m.oth
}

func charType(r rune) int {
	switch {
	case 'A' <= r && r <= 'Z':
		return 1
	case 'a' <= r && r <= 'z':
		return 2
	case '0' <= r && r <= '9':
		return 3
	case r == '-' || r == '_' || r == '.' || r == '/' || r == ' ':
		return 4
	case r == '[' || r == ']' || r == '(' || r == ')' || r == '【' || r == '】' || r == '（' || r == '）':
		return 5
	case r == '@':
		return 6
	default:
		return 7
	}
}

func argmaxF32(xs []float32) int {
	best := 0
	for i := 1; i < len(xs); i++ {
		if xs[i] > xs[best] {
			best = i
		}
	}
	return best
}

// Canonical formats an ID string into upper-case hyphen-joined alphanumeric chunks preserving padding.
func Canonical(s string) string {
	if s == "" {
		return ""
	}
	raw := chunkRe.FindAllString(strings.ToUpper(s), -1)
	filtered := make([]string, 0, len(raw))
	for _, c := range raw {
		if c != "PPV" {
			filtered = append(filtered, c)
		}
	}
	return strings.Join(filtered, "-")
}

// Assemble reconstructs the canonical ID from span substring, optional missing series prefix,
// and bidirectional leading-zero adjustment matching Python data.assemble.
func Assemble(piece, prefix string, k int) string {
	s := adjustZeros(piece, k)
	if prefix == "" {
		return s
	}
	cp := Canonical(prefix)
	if s == cp || strings.HasPrefix(s, cp+"-") {
		return s
	}
	return prefix + "-" + s
}

func adjustZeros(s string, k int) string {
	can := Canonical(s)
	if can == "" {
		return ""
	}
	cs := chunkRe.FindAllString(can, -1)
	if len(cs) >= 2 && cs[len(cs)-2] == "T" && isAllDigits(cs[len(cs)-1]) && len(cs[len(cs)-1]) >= 5 {
		num := cs[len(cs)-1]
		if num[:2] == "28" || num[:2] == "38" {
			cs = append(cs[:len(cs)-2], "T"+num[:2], num[2:])
		}
	}

	lastDigit := -1
	for i := len(cs) - 1; i >= 0; i-- {
		if isAllDigits(cs[i]) {
			lastDigit = i
			break
		}
	}
	if lastDigit >= 0 {
		n := cs[lastDigit]
		if k > 0 {
			trimmed := strings.TrimLeft(n, "0")
			zeros := len(n) - len(trimmed)
			if k < zeros {
				cs[lastDigit] = n[k:]
			} else if trimmed != "" {
				cs[lastDigit] = trimmed
			} else {
				cs[lastDigit] = "0"
			}
		} else if k < 0 {
			cs[lastDigit] = strings.Repeat("0", -k) + n
		}
	}
	return strings.Join(cs, "-")
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := range s {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
