package downloader

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/javinizer/javinizer-go/internal/httpclient"
)

const maxHLSPlaylistBytes = 1 << 20

var (
	hlsBandwidthRe = regexp.MustCompile(`^#EXT-X-STREAM-INF:(?:.*,)?\s*BANDWIDTH=(\d+)`)
	// Encrypted, fragmented MP4, and byte-range segments can't be joined end to end into a playable file.
	hlsUnsupportedRe = regexp.MustCompile(`^#EXT-X-(?:KEY:.*METHOD=(?:AES|SAMPLE)|MAP:|BYTERANGE:)`)
)

func isHLSPlaylist(rawURL string) bool {
	parsed, err := url.Parse(rawURL)
	return err == nil && strings.EqualFold(path.Ext(parsed.Path), ".m3u8")
}

type hlsBody struct {
	*io.PipeReader
	cancel context.CancelFunc
}

func (b hlsBody) Close() error {
	b.cancel()
	return b.PipeReader.Close()
}

// openMedia requests a media URL. For an HLS playlist, the returned body is the best variant's MPEG-TS segments joined in order.
func (d *Downloader) openMedia(req *http.Request) (*http.Response, error) {
	if !isHLSPlaylist(req.URL.String()) {
		return d.httpClient.Do(req)
	}
	ctx, cancel := context.WithCancel(req.Context())
	req = req.WithContext(ctx)
	playlist, err := d.httpClient.Do(req)
	if err != nil || playlist.StatusCode != http.StatusOK {
		cancel()
		return playlist, err
	}
	reader, writer := io.Pipe()
	go func() { _ = writer.CloseWithError(d.copyHLSSegments(req, playlist, writer)) }()
	return &http.Response{
		StatusCode:    http.StatusOK,
		Header:        http.Header{"Content-Type": {"video/mp2t"}},
		Body:          hlsBody{reader, cancel},
		ContentLength: -1,
	}, nil
}

func (d *Downloader) copyHLSSegments(req *http.Request, playlist *http.Response, w io.Writer) error {
	base := playlist.Request.URL
	lines, err := readHLSPlaylist(playlist)
	if err != nil {
		return err
	}
	if variant := bestHLSVariant(lines); variant != "" {
		resp, err := d.getHLSResource(req, base, variant)
		if err != nil {
			return err
		}
		base = resp.Request.URL
		if lines, err = readHLSPlaylist(resp); err != nil {
			return err
		}
	}

	var segments []string
	for _, line := range lines {
		if hlsUnsupportedRe.MatchString(line) {
			return fmt.Errorf("unsupported HLS stream: %s", strings.SplitN(line, ":", 2)[0])
		}
		if line != "" && !strings.HasPrefix(line, "#") {
			segments = append(segments, line)
		}
	}
	if len(segments) == 0 {
		return errors.New("HLS playlist has no segments")
	}
	for _, segment := range segments {
		resp, err := d.getHLSResource(req, base, segment)
		if err != nil {
			return err
		}
		written, err := io.Copy(w, resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			return err
		}
		if written == 0 {
			return fmt.Errorf("%w: HLS segment %s", errDownloadEmpty, segment)
		}
	}
	return nil
}

func (d *Downloader) getHLSResource(req *http.Request, base *url.URL, ref string) (*http.Response, error) {
	target, err := base.Parse(ref)
	if err != nil {
		return nil, fmt.Errorf("invalid HLS URL: %w", err)
	}
	next := req.Clone(req.Context())
	next.URL, next.Host = target, ""
	resp, err := d.httpClient.Do(next)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		_ = httpclient.DrainAndClose(resp.Body)
		return nil, &statusError{statusCode: resp.StatusCode}
	}
	return resp, nil
}

func readHLSPlaylist(resp *http.Response) ([]string, error) {
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxHLSPlaylistBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxHLSPlaylistBytes {
		return nil, fmt.Errorf("HLS playlist is larger than %d bytes", maxHLSPlaylistBytes)
	}
	text := strings.TrimPrefix(string(data), "\ufeff")
	if !strings.HasPrefix(text, "#EXTM3U") {
		return nil, errors.New("response is not an HLS playlist")
	}
	lines := strings.Split(text, "\n")
	for i := range lines {
		lines[i] = strings.TrimSpace(lines[i])
	}
	return lines, nil
}

// bestHLSVariant returns the highest-bandwidth stream of a master playlist, or "" for a media playlist.
func bestHLSVariant(lines []string) string {
	best, variant, bandwidth := -1, "", -1
	for _, line := range lines {
		if m := hlsBandwidthRe.FindStringSubmatch(line); m != nil {
			bandwidth, _ = strconv.Atoi(m[1])
		} else if line != "" && !strings.HasPrefix(line, "#") {
			if bandwidth > best {
				best, variant = bandwidth, line
			}
			bandwidth = -1
		}
	}
	return variant
}
