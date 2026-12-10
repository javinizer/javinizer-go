//go:build (!amd64 && !arm64) || purego

package canine

func dotQ8x1(x *float32, q *int8, n int) float32 {
	return dotQ8x1Scalar(x, q, n)
}

func dotQ8x4(x0, x1, x2, x3 *float32, q *int8, n int, out *[4]float32) {
	dotQ8x4Scalar(x0, x1, x2, x3, q, n, out)
}
