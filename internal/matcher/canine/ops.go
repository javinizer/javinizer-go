package canine

import (
	"math"
	"runtime"
	"sync"
	"unsafe"
)

const (
	geluInvSqrt2 = float32(0.7071067811865476)
	expLn2       = float32(0.6931471805599453)
	expInvLn2    = float32(1.4426950408889634)
)

// matMulQ8 multiplies x [seq, in] by quantized row-major w [out, in] + optional bias,
// using W8A8 integer SIMD kernels when supported and tiling 4 tokens across bounded workers.
func matMulQ8(x []float32, seq int, w q8Matrix, bias []float32, out []float32) {
	in := w.Cols
	outDim := w.Rows
	if in <= 0 || seq <= 0 || outDim <= 0 {
		return
	}
	work := seq * outDim * in
	workers := min(runtime.GOMAXPROCS(0), 4)
	if activePredicts.Load() > 1 {
		workers = 1
	}

	if useW8A8 && len(w.RowSums) == outDim {
		qs := acquireQuantScratch(seq, in)
		defer releaseQuantScratch(qs)
		quantizeRowsU7(x, seq, in, qs)
		if workers <= 1 || work < 1_000_000 || outDim < workers*16 {
			matMulQ8RowsW8A8(qs, seq, w, bias, out, 0, outDim)
			return
		}
		var wg sync.WaitGroup
		step := (outDim + workers - 1) / workers
		for start := 0; start < outDim; start += step {
			end := min(start+step, outDim)
			wg.Add(1)
			go func(r0, r1 int) {
				defer wg.Done()
				matMulQ8RowsW8A8(qs, seq, w, bias, out, r0, r1)
			}(start, end)
		}
		wg.Wait()
		return
	}

	if workers <= 1 || work < 1_000_000 || outDim < workers*16 {
		matMulQ8Rows(x, seq, w, bias, out, 0, outDim)
		return
	}

	var wg sync.WaitGroup
	step := (outDim + workers - 1) / workers
	for start := 0; start < outDim; start += step {
		end := min(start+step, outDim)
		wg.Add(1)
		go func(r0, r1 int) {
			defer wg.Done()
			matMulQ8Rows(x, seq, w, bias, out, r0, r1)
		}(start, end)
	}
	wg.Wait()
}

type quantScratch struct {
	u      []uint8
	mins   []float32
	scales []float32
}

var quantPool = sync.Pool{
	New: func() any { return &quantScratch{} },
}

func acquireQuantScratch(seq, in int) *quantScratch {
	qs := quantPool.Get().(*quantScratch)
	needU := seq * in
	if cap(qs.u) < needU {
		qs.u = make([]uint8, needU)
	} else {
		qs.u = qs.u[:needU]
	}
	qs.mins = growF32(qs.mins, seq)
	qs.scales = growF32(qs.scales, seq)
	return qs
}

func releaseQuantScratch(qs *quantScratch) {
	quantPool.Put(qs)
}

func quantizeRowsU7(x []float32, seq, in int, qs *quantScratch) {
	for t := range seq {
		xr := x[t*in : (t+1)*in]
		ur := qs.u[t*in : (t+1)*in]
		_ = xr[in-1]
		_ = ur[in-1]

		xMin, xMax := xr[0], xr[0]
		for k := 1; k < in; k++ {
			v := xr[k]
			if v < xMin {
				xMin = v
			}
			if v > xMax {
				xMax = v
			}
		}
		qs.mins[t] = xMin
		span := xMax - xMin
		if span <= 0 {
			qs.scales[t] = 0
			clear(ur)
			continue
		}
		qs.scales[t] = span / 127.0
		invScale := 127.0 / span
		for k := range in {
			qv := int((xr[k]-xMin)*invScale + 0.5)
			if qv < 0 {
				qv = 0
			} else if qv > 127 {
				qv = 127
			}
			ur[k] = uint8(qv)
		}
	}
}

