//go:build arm64 && !purego

package canine

//go:noescape
func dotQ8x1NEON(x *float32, q *int8, n int) float32

//go:noescape
func dotQ8x4NEON(x0, x1, x2, x3 *float32, q *int8, n int, out *[4]float32)

func dotQ8x1(x *float32, q *int8, n int) float32 {
	if n > 0 {
		return dotQ8x1NEON(x, q, n)
	}
	return 0
}

func dotQ8x4(x0, x1, x2, x3 *float32, q *int8, n int, out *[4]float32) {
	if n > 0 {
		dotQ8x4NEON(x0, x1, x2, x3, q, n, out)
		return
	}
	*out = [4]float32{}
}
