package imageutil

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIsDMMHost(t *testing.T) {
	for _, tt := range []struct {
		host string
		want bool
	}{
		{"pics.dmm.co.jp", true}, {"awsimgsrc.dmm.com", true}, {"dmm.co.jp", true}, {"www.dmm.co.jp", true},
		{"dmm.com", true}, {"www.dmm.com", true}, {"PICS.DMM.CO.JP", true},
		{"example.com", false}, {"dmm.com.evil.com", false}, {"notdmm.co.jp", false}, {"", false},
	} {
		assert.Equal(t, tt.want, IsDMMHost(tt.host), tt.host)
	}
}

func TestNormalizeDMMScreenshotURL(t *testing.T) {
	for _, tt := range []struct{ input, want string }{
		{"https://awsimgsrc.dmm.com/dig/digital/video/avsa00432/avsa00432-1.jpg", "https://awsimgsrc.dmm.com/dig/digital/video/avsa00432/avsa00432jp-1.jpg"},
		{"https://awsimgsrc.dmm.com/dig/digital/video/avsa00432/avsa00432jp-1.jpg", "https://awsimgsrc.dmm.com/dig/digital/video/avsa00432/avsa00432jp-1.jpg"},
		{"https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535-1.jpg", "https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535jp-1.jpg"},
		{"https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535jp-1.jpg", "https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535jp-1.jpg"},
		{"https://awsimgsrc.dmm.co.jp/pics_dig/video/ipx00535/ipx00535-2.jpg", "https://pics.dmm.co.jp/video/ipx00535/ipx00535jp-2.jpg"},
		{"https://awsimgsrc.dmm.com/dig/digital/video/1sdmm00132/1sdmm00132-1.jpg", "https://awsimgsrc.dmm.com/dig/digital/video/1sdmm00132/1sdmm00132jp-1.jpg"},
		{"https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535pl.jpg", "https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535pl.jpg"},
		{"https://awsimgsrc.dmm.com/dig/video/ipx00535/ipx00535ps.jpg", "https://awsimgsrc.dmm.com/dig/video/ipx00535/ipx00535ps.jpg"},
		{"//pics.dmm.co.jp/digital/video/ipx00535/ipx00535-1.jpg", "https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535jp-1.jpg"},
		{"https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535-1.jpg?x=1", "https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535jp-1.jpg"},
		{"https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535-1.jpg#anchor", "https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535jp-1.jpg"},
		{"https://awsimgsrc.dmm.co.jp/pics_dig/video/test/test-3.jpg?v=1", "https://pics.dmm.co.jp/video/test/testjp-3.jpg"},
		{"https://pics.dmm.co.jp/digital/video/118abp00880/118abp00880-1.jpg", "https://pics.dmm.co.jp/digital/video/118abp00880/118abp00880jp-1.jpg"},
		{"https://pics.dmm.co.jp/digital/video/118gets00081/118gets00081pl.jpg", "https://pics.dmm.co.jp/digital/video/118gets00081/118gets00081pl.jpg"},
		{"https://pics.dmm.co.jp/digital/video/118gets00081/118gets00081-1.jpg", "https://pics.dmm.co.jp/digital/video/118gets00081/118gets00081jp-1.jpg"},
		{"https://example.com/images/screenshot-1.jpg", "https://example.com/images/screenshot-1.jpg"},
		{"", ""},
		{"  https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535-1.jpg  ", "https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535jp-1.jpg"},
		{"https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535-1.jpeg", "https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535jp-1.jpeg"},
		{"https://pics.dmm.co.jp/digital/video/ipx00535/something-else.png", "https://pics.dmm.co.jp/digital/video/ipx00535/something-else.png"},
		{"https://pics.dmm.co.jp/digital/amateur/ORECO183/ORECO183-1.jpg", "https://pics.dmm.co.jp/digital/amateur/oreco183/oreco183jp-1.jpg"},
		{"  https://pics.dmm.co.jp/digital/video/abc/abc-1.jpg%zz  ", "https://pics.dmm.co.jp/digital/video/abc/abc-1.jpg%zz"},
	} {
		assert.Equal(t, tt.want, NormalizeDMMScreenshotURL(tt.input), tt.input)
	}
}

func TestDepadContentID(t *testing.T) {
	for _, tt := range []struct{ in, want string }{
		{"118gets00081", "118gets081"}, {"1ipx00535", "1ipx535"}, {"1sdam00171", "1sdam171"},
		{"4sone00860", "4sone860"}, {"118gets081", "118gets081"}, {"1ipx535", "1ipx535"},
		{"1abw001", "1abw001"}, {"ipx535", "ipx535"}, {"", ""},
	} {
		assert.Equal(t, tt.want, depadContentID(tt.in), tt.in)
	}
}