func matMulQ8RowsW8A8(qs *quantScratch, seq int, w q8Matrix, bias []float32, out []float32, rowStart, rowEnd int) {
	in := w.Cols
	outDim := w.Rows
	if in <= 0 || seq <= 0 || rowStart >= rowEnd {
		return
	}
	t := 0
	for ; t+4 <= seq; t += 4 {
		u0 := qs.u[(t+0)*in : (t+1)*in]
		u1 := qs.u[(t+1)*in : (t+2)*in]
		u2 := qs.u[(t+2)*in : (t+3)*in]
		u3 := qs.u[(t+3)*in : (t+4)*in]
		min0, min1, min2, min3 := qs.mins[t+0], qs.mins[t+1], qs.mins[t+2], qs.mins[t+3]
		sc0, sc1, sc2, sc3 := qs.scales[t+0], qs.scales[t+1], qs.scales[t+2], qs.scales[t+3]
		o0 := out[(t+0)*outDim : (t+1)*outDim]
		o1 := out[(t+1)*outDim : (t+2)*outDim]
		o2 := out[(t+2)*outDim : (t+3)*outDim]
		o3 := out[(t+3)*outDim : (t+4)*outDim]
		for oc := rowStart; oc < rowEnd; oc++ {
			qRow := w.Q[oc*in : (oc+1)*in]
			var dots [4]int32
			dotU7I8x4(&u0[0], &u1[0], &u2[0], &u3[0], &qRow[0], in, &dots)
			rowSum := float32(w.RowSums[oc])
			wScale := w.Scales[oc]
			b := float32(0)
			if bias != nil {
				b = bias[oc]
			}
			o0[oc] = (min0*rowSum+sc0*float32(dots[0]))*wScale + b
			o1[oc] = (min1*rowSum+sc1*float32(dots[1]))*wScale + b
			o2[oc] = (min2*rowSum+sc2*float32(dots[2]))*wScale + b
			o3[oc] = (min3*rowSum+sc3*float32(dots[3]))*wScale + b
		}
	}
	for ; t < seq; t++ {
		ut := qs.u[t*in : (t+1)*in]
		minT := qs.mins[t]
		scT := qs.scales[t]
		ot := out[t*outDim : (t+1)*outDim]
		for oc := rowStart; oc < rowEnd; oc++ {
			qRow := w.Q[oc*in : (oc+1)*in]
			dot := dotU7I8x1(&ut[0], &qRow[0], in)
			b := float32(0)
			if bias != nil {
				b = bias[oc]
			}
			ot[oc] = (minT*float32(w.RowSums[oc])+scT*float32(dot))*w.Scales[oc] + b
		}
	}
}

//nolint:gosec // G103: scalar fallback matches assembly kernel pointer ABI with caller-verified length n
func dotU7I8x1Scalar(up *uint8, qp *int8, n int) int32 {
	if n <= 0 {
		return 0
	}
	u := unsafe.Slice(up, n)
	q := unsafe.Slice(qp, n)
	var sum int32
	k := 0
	for ; k+8 <= n; k += 8 {
		sum += int32(u[k])*int32(q[k]) + int32(u[k+1])*int32(q[k+1]) +
			int32(u[k+2])*int32(q[k+2]) + int32(u[k+3])*int32(q[k+3]) +
			int32(u[k+4])*int32(q[k+4]) + int32(u[k+5])*int32(q[k+5]) +
			int32(u[k+6])*int32(q[k+6]) + int32(u[k+7])*int32(q[k+7])
	}
	for ; k < n; k++ {
		sum += int32(u[k]) * int32(q[k])
	}
	return sum
}

