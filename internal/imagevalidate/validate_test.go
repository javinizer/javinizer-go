package imagevalidate

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"math"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const MaxEncodedBytes = 10 << 20

var defaultLimits = Limits{MaxEncodedBytes: MaxEncodedBytes, MaxDimension: 8192, MaxPixels: 32_000_000}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

type decodeBoundaryContext struct {
	context.Context
	inputComplete    atomic.Bool
	observations     atomic.Int32
	pauseAt          int32
	reached, release chan struct{}
}

func (ctx *decodeBoundaryContext) Err() error {
	if ctx.inputComplete.Load() && ctx.observations.Add(1) == ctx.pauseAt {
		close(ctx.reached)
		<-ctx.release
	}
	return ctx.Context.Err()
}

func encodeTestImage(t *testing.T, format string, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.White)
	var buf bytes.Buffer
	var err error
	switch format {
	case "png":
		err = png.Encode(&buf, img)
	case "jpeg":
		err = jpeg.Encode(&buf, img, nil)
	case "gif":
		err = gif.Encode(&buf, img, nil)
	}
	require.NoError(t, err)
	return buf.Bytes()
}

func TestValidateAndDimensions(t *testing.T) {
	webpData, err := os.ReadFile("testdata/gopher.webp")
	require.NoError(t, err)
	for _, tc := range []struct {
		format       string
		data         []byte
		wantW, wantH int
	}{
		{"png", encodeTestImage(t, "png", 2, 3), 2, 3},
		{"jpeg", encodeTestImage(t, "jpeg", 2, 3), 2, 3},
		{"webp", webpData, 0, 0},
	} {
		cfg, got, err := Validate(t.Context(), bytes.NewReader(tc.data), defaultLimits)
		require.NoError(t, err, tc.format)
		assert.Equal(t, tc.format, got)
		assert.True(t, cfg.Width >= 1 && cfg.Height >= 1)
		if tc.wantW > 0 {
			assert.Equal(t, [2]int{tc.wantW, tc.wantH}, [2]int{cfg.Width, cfg.Height})
		}
		_, _, err = Validate(t.Context(), bytes.NewReader(tc.data[:len(tc.data)/2]), defaultLimits)
		assert.Error(t, err, tc.format)
	}
	for _, invalid := range [][]byte{encodeTestImage(t, "gif", 2, 3), nil, []byte("not an image"), make([]byte, MaxEncodedBytes+1)} {
		_, _, err := Validate(t.Context(), bytes.NewReader(invalid), defaultLimits)
		assert.Error(t, err)
	}

	base := encodeTestImage(t, "png", 1, 1)
	for _, dims := range [][2]uint32{{8193, 1}, {1, 8193}, {8192, 8192}, {4000, 8001}, {0xffffffff, 0xffffffff}} {
		data := bytes.Clone(base)
		binary.BigEndian.PutUint32(data[16:20], dims[0])
		binary.BigEndian.PutUint32(data[20:24], dims[1])
		binary.BigEndian.PutUint32(data[29:33], crc32.ChecksumIEEE(data[12:29]))
		_, _, err := Validate(t.Context(), bytes.NewReader(data), defaultLimits)
		require.Error(t, err, dims)
		assert.True(t, bytes.Contains([]byte(err.Error()), []byte("dimensions exceed limits")) || bytes.Contains([]byte(err.Error()), []byte("configuration")))
	}

	config := image.Config{ColorModel: color.RGBAModel, Width: 4, Height: 3}
	for _, tt := range []struct {
		w, h    int
		wantErr bool
	}{{4, 3, false}, {5, 3, true}, {4, 2, true}} {
		gotCfg, gotFmt, err := confirmDecodedDimensions(config, "png", image.NewRGBA(image.Rect(7, 11, 7+tt.w, 11+tt.h)).Bounds())
		if tt.wantErr {
			require.EqualError(t, err, "decoded image differs from configuration")
			assert.Equal(t, image.Config{}, gotCfg)
			assert.Empty(t, gotFmt)
		} else {
			require.NoError(t, err)
			assert.Equal(t, config, gotCfg)
			assert.Equal(t, "png", gotFmt)
		}
	}
}

