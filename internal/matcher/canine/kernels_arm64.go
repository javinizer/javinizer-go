//go:build arm64 && !purego

package canine

import "golang.org/x/sys/cpu"

var useW8A8 = cpu.ARM64.HasASIMDDP

//go:noescape
func dotQ8x1NEON(x *float32, q *int8, n int) float32

//go:noescape
func dotQ8x4NEON(x0, x1, x2, x3 *float32, q *int8, n int, out *[4]float32)

//go:noescape
func dotU7I8x1SDOT(u *uint8, q *int8, n int) int32

//go:noescape
func dotU7I8x4SDOT(u0, u1, u2, u3 *uint8, q *int8, n int, out *[4]int32)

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

func dotU7I8x1(u *uint8, q *int8, n int) int32 {
	if useW8A8 && n > 0 {
		return dotU7I8x1SDOT(u, q, n)
	}
	return dotU7I8x1Scalar(u, q, n)
}

func dotU7I8x4(u0, u1, u2, u3 *uint8, q *int8, n int, out *[4]int32) {
	if useW8A8 && n > 0 {
		dotU7I8x4SDOT(u0, u1, u2, u3, q, n, out)
		return
	}
	dotU7I8x4Scalar(u0, u1, u2, u3, q, n, out)
}