//nolint:gosec // G103: scalar fallback matches assembly kernel pointer ABI with caller-verified length n
func dotU7I8x4Scalar(u0p, u1p, u2p, u3p *uint8, qp *int8, n int, out *[4]int32) {
	if n <= 0 {
		*out = [4]int32{}
		return
	}
	u0 := unsafe.Slice(u0p, n)
	u1 := unsafe.Slice(u1p, n)
	u2 := unsafe.Slice(u2p, n)
	u3 := unsafe.Slice(u3p, n)
	q := unsafe.Slice(qp, n)
	var s0, s1, s2, s3 int32
	k := 0
	for ; k+8 <= n; k += 8 {
		q0, q1, q2, q3 := int32(q[k]), int32(q[k+1]), int32(q[k+2]), int32(q[k+3])
		q4, q5, q6, q7 := int32(q[k+4]), int32(q[k+5]), int32(q[k+6]), int32(q[k+7])
		s0 += int32(u0[k])*q0 + int32(u0[k+1])*q1 + int32(u0[k+2])*q2 + int32(u0[k+3])*q3 + int32(u0[k+4])*q4 + int32(u0[k+5])*q5 + int32(u0[k+6])*q6 + int32(u0[k+7])*q7
		s1 += int32(u1[k])*q0 + int32(u1[k+1])*q1 + int32(u1[k+2])*q2 + int32(u1[k+3])*q3 + int32(u1[k+4])*q4 + int32(u1[k+5])*q5 + int32(u1[k+6])*q6 + int32(u1[k+7])*q7
		s2 += int32(u2[k])*q0 + int32(u2[k+1])*q1 + int32(u2[k+2])*q2 + int32(u2[k+3])*q3 + int32(u2[k+4])*q4 + int32(u2[k+5])*q5 + int32(u2[k+6])*q6 + int32(u2[k+7])*q7
		s3 += int32(u3[k])*q0 + int32(u3[k+1])*q1 + int32(u3[k+2])*q2 + int32(u3[k+3])*q3 + int32(u3[k+4])*q4 + int32(u3[k+5])*q5 + int32(u3[k+6])*q6 + int32(u3[k+7])*q7
	}
	for ; k < n; k++ {
		qi := int32(q[k])
		s0 += int32(u0[k]) * qi
		s1 += int32(u1[k]) * qi
		s2 += int32(u2[k]) * qi
		s3 += int32(u3[k]) * qi
	}
	out[0] = s0
	out[1] = s1
	out[2] = s2
	out[3] = s3
}

func matMulQ8Rows(x []float32, seq int, w q8Matrix, bias []float32, out []float32, rowStart, rowEnd int) {
	in := w.Cols
	outDim := w.Rows
	if in <= 0 || seq <= 0 || rowStart >= rowEnd {
		return
	}
	t := 0
	for ; t+4 <= seq; t += 4 {
		x0 := x[(t+0)*in : (t+1)*in]
		x1 := x[(t+1)*in : (t+2)*in]
		x2 := x[(t+2)*in : (t+3)*in]
		x3 := x[(t+3)*in : (t+4)*in]
		_ = x0[in-1]
		_ = x1[in-1]
		_ = x2[in-1]
		_ = x3[in-1]
		o0 := out[(t+0)*outDim : (t+1)*outDim]
		o1 := out[(t+1)*outDim : (t+2)*outDim]
		o2 := out[(t+2)*outDim : (t+3)*outDim]
		o3 := out[(t+3)*outDim : (t+4)*outDim]
		for oc := rowStart; oc < rowEnd; oc++ {
			qRow := w.Q[oc*in : (oc+1)*in]
			var sums [4]float32
			dotQ8x4(&x0[0], &x1[0], &x2[0], &x3[0], &qRow[0], in, &sums)
			sc := w.Scales[oc]
			b := float32(0)
			if bias != nil {
				b = bias[oc]
			}
			o0[oc] = sums[0]*sc + b
			o1[oc] = sums[1]*sc + b
			o2[oc] = sums[2]*sc + b
			o3[oc] = sums[3]*sc + b
		}
	}
	for ; t < seq; t++ {
		xt := x[t*in : (t+1)*in]
		_ = xt[in-1]
		ot := out[t*outDim : (t+1)*outDim]
		for oc := rowStart; oc < rowEnd; oc++ {
			qRow := w.Q[oc*in : (oc+1)*in]
			s := dotQ8x1(&xt[0], &qRow[0], in)
			b := float32(0)
			if bias != nil {
				b = bias[oc]
			}
			ot[oc] = s*w.Scales[oc] + b
		}
	}
}