func TestValidateLimitsAndReadErrors(t *testing.T) {
	data := encodeTestImage(t, "png", 2, 3)
	n := int64(len(data))
	for _, tc := range []struct {
		limits Limits
		ok     bool
	}{
		{Limits{n, 3, 6}, true}, {Limits{n - 1, 3, 6}, false},
		{Limits{n, 2, 6}, false}, {Limits{n, 3, 5}, false},
		{Limits{0, 3, 6}, false}, {Limits{100, 0, 6}, false},
		{Limits{100, 3, 0}, false}, {Limits{math.MaxInt64, 3, 6}, false},
	} {
		_, _, err := Validate(t.Context(), bytes.NewReader(data), tc.limits)
		assert.Equal(t, tc.ok, err == nil, tc.limits)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, _, err := Validate(ctx, bytes.NewReader(data), Limits{1000, 3, 6})
	require.ErrorIs(t, err, context.Canceled)

	ctx, cancel = context.WithCancel(t.Context())
	defer cancel()
	_, _, err = Validate(ctx, readerFunc(func(p []byte) (int, error) { cancel(); return copy(p, data), io.EOF }), Limits{1000, 3, 6})
	require.ErrorIs(t, err, context.Canceled)

	ctx, cancel = context.WithCancel(t.Context())
	defer cancel()
	reads := 0
	cfg, format, err := Validate(ctx, readerFunc(func(p []byte) (int, error) { reads++; cancel(); return copy(p, []byte{0x89}), nil }), Limits{1000, 3, 6})
	require.ErrorIs(t, err, context.Canceled)
	assert.True(t, reads == 1 && cfg == (image.Config{}) && format == "")

	cause := errors.New("input reader failed")
	reads = 0
	cfg, format, err = Validate(t.Context(), readerFunc(func(p []byte) (int, error) { reads++; return copy(p, []byte("\x89PNG\r\n\x1a\n")), cause }), Limits{1000, 3, 6})
	require.ErrorIs(t, err, cause)
	assert.True(t, reads == 1 && cfg == (image.Config{}) && format == "")
}

func TestValidateCancellationAtDecodeBoundaries(t *testing.T) {
	pngData := encodeTestImage(t, "png", 2, 3)
	webpData, err := os.ReadFile("testdata/gopher.webp")
	require.NoError(t, err)
	type outcome struct {
		config image.Config
		format string
		err    error
	}
	for _, fixture := range []struct {
		name      string
		data      []byte
		decodeErr bool
	}{
		{"png", pngData, false},
		{"jpeg", encodeTestImage(t, "jpeg", 2, 3), false},
		{"webp", webpData, false},
		{"truncated_png", pngData[:len(pngData)-12], true},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			original := bytes.Clone(fixture.data)
			baseline, format, baselineErr := Validate(t.Context(), bytes.NewReader(fixture.data), defaultLimits)
			if fixture.decodeErr {
				require.ErrorContains(t, baselineErr, "decode image:")
			} else {
				require.NoError(t, baselineErr)
				assert.True(t, baseline.Width >= 1 && baseline.Height >= 1 && format == fixture.name)
			}
			for _, boundary := range []struct {
				name    string
				pauseAt int32
			}{{"before_decode", 2}, {"after_decode", 3}} {
				t.Run(boundary.name, func(t *testing.T) {
					parent, cancel := context.WithCancel(t.Context())
					defer cancel()
					ctx := &decodeBoundaryContext{Context: parent, pauseAt: boundary.pauseAt, reached: make(chan struct{}), release: make(chan struct{})}
					r := bytes.NewReader(fixture.data)
					input := readerFunc(func(p []byte) (int, error) {
						n, readErr := r.Read(p)
						if readErr == io.EOF {
							ctx.inputComplete.Store(true)
						}
						return n, readErr
					})
					result := make(chan outcome, 1)
					go func() {
						cfg, gotFormat, gotErr := Validate(ctx, input, defaultLimits)
						result <- outcome{cfg, gotFormat, gotErr}
					}()
					var releaseOnce sync.Once
					release := func() { releaseOnce.Do(func() { close(ctx.release) }) }
					defer release()
					select {
					case <-ctx.reached:
					case got := <-result:
						t.Fatalf("returned before %s: %+v", boundary.name, got)
					case <-time.After(5 * time.Second):
						t.Fatalf("did not reach %s", boundary.name)
					}
					cancel()
					release()
					select {
					case got := <-result:
						require.ErrorIs(t, got.err, context.Canceled)
						assert.True(t, got.config == (image.Config{}) && got.format == "")
					case <-time.After(5 * time.Second):
						t.Fatal("cancelled validation did not return")
					}
					retried, retriedFormat, retriedErr := Validate(t.Context(), bytes.NewReader(fixture.data), defaultLimits)
					assert.True(t, bytes.Equal(fixture.data, original) && retried.Width == baseline.Width && retried.Height == baseline.Height && retriedFormat == format && (retriedErr == nil) == (baselineErr == nil))
				})
			}
		})
	}
}
