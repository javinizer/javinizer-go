//go:build amd64 && !purego

package canine

import "golang.org/x/sys/cpu"

var useAVX2FMA = cpu.X86.HasAVX2 && cpu.X86.HasFMA

//go:noescape
func dotQ8x1AVX2(x *float32, q *int8, n int) float32

//go:noescape
func dotQ8x4AVX2(x0, x1, x2, x3 *float32, q *int8, n int, out *[4]float32)

func dotQ8x1(x *float32, q *int8, n int) float32 {
	if useAVX2FMA && n > 0 {
		return dotQ8x1AVX2(x, q, n)
	}
	return dotQ8x1Scalar(x, q, n)
}

func dotQ8x4(x0, x1, x2, x3 *float32, q *int8, n int, out *[4]float32) {
	if useAVX2FMA && n > 0 {
		dotQ8x4AVX2(x0, x1, x2, x3, q, n, out)
		return
	}
	dotQ8x4Scalar(x0, x1, x2, x3, q, n, out)
}