//nolint:gosec // G103: scalar fallback matches assembly kernel pointer ABI with caller-verified length n
func dotQ8x1Scalar(xp *float32, qp *int8, n int) float32 {
	if n <= 0 {
		return 0
	}
	x := unsafe.Slice(xp, n)
	q := unsafe.Slice(qp, n)
	var s float32
	k := 0
	for ; k+8 <= n; k += 8 {
		s += x[k]*float32(q[k]) + x[k+1]*float32(q[k+1]) +
			x[k+2]*float32(q[k+2]) + x[k+3]*float32(q[k+3]) +
			x[k+4]*float32(q[k+4]) + x[k+5]*float32(q[k+5]) +
			x[k+6]*float32(q[k+6]) + x[k+7]*float32(q[k+7])
	}
	for ; k < n; k++ {
		s += x[k] * float32(q[k])
	}
	return s
}

//nolint:gosec // G103: scalar fallback matches assembly kernel pointer ABI with caller-verified length n
func dotQ8x4Scalar(x0p, x1p, x2p, x3p *float32, qp *int8, n int, out *[4]float32) {
	if n <= 0 {
		*out = [4]float32{}
		return
	}
	x0 := unsafe.Slice(x0p, n)
	x1 := unsafe.Slice(x1p, n)
	x2 := unsafe.Slice(x2p, n)
	x3 := unsafe.Slice(x3p, n)
	q := unsafe.Slice(qp, n)
	var s0, s1, s2, s3 float32
	k := 0
	for ; k+8 <= n; k += 8 {
		q0, q1, q2, q3 := float32(q[k]), float32(q[k+1]), float32(q[k+2]), float32(q[k+3])
		q4, q5, q6, q7 := float32(q[k+4]), float32(q[k+5]), float32(q[k+6]), float32(q[k+7])
		s0 += x0[k]*q0 + x0[k+1]*q1 + x0[k+2]*q2 + x0[k+3]*q3 + x0[k+4]*q4 + x0[k+5]*q5 + x0[k+6]*q6 + x0[k+7]*q7
		s1 += x1[k]*q0 + x1[k+1]*q1 + x1[k+2]*q2 + x1[k+3]*q3 + x1[k+4]*q4 + x1[k+5]*q5 + x1[k+6]*q6 + x1[k+7]*q7
		s2 += x2[k]*q0 + x2[k+1]*q1 + x2[k+2]*q2 + x2[k+3]*q3 + x2[k+4]*q4 + x2[k+5]*q5 + x2[k+6]*q6 + x2[k+7]*q7
		s3 += x3[k]*q0 + x3[k+1]*q1 + x3[k+2]*q2 + x3[k+3]*q3 + x3[k+4]*q4 + x3[k+5]*q5 + x3[k+6]*q6 + x3[k+7]*q7
	}
	for ; k < n; k++ {
		qf := float32(q[k])
		s0 += x0[k] * qf
		s1 += x1[k] * qf
		s2 += x2[k] * qf
		s3 += x3[k] * qf
	}
	out[0] = s0
	out[1] = s1
	out[2] = s2
	out[3] = s3
}

func matMulF32(x []float32, seq int, l f32Linear, out []float32) {
	in := l.Cols
	outDim := l.Rows
	for t := range seq {
		xt := x[t*in : (t+1)*in]
		ot := out[t*outDim : (t+1)*outDim]
		for oc := range outDim {
			wRow := l.Weight[oc*in : (oc+1)*in]
			var s float32
			k := 0
			for ; k+4 <= in; k += 4 {
				s += xt[k]*wRow[k] + xt[k+1]*wRow[k+1] + xt[k+2]*wRow[k+2] + xt[k+3]*wRow[k+3]
			}
			for ; k < in; k++ {
				s += xt[k] * wRow[k]
			}
			if l.Bias != nil {
				s += l.Bias[oc]
			}
			ot[oc] = s
		}
	}
}