func TestDiscoverScreenshots_InvalidInputs(t *testing.T) {
	for _, coverURL := range []string{
		"",
		"https://example.com/cover.jpg",
		"https://awsimgsrc.dmm.co.jp/dig/video/test/testpl.jpg",
		"https://pics.dmm.co.jp/mono/movie/adult/test/testpl.jpg",
		"https://pics.dmm.co.jp/digital/video/test/testps.jpg",
		"https://pics.dmm.co.jp/digital/video/abc/abcpl.jpg%zz",
		"https://pics.dmm.co.jp/digital/video/abc/pl.jpg",
		"https://pics.dmm.co.jp/digital/video/ab%0Ac/abcpl.jpg",
	} {
		calls := 0
		client := &http.Client{Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			calls++
			return nil, fmt.Errorf("unexpected request %s %s", req.Method, req.URL)
		})}
		require.Nil(t, DiscoverScreenshots(coverURL, client), coverURL)
		require.Zero(t, calls, coverURL)
	}
}

func TestDiscoverScreenshots_OfflineResponses(t *testing.T) {
	const baseURL = "https://pics.dmm.co.jp"
	const stdCover = "/digital/video/1test00001/1test00001pl.jpg"
	const orig = "/digital/video/1test00001/1test00001jp-"
	const depad = "/digital/video/1test001/1test001jp-"
	const overflowID = "118gets9999999999999999999999999999999999999999"
	const overflowPath = "/digital/video/" + overflowID + "/" + overflowID
	type probe struct {
		path   string
		status int
	}
	for _, tt := range []struct {
		name, coverPath string
		probes          []probe
		wantPaths       []string
		nilClient       bool
	}{
		{"original until 404", stdCover, []probe{{orig + "1.jpg", 200}, {orig + "2.jpg", 200}, {orig + "3.jpg", 404}}, []string{orig + "1.jpg", orig + "2.jpg"}, false},
		{"depadded fallback", stdCover, []probe{{orig + "1.jpg", 404}, {depad + "1.jpg", 200}, {depad + "2.jpg", 404}}, []string{depad + "1.jpg"}, false},
		{"redirect not followed", stdCover, []probe{{orig + "1.jpg", 200}, {orig + "2.jpg", 302}}, []string{orig + "1.jpg"}, false},
		{"missing both", stdCover, []probe{{orig + "1.jpg", 404}, {depad + "1.jpg", 404}}, nil, false},
		{"transport error both", stdCover, []probe{{orig + "1.jpg", 0}, {depad + "1.jpg", 0}}, nil, false},
		{"overflow single candidate", overflowPath + "pl.jpg", []probe{{overflowPath + "jp-1.jpg", 404}}, nil, false},
		{"nil client default transport", stdCover, []probe{{orig + "1.jpg", 200}, {orig + "2.jpg", 404}}, []string{orig + "1.jpg"}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0
			transport := roundTripperFunc(func(req *http.Request) (*http.Response, error) {
				if calls >= len(tt.probes) {
					return nil, fmt.Errorf("unexpected extra probe %s %s", req.Method, req.URL)
				}
				p := tt.probes[calls]
				calls++
				if req.Method != http.MethodHead || req.URL.String() != baseURL+p.path {
					t.Errorf("got %s %s, want HEAD %s%s", req.Method, req.URL, baseURL, p.path)
					return nil, fmt.Errorf("unexpected probe")
				}
				if p.status == 0 {
					return nil, fmt.Errorf("synthetic transport failure")
				}
				hdr := make(http.Header)
				if p.status == http.StatusFound {
					hdr.Set("Location", "https://placeholder.invalid/image.jpg")
				}
				return &http.Response{StatusCode: p.status, Header: hdr, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
			})
			client := &http.Client{Timeout: 5 * time.Second, Transport: transport}
			if tt.nilClient {
				saved := http.DefaultTransport
				http.DefaultTransport = transport
				t.Cleanup(func() { http.DefaultTransport = saved })
				client = nil
			}
			var want []string
			for _, p := range tt.wantPaths {
				want = append(want, baseURL+p)
			}
			assert.Equal(t, want, DiscoverScreenshots(baseURL+tt.coverPath, client))
			assert.Equal(t, len(tt.probes), calls)
		})
	}
}

func TestDiscoverScreenshotsCtx_RespectsCancelledContext(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	const cover = "https://pics.dmm.co.jp/digital/video/abc00001/abc00001pl.jpg"
	newClient := func(after func()) *http.Client {
		return &http.Client{Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			cloned := req.Clone(req.Context())
			cloned.URL.Scheme, cloned.URL.Host = "http", srv.Listener.Addr().String()
			resp, err := http.DefaultTransport.RoundTrip(cloned)
			if after != nil {
				after()
			}
			return resp, err
		})}
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	assert.Empty(t, DiscoverScreenshotsCtx(ctx, cover, newClient(nil)))
	assert.Equal(t, int32(0), hits.Load())

	ctx2, cancel2 := context.WithCancel(context.Background())
	assert.Len(t, DiscoverScreenshotsCtx(ctx2, cover, newClient(cancel2)), 1)
	assert.Equal(t, int32(1), hits.Load())
}

