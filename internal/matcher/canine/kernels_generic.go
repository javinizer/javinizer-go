//go:build (!amd64 && !arm64) || purego

package canine

const useW8A8 = false

func dotQ8x1(x *float32, q *int8, n int) float32 {
	return dotQ8x1Scalar(x, q, n)
}

func dotQ8x4(x0, x1, x2, x3 *float32, q *int8, n int, out *[4]float32) {
	dotQ8x4Scalar(x0, x1, x2, x3, q, n, out)
}

func dotU7I8x1(u *uint8, q *int8, n int) int32 {
	return dotU7I8x1Scalar(u, q, n)
}

func dotU7I8x4(u0, u1, u2, u3 *uint8, q *int8, n int, out *[4]int32) {
	dotU7I8x4Scalar(u0, u1, u2, u3, q, n, out)
}