func layerNorm(x []float32, seq, dim int, ln layerNormParams, eps float32, out []float32) {
	invDim := float32(1.0) / float32(dim)
	for t := range seq {
		row := x[t*dim : (t+1)*dim]
		dst := out[t*dim : (t+1)*dim]
		var sum float32
		for _, v := range row {
			sum += v
		}
		mean := sum * invDim
		var sq float32
		for _, v := range row {
			d := v - mean
			sq += d * d
		}
		invStd := float32(1.0 / math.Sqrt(float64(sq*invDim+eps)))
		for i, v := range row {
			dst[i] = (v-mean)*invStd*ln.Weight[i] + ln.Bias[i]
		}
	}
}

func addResidualLayerNorm(x, residual []float32, seq, dim int, ln layerNormParams, eps float32, out []float32) {
	n := seq * dim
	for i := range n {
		out[i] = x[i] + residual[i]
	}
	layerNorm(out, seq, dim, ln, eps, out)
}

func fastExpF32(x float32) float32 {
	if x <= -87.0 {
		return 0
	}
	if x >= 88.0 {
		return float32(math.Exp(float64(x)))
	}
	t := x * expInvLn2
	var k int32
	if t >= 0 {
		k = int32(t + 0.5)
	} else {
		k = int32(t - 0.5)
	}
	r := x - float32(k)*expLn2
	p := float32(1.0) + r*(float32(1.0)+r*(float32(0.5)+r*(float32(0.16666667)+r*(float32(0.041666668)+r*float32(0.008333334)))))
	scale := math.Float32frombits(uint32(k+127) << 23)
	return p * scale
}

func applyGELU(x []float32) {
	for i, v := range x {
		if v <= -6.0 {
			x[i] = 0
			continue
		}
		if v >= 6.0 {
			continue
		}
		ay := v
		if ay < 0 {
			ay = -ay
		}
		ay *= geluInvSqrt2
		t := float32(1.0) / (float32(1.0) + float32(0.3275911)*ay)
		poly := t * (float32(0.254829592) + t*(float32(-0.284496736)+t*(float32(1.421413741)+t*(float32(-1.453152027)+t*float32(1.061405429)))))
		erfa := float32(1.0) - poly*fastExpF32(-ay*ay)
		if v < 0 {
			erfa = -erfa
		}
		x[i] = float32(0.5) * v * (float32(1.0) + erfa)
	}
}

type bertScratch struct {
	q       []float32
	k       []float32
	v       []float32
	ctx     []float32
	attnOut []float32
	scores  []float32
	inter   []float32
	ffOut   []float32

	// Inference working buffers pooled alongside attention scratch to minimize per-call GC allocations.
	emb        []float32
	initChar   []float32
	molecules  []float32
	molCur     []float32
	molNext    []float32
	projIn     []float32
	projOut    []float32
	projWin    []float32
	feat       []float32
	spanMid    []float32
	spanSE     []float32
	hs         []float32
	he         []float32
	hsW        []float32
	validScore []float32
	preLogits  []float32
	stLogits   []float32
	tok        []int
	tmask      []bool
	molMask    []bool
}

var scratchPool = sync.Pool{
	New: func() any { return &bertScratch{} },
}

func growF32(s []float32, need int) []float32 {
	if cap(s) < need {
		return make([]float32, need)
	}
	return s[:need]
}

func acquireScratch(tSeq, h, inter int) *bertScratch {
	s := scratchPool.Get().(*bertScratch)
	s.q = growF32(s.q, tSeq*h)
	s.k = growF32(s.k, tSeq*h)
	s.v = growF32(s.v, tSeq*h)
	s.ctx = growF32(s.ctx, tSeq*h)
	s.attnOut = growF32(s.attnOut, tSeq*h)
	s.scores = growF32(s.scores, tSeq)
	s.inter = growF32(s.inter, tSeq*inter)
	s.ffOut = growF32(s.ffOut, tSeq*h)
	if cap(s.tok) < tSeq {
		s.tok = make([]int, tSeq)
	} else {
		s.tok = s.tok[:tSeq]
	}
	if cap(s.tmask) < tSeq {
		s.tmask = make([]bool, tSeq)
	} else {
		s.tmask = s.tmask[:tSeq]
	}
	return s
}

