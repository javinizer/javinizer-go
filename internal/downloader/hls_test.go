package downloader

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/template"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const hlsMaster = "\ufeff#EXTM3U\r\n#EXT-X-STREAM-INF:PROGRAM-ID=1, BANDWIDTH=900,RESOLUTION=320x240\r\nlow/index.m3u8\r\n\r\n" +
	"#EXT-X-STREAM-INF:AVERAGE-BANDWIDTH=1,BANDWIDTH=4000\r\nhigh/index.m3u8\r\n#EXT-X-STREAM-INF:BANDWIDTH=2000\r\nmid/index.m3u8\r\n"

func TestDownloadHLSTrailer(t *testing.T) {
	const media = "#EXTM3U\n#EXT-X-KEY:METHOD=NONE\n#EXTINF:2,\na.ts\n#EXTINF:2,\nb.ts\n#EXT-X-ENDLIST\n"
	for name, tc := range map[string]struct {
		files   map[string]string
		want    string
		wantErr string
	}{
		"best variant":       {files: map[string]string{"/v/t.m3u8": hlsMaster, "/v/high/index.m3u8": media, "/v/high/a.ts": "G-one", "/v/high/b.ts": "G-two"}, want: "G-oneG-two"},
		"single playlist":    {files: map[string]string{"/v/t.m3u8": media, "/v/a.ts": "G-one", "/v/b.ts": "G-two"}, want: "G-oneG-two"},
		"missing playlist":   {files: nil, wantErr: "HTTP 404"},
		"missing variant":    {files: map[string]string{"/v/t.m3u8": hlsMaster}, wantErr: "HTTP 404"},
		"broken variant":     {files: map[string]string{"/v/t.m3u8": hlsMaster, "/v/high/index.m3u8": "<html>"}, wantErr: "not an HLS playlist"},
		"missing segment":    {files: map[string]string{"/v/t.m3u8": media, "/v/a.ts": "G-one"}, wantErr: "HTTP 404"},
		"empty segment":      {files: map[string]string{"/v/t.m3u8": media, "/v/a.ts": "G-one", "/v/b.ts": ""}, wantErr: errDownloadEmpty.Error()},
		"oversized playlist": {files: map[string]string{"/v/t.m3u8": "#EXTM3U\na.ts\n#" + strings.Repeat("x", maxHLSPlaylistBytes) + "\nb.ts\n", "/v/a.ts": "G-one", "/v/b.ts": "G-two"}, wantErr: "HLS playlist is larger than"},
		"not a playlist":     {files: map[string]string{"/v/t.m3u8": "<html>login</html>"}, wantErr: "not an HLS playlist"},
		"no segments":        {files: map[string]string{"/v/t.m3u8": "#EXTM3U\n"}, wantErr: "no segments"},
		"encrypted":          {files: map[string]string{"/v/t.m3u8": "#EXTM3U\n#EXT-X-KEY:METHOD=AES-128,URI=\"k\"\na.ts\n"}, wantErr: "unsupported HLS stream: #EXT-X-KEY"},
		"fragmented mp4":     {files: map[string]string{"/v/t.m3u8": "#EXTM3U\n#EXT-X-MAP:URI=\"i.mp4\"\na.m4s\n"}, wantErr: "unsupported HLS stream: #EXT-X-MAP"},
		"invalid segment":    {files: map[string]string{"/v/t.m3u8": "#EXTM3U\nhttp://%\n"}, wantErr: "invalid HLS URL"},
		"unsupported scheme": {files: map[string]string{"/v/t.m3u8": "#EXTM3U\nfile:///etc/passwd\n"}, wantErr: "unsupported protocol scheme"},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "custom", r.Header.Get("User-Agent"))
				body, ok := tc.files[r.URL.Path]
				if !ok {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/octet-stream")
				_, _ = w.Write([]byte(body))
			}))
			defer srv.Close()
			d := newMemDL(srv.Client(), &Config{DownloadTrailer: true, DownloadTimeout: 30, UserAgent: "custom", MediaFormatConfig: organizer.MediaFormatConfig{TrailerFormat: "<ID>-trailer.mp4"}})
			res, err := d.downloadTrailer(context.Background(), &models.Movie{ID: "DT-68", TrailerURL: srv.URL + "/v/t.m3u8"}, "/out", nil)
			dest := filepath.Join("/out", "DT-68-trailer.ts")
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				entries, readErr := afero.ReadDir(d.fs, "/out")
				require.NoError(t, readErr)
				assert.Empty(t, entries)
				return
			}
			require.NoError(t, err)
			got, err := afero.ReadFile(d.fs, dest)
			require.NoError(t, err)
			assert.Equal(t, tc.want, string(got))
			assert.Equal(t, dest, res.LocalPath)
		})
	}
}

type failingBody struct{}

func (failingBody) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }
func (failingBody) Close() error             { return nil }

func TestDownloadHLSBrokenBodies(t *testing.T) {
	for _, broken := range []string{"/t.m3u8", "/a.ts"} {
		calls := map[string]int{}
		client := stubHTTPClient{fn: func(req *http.Request) (*http.Response, error) {
			calls[req.URL.Path]++
			rec := httptest.NewRecorder()
			_, _ = rec.WriteString("#EXTM3U\na.ts\n")
			resp := rec.Result()
			resp.Request = req
			if req.URL.Path == broken {
				resp.Body = failingBody{}
			}
			return resp, nil
		}}
		_, err := newMemDL(client, &Config{DownloadTimeout: 30}).downloadAttempts(context.Background(), "https://example.com/t.m3u8", "/out/t.ts", MediaTypeTrailer, 1)
		require.ErrorIs(t, err, io.ErrUnexpectedEOF)
		assert.Equal(t, 2, calls[broken], "a cut-off body is retried")
	}
}

func TestDownloadHLSStallCancelsSegmentRequest(t *testing.T) {
	stopped := make(chan struct{})
	client := stubHTTPClient{fn: func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/a.ts" {
			<-req.Context().Done()
			close(stopped)
			return nil, req.Context().Err()
		}
		rec := httptest.NewRecorder()
		_, _ = rec.WriteString("#EXTM3U\na.ts\n")
		resp := rec.Result()
		resp.Request = req
		return resp, nil
	}}
	_, err := newMemDL(client, &Config{DownloadTimeout: 1}).downloadAttempts(context.Background(), "https://example.com/t.m3u8", "/out/t.ts", MediaTypeTrailer, 0)
	require.True(t, errors.Is(err, errDownloadStalled), "got %v", err)
	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("segment request kept running after the stall")
	}
}

func TestHLSTrailerPath(t *testing.T) {
	for format, want := range map[string]string{"<ID>-trailer.mp4": "DT-68-trailer.ts", "<ID>-trailer": "DT-68-trailer.ts", "<ID>.ts": "DT-68.ts", "": "DT-68-trailer.ts"} {
		res := NewMediaPathResolver(organizer.MediaFormatConfig{TrailerFormat: format}, template.NewEngine())
		assert.Equal(t, filepath.Join("/out", want), res.ResolveTrailerPath(&models.Movie{ID: "DT-68", TrailerURL: "https://example.com/x/DT-68.M3U8?t=1"}, true, &template.Context{ID: "DT-68"}, "/out"), format)
	}
}