func TestUpgradeCoverResolutionAndCDN(t *testing.T) {
	for _, tt := range []struct{ in, want string }{
		{"https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535ps.jpg", "https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535pl.jpg"},
		{"https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535jp.jpg", "https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535pl.jpg"},
		{"https://pics.dmm.co.jp/digital/amateur/oreco183/oreco183jp.jpg", "https://pics.dmm.co.jp/digital/amateur/oreco183/oreco183jp.jpg"},
		{"https://pics.dmm.co.jp/digital/amateur/oreco183/oreco183ps.jpg", "https://pics.dmm.co.jp/digital/amateur/oreco183/oreco183pl.jpg"},
		{"https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535pl.jpg", "https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535pl.jpg"},
		{"https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535jp-1.jpg", "https://pics.dmm.co.jp/digital/video/ipx00535/ipx00535jp-1.jpg"},
		{"https://awsimgsrc.dmm.com/dig/amateur/oreco183/oreco183jp.jpg", "https://awsimgsrc.dmm.com/dig/amateur/oreco183/oreco183jp.jpg"},
		{"https://awsimgsrc.dmm.com/dig/amateur/oreco183/oreco183ps.jpg", "https://awsimgsrc.dmm.com/dig/amateur/oreco183/oreco183pl.jpg"},
		{"", ""},
	} {
		assert.Equal(t, tt.want, UpgradeCoverResolution(tt.in), tt.in)
	}
	for _, tt := range []struct{ in, want string }{
		{"https://pics.dmm.co.jp/digital/video/sone00560/sone00560pl.jpg", "https://awsimgsrc.dmm.com/dig/digital/video/sone00560/sone00560pl.jpg"},
		{"https://pics.dmm.co.jp/mono/movie/adult/118abw001/118abw001pl.jpg", "https://awsimgsrc.dmm.com/dig/mono/movie/118abw001/118abw001pl.jpg"},
		{"https://pics.dmm.co.jp/digital/amateur/oreco183/oreco183pl.jpg", "https://awsimgsrc.dmm.com/dig/digital/amateur/oreco183/oreco183pl.jpg"},
		{"https://awsimgsrc.dmm.com/dig/digital/video/sone00560/sone00560pl.jpg", "https://awsimgsrc.dmm.com/dig/digital/video/sone00560/sone00560pl.jpg"},
		{"https://example.com/digital/video/foo/foopl.jpg", "https://example.com/digital/video/foo/foopl.jpg"},
		{"https://pics.dmm.co.jp/digital/amateur/oreco183/oreco183jp.jpg", "https://pics.dmm.co.jp/digital/amateur/oreco183/oreco183jp.jpg"},
		{"", ""},
	} {
		assert.Equal(t, tt.want, UpgradeDMMCoverCDN(tt.in), tt.in)
	}
}

func TestDiscoverScreenshotsSampling(t *testing.T) {
	if testing.Short() || os.Getenv("JAVINIZER_RUN_LIVE_API_TESTS") != "1" {
		t.Skip("Set JAVINIZER_RUN_LIVE_API_TESTS=1 to sample the live DMM CDN")
	}
	f, err := os.Open("/tmp/r18dev_dump.sql")
	if err != nil {
		t.Skipf("Dump file not available: %v", err)
	}
	defer func() { _ = f.Close() }()

	type entry struct {
		coverPath    string
		galleryCount int
	}
	var entries []entry
	inCopy := false
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0), 10*1024*1024)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "COPY public.derived_video ") {
			inCopy = true
			continue
		}
		if inCopy && line == `\.` {
			break
		}
		fields := strings.Split(line, "\t")
		if !inCopy || len(fields) < 20 || fields[18] != "2" || fields[19] != "digital" ||
			fields[12] == "" || fields[12] == `\N` || fields[14] == "" || fields[14] == `\N` {
			continue
		}
		count := 1
		if parts := strings.Split(fields[15], "-"); fields[15] != `\N` && len(parts) >= 2 {
			if n, err := strconv.Atoi(parts[len(parts)-1]); err == nil {
				count = n
			}
		}
		entries = append(entries, entry{fields[12], count})
	}
	if err := sc.Err(); err != nil || len(entries) == 0 {
		t.Skipf("No usable entries: err=%v len=%d", err, len(entries))
	}

	rng := rand.New(rand.NewSource(42))
	sampleSize := min(100, len(entries))
	rng.Shuffle(len(entries), func(i, j int) { entries[i], entries[j] = entries[j], entries[i] })
	client := &http.Client{Timeout: 15 * time.Second}
	matched, noCover, noDiscover := 0, 0, 0
	for _, e := range entries[:sampleSize] {
		coverURL := "https://pics.dmm.co.jp/" + e.coverPath + ".jpg"
		if !strings.Contains(coverURL, "/digital/video/") || !strings.HasSuffix(coverURL, "pl.jpg") {
			noCover++
			continue
		}
		if got := DiscoverScreenshots(coverURL, client); len(got) == 0 {
			noDiscover++
		} else if len(got) == e.galleryCount {
			matched++
		}
	}
	assert.GreaterOrEqual(t, matched+noCover, 70)
	assert.LessOrEqual(t, noDiscover+noCover, sampleSize/2)
}