func releaseScratch(s *bertScratch) {
	scratchPool.Put(s)
}

func runBertLayer(
	x []float32,
	validMask []bool,
	seqLen, hidden, numHeads, interDim int,
	eps float32,
	localStride int,
	w *bertLayerWeights,
	s *bertScratch,
	out []float32,
) {
	// Project queries, keys, and values across the active sequence.
	matMulQ8(x, seqLen, w.Query.Weight, w.Query.Bias, s.q[:seqLen*hidden])
	matMulQ8(x, seqLen, w.Key.Weight, w.Key.Bias, s.k[:seqLen*hidden])
	matMulQ8(x, seqLen, w.Value.Weight, w.Value.Bias, s.v[:seqLen*hidden])

	// Compute self-attention either globally or inside local non-overlapping windows.
	stride := seqLen
	if localStride > 0 && localStride < seqLen {
		stride = localStride
	}
	headDim := hidden / numHeads
	attnScale := float32(1.0 / math.Sqrt(float64(headDim)))
	for chunkStart := 0; chunkStart < seqLen; chunkStart += stride {
		chunkEnd := chunkStart + stride
		if chunkEnd > seqLen {
			chunkEnd = seqLen
		}
		for qi := chunkStart; qi < chunkEnd; qi++ {
			qRow := s.q[qi*hidden : (qi+1)*hidden]
			ctxRow := s.ctx[qi*hidden : (qi+1)*hidden]
			for h := range numHeads {
				hOff := h * headDim
				qh := qRow[hOff : hOff+headDim]
				maxSc := float32(-1e30)
				for kj := chunkStart; kj < chunkEnd; kj++ {
					if validMask != nil && !validMask[kj] {
						s.scores[kj] = -1e30
						continue
					}
					kh := s.k[kj*hidden+hOff : kj*hidden+hOff+headDim]
					var dot float32
					for d := range headDim {
						dot += qh[d] * kh[d]
					}
					sc := dot * attnScale
					s.scores[kj] = sc
					if sc > maxSc {
						maxSc = sc
					}
				}
				var expSum float32
				for kj := chunkStart; kj < chunkEnd; kj++ {
					if validMask != nil && !validMask[kj] {
						s.scores[kj] = 0
						continue
					}
					p := fastExpF32(s.scores[kj] - maxSc)
					s.scores[kj] = p
					expSum += p
				}
				invSum := float32(1.0) / expSum
				cSlice := ctxRow[hOff : hOff+headDim]
				for d := range headDim {
					cSlice[d] = 0
				}
				for kj := chunkStart; kj < chunkEnd; kj++ {
					p := s.scores[kj] * invSum
					if p == 0 {
						continue
					}
					vh := s.v[kj*hidden+hOff : kj*hidden+hOff+headDim]
					for d := range headDim {
						cSlice[d] += p * vh[d]
					}
				}
			}
		}
	}

	// Project attention context and apply post-LN residual before feed-forward network.
	matMulQ8(s.ctx[:seqLen*hidden], seqLen, w.AttnOut.Weight, w.AttnOut.Bias, s.attnOut[:seqLen*hidden])
	addResidualLayerNorm(s.attnOut[:seqLen*hidden], x[:seqLen*hidden], seqLen, hidden, w.AttnLN, eps, s.ffOut[:seqLen*hidden])

	matMulQ8(s.ffOut[:seqLen*hidden], seqLen, w.Inter.Weight, w.Inter.Bias, s.inter[:seqLen*interDim])
	applyGELU(s.inter[:seqLen*interDim])
	matMulQ8(s.inter[:seqLen*interDim], seqLen, w.OutFF.Weight, w.OutFF.Bias, s.attnOut[:seqLen*hidden])
	addResidualLayerNorm(s.attnOut[:seqLen*hidden], s.ffOut[:seqLen*hidden], seqLen, hidden, w.OutLN, eps, out[:seqLen*hidden])
}
