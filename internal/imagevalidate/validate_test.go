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
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const MaxEncodedBytes = 10 << 20

var defaultLimits = Limits{MaxEncodedBytes: MaxEncodedBytes, MaxDimension: 8192, MaxPixels: 32_000_000}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

type decodeBoundaryContext struct {
	context.Context
	inputComplete atomic.Bool
	observations  atomic.Int32
	pauseAt       int32
	reached       chan struct{}
	release       chan struct{}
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
	if err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestValidate(t *testing.T) {
	webpData, err := os.ReadFile("testdata/gopher.webp")
	if err != nil {
		t.Fatal(err)
	}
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
		if err != nil || got != tc.format || cfg.Width < 1 || cfg.Height < 1 ||
			(tc.wantW > 0 && (cfg.Width != tc.wantW || cfg.Height != tc.wantH)) {
			t.Fatalf("%s: cfg=%+v format=%q err=%v", tc.format, cfg, got, err)
		}
		if _, _, err := Validate(t.Context(), bytes.NewReader(tc.data[:len(tc.data)/2]), defaultLimits); err == nil {
			t.Fatalf("accepted truncated %s", tc.format)
		}
	}
	for _, invalid := range [][]byte{encodeTestImage(t, "gif", 2, 3), nil, []byte("not an image"), make([]byte, MaxEncodedBytes+1)} {
		if _, _, err := Validate(t.Context(), bytes.NewReader(invalid), defaultLimits); err == nil {
			t.Fatalf("accepted invalid image of %d bytes", len(invalid))
		}
	}
}

func TestRejectDimensionsBeforeDecode(t *testing.T) {
	base := encodeTestImage(t, "png", 1, 1)
	for _, dims := range [][2]uint32{{8193, 1}, {1, 8193}, {8192, 8192}, {4000, 8001}, {0xffffffff, 0xffffffff}} {
		data := bytes.Clone(base)
		binary.BigEndian.PutUint32(data[16:20], dims[0])
		binary.BigEndian.PutUint32(data[20:24], dims[1])
		binary.BigEndian.PutUint32(data[29:33], crc32.ChecksumIEEE(data[12:29]))
		_, _, err := Validate(t.Context(), bytes.NewReader(data), defaultLimits)
		if err == nil || (!strings.Contains(err.Error(), "dimensions exceed limits") && !strings.Contains(err.Error(), "configuration")) {
			t.Fatalf("%v: %v", dims, err)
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
		if _, _, err := Validate(t.Context(), bytes.NewReader(data), tc.limits); (err == nil) != tc.ok {
			t.Fatalf("limits=%+v err=%v", tc.limits, err)
		}
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := Validate(ctx, bytes.NewReader(data), Limits{1000, 3, 6}); !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-cancel: %v", err)
	}

	ctx, cancel = context.WithCancel(t.Context())
	defer cancel()
	if _, _, err := Validate(ctx, readerFunc(func(p []byte) (int, error) { cancel(); return copy(p, data), io.EOF }), Limits{1000, 3, 6}); !errors.Is(err, context.Canceled) {
		t.Fatalf("read cancel: %v", err)
	}

	ctx, cancel = context.WithCancel(t.Context())
	defer cancel()
	reads := 0
	cfg, format, err := Validate(ctx, readerFunc(func(p []byte) (int, error) { reads++; cancel(); return copy(p, []byte{0x89}), nil }), Limits{1000, 3, 6})
	if !errors.Is(err, context.Canceled) || reads != 1 || cfg != (image.Config{}) || format != "" {
		t.Fatalf("partial cancel: cfg=%+v format=%q err=%v reads=%d", cfg, format, err, reads)
	}

	cause := errors.New("input reader failed")
	reads = 0
	cfg, format, err = Validate(t.Context(), readerFunc(func(p []byte) (int, error) { reads++; return copy(p, []byte("\x89PNG\r\n\x1a\n")), cause }), Limits{1000, 3, 6})
	if !errors.Is(err, cause) || reads != 1 || cfg != (image.Config{}) || format != "" {
		t.Fatalf("read failure: cfg=%+v format=%q err=%v reads=%d", cfg, format, err, reads)
	}
}

func TestValidateCancellationAtDecodeBoundaries(t *testing.T) {
	pngData := encodeTestImage(t, "png", 2, 3)
	webpData, err := os.ReadFile("testdata/gopher.webp")
	if err != nil {
		t.Fatal(err)
	}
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
				if baselineErr == nil || !strings.Contains(baselineErr.Error(), "decode image:") {
					t.Fatalf("expected decode error, got: %v", baselineErr)
				}
			} else if baselineErr != nil || baseline.Width < 1 || baseline.Height < 1 || format != fixture.name {
				t.Fatalf("valid fixture: cfg=%v format=%q err=%v", baseline, format, baselineErr)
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
						if !errors.Is(got.err, context.Canceled) || got.config != (image.Config{}) || got.format != "" {
							t.Fatalf("unexpected cancelled result: %+v", got)
						}
					case <-time.After(5 * time.Second):
						t.Fatal("cancelled validation did not return")
					}
					retried, retriedFormat, retriedErr := Validate(t.Context(), bytes.NewReader(fixture.data), defaultLimits)
					if !bytes.Equal(fixture.data, original) || retried.Width != baseline.Width || retried.Height != baseline.Height || retriedFormat != format || (retriedErr == nil) != (baselineErr == nil) {
						t.Fatalf("retry mismatch: cfg=%v format=%q err=%v", retried, retriedFormat, retriedErr)
					}
				})
			}
		})
	}
}

func TestConfirmDecodedDimensions(t *testing.T) {
	config := image.Config{ColorModel: color.RGBAModel, Width: 4, Height: 3}
	for _, tt := range []struct {
		name      string
		w, h      int
		wantError bool
	}{
		{"matches at non-zero origin", 4, 3, false},
		{"width mismatch", 5, 3, true},
		{"height mismatch", 4, 2, true},
	} {
		bounds := image.NewRGBA(image.Rect(7, 11, 7+tt.w, 11+tt.h)).Bounds()
		gotCfg, gotFmt, err := confirmDecodedDimensions(config, "png", bounds)
		if tt.wantError {
			if err == nil || err.Error() != "decoded image differs from configuration" || gotCfg != (image.Config{}) || gotFmt != "" {
				t.Fatalf("%s: %+v, %q, %v", tt.name, gotCfg, gotFmt, err)
			}
		} else if err != nil || gotCfg != config || gotFmt != "png" {
			t.Fatalf("%s: %+v, %q, %v", tt.name, gotCfg, gotFmt, err)
		}
	}
}
