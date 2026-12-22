package r18devdump

import (
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

// LatestDumpURL is the r18.dev redirect endpoint that resolves to the most recent dated dump on S3-compatible storage.
var LatestDumpURL = "https://r18.dev/dumps/latest"

const downloadUserAgent = "Mozilla/5.0 (compatible; Javinizer/1.0; +https://github.com/javinizer/javinizer-go)"

const maxResumeAttempts = 8

const eofProbeHeaderTimeout = 10 * time.Second

var (
	resumeBackoffBase = 500 * time.Millisecond
	resumeBackoffMax  = 10 * time.Second
)

// DumpURLOverride returns the dump endpoint to use, honoring the JAVINIZER_R18DEV_DUMP_URL env var when set.
func DumpURLOverride() string {
	if u := os.Getenv("JAVINIZER_R18DEV_DUMP_URL"); u != "" {
		return u
	}
	return LatestDumpURL
}

// DownloadResult describes a completed (or skipped) download.
type DownloadResult struct {
	FinalURL   string
	SourceDate string
	Bytes      int64
	Unchanged  bool
}

// DownloadOptions separates optional EOF-probe header waits from a caller's payload-stall accounting.
type DownloadOptions struct {
	CurrentSourceDate     string
	OnEOFProbeStart       func()
	OnEOFProbeDone        func()
	EOFProbeHeaderTimeout time.Duration
}

// Download fetches the latest r18.dev dump, gunzips it, and pipes the decompressed stream to importFn.
func Download(ctx context.Context, client *http.Client, currentSourceURL, currentSourceDate string,
	progress func(compressedBytes, totalBytes int64), importFn func(io.Reader, DownloadResult) error) (DownloadResult, error) {
	return DownloadWithOptions(ctx, client, currentSourceURL, progress, importFn, DownloadOptions{CurrentSourceDate: currentSourceDate})
}

// DownloadWithOptions is Download with optional EOF-probe lifecycle callbacks.
func DownloadWithOptions(ctx context.Context, client *http.Client, currentSourceURL string,
	progress func(compressedBytes, totalBytes int64), importFn func(io.Reader, DownloadResult) error, opts DownloadOptions) (DownloadResult, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, DumpURLOverride(), nil)
	if err != nil {
		return DownloadResult{}, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("User-Agent", downloadUserAgent)
	req.Header.Set("Accept", "*/*")
	resp, err := client.Do(req)
	if err != nil {
		return DownloadResult{}, fmt.Errorf("fetch dump: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return DownloadResult{}, fmt.Errorf("dump endpoint returned status %d", resp.StatusCode)
	}

	finalURL := resp.Request.URL.String()
	res := DownloadResult{
		FinalURL:   finalURL,
		SourceDate: extractSourceDate(finalURL),
	}

	if currentSourceURL != "" && finalURL == currentSourceURL {
		_ = resp.Body.Close()
		res.Unchanged = true
		return res, nil
	}
	if opts.CurrentSourceDate != "" && strings.TrimSpace(currentSourceURL) != "" &&
		!strings.Contains(currentSourceURL, "://") && opts.CurrentSourceDate == res.SourceDate {
		_ = resp.Body.Close()
		res.Unchanged = true
		return res, nil
	}

	stream := &resumeReader{
		ctx:     ctx,
		client:  client,
		url:     finalURL,
		etag:    resp.Header.Get("ETag"),
		lastMod: resp.Header.Get("Last-Modified"),
		total:   resp.ContentLength,
		body:    resp.Body,
		options: opts,
	}
	defer func() { _ = stream.Close() }()

	body := io.Reader(stream)
	if progress != nil {
		total := resp.ContentLength
		if total < 0 {
			total = 0
		}
		body = &countingReader{r: stream, total: total, report: progress}
	}

	gz, err := gzip.NewReader(body)
	if err != nil {
		return res, fmt.Errorf("gunzip dump: %w", err)
	}
	bounded := EnforceDumpSizeLimit(gz, MaxDecompressedDumpBytes)
	defer func() { _ = gz.Close() }()

	if err := importFn(bounded, res); err != nil {
		return res, err
	}
	if cr, ok := body.(*countingReader); ok {
		res.Bytes = cr.n
	}
	return res, nil
}

type resumeReader struct {
	ctx     context.Context
	client  *http.Client
	url     string
	etag    string
	lastMod string
	total   int64
	offset  int64
	body    io.ReadCloser
	options DownloadOptions

	consecFailures int
}

func (r *resumeReader) Read(p []byte) (int, error) {
	for {
		n, err := r.body.Read(p)
		r.offset += int64(n)
		if n > 0 {
			r.consecFailures = 0
			return n, nil
		}
		if err == nil {
			continue
		}
		if err == io.EOF {
			if r.total < 0 {
				if r.classifyUnknownEOF() {
					return 0, io.EOF
				}
				continue
			}
			if r.offset >= r.total {
				return 0, io.EOF
			}
		}
		if r.ctx.Err() != nil {
			return 0, err
		}
		_ = r.body.Close()
		body, resumeErr := r.resume()
		if resumeErr != nil {
			if r.ctx.Err() != nil {
				return 0, err
			}
			return 0, fmt.Errorf("dump stream interrupted at %s: %w", r.progressLabel(), resumeErr)
		}
		r.body = body
	}
}

func (r *resumeReader) ifRangeValidator() string {
	if r.etag != "" && !strings.HasPrefix(r.etag, "W/") {
		return r.etag
	}
	return r.lastMod
}

func (r *resumeReader) resume() (io.ReadCloser, error) {
	if r.ifRangeValidator() == "" {
		return nil, fmt.Errorf("cannot resume safely: the original response has no strong ETag or Last-Modified to verify the object is unchanged")
	}
	var lastErr error
	for r.consecFailures < maxResumeAttempts {
		r.consecFailures++
		if !sleepContext(r.ctx, resumeBackoffFor(r.consecFailures)) {
			return nil, r.ctx.Err()
		}
		body, err := r.openRange()
		if err == nil {
			return body, nil
		}
		lastErr = err
	}
	return nil, fmt.Errorf("resume failed after %d attempts: %w", maxResumeAttempts, lastErr)
}

func (r *resumeReader) openRange() (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(r.ctx, http.MethodGet, r.url, nil)
	if err != nil {
		return nil, fmt.Errorf("build resume request: %w", err)
	}
	req.Header.Set("User-Agent", downloadUserAgent)
	req.Header.Set("Accept", "*/*")
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-", r.offset))
	req.Header.Set("If-Range", r.ifRangeValidator())
	resp, err := r.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("resume request: %w", err)
	}
	if resp.StatusCode != http.StatusPartialContent {
		status := resp.StatusCode
		_ = resp.Body.Close()
		if status == http.StatusOK {
			return nil, fmt.Errorf("server ignored the Range request (status 200); the dump object may have changed mid-download")
		}
		return nil, fmt.Errorf("resume request returned status %d", status)
	}
	start, total, err := parseContentRange(resp.Header.Get("Content-Range"))
	if err != nil {
		_ = resp.Body.Close()
		return nil, err
	}
	if start != r.offset {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("Content-Range starts at byte %d, want %d", start, r.offset)
	}
	if r.total >= 0 && total >= 0 && total != r.total {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("dump object changed mid-download: size %d, started with %d", total, r.total)
	}
	return resp.Body, nil
}

func (r *resumeReader) classifyUnknownEOF() bool {
	validator := r.ifRangeValidator()
	if validator == "" {
		return true
	}
	if r.consecFailures >= maxResumeAttempts {
		return true
	}
	r.consecFailures++
	probeCtx, cancelProbe := context.WithCancel(r.ctx)
	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, r.url, nil)
	if err != nil {
		cancelProbe()
		return true
	}
	req.Header.Set("User-Agent", downloadUserAgent)
	req.Header.Set("Accept", "*/*")
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-", r.offset))
	req.Header.Set("If-Range", validator)
	if r.options.OnEOFProbeStart != nil {
		r.options.OnEOFProbeStart()
	}
	probeTimeout := r.options.EOFProbeHeaderTimeout
	if probeTimeout <= 0 {
		probeTimeout = eofProbeHeaderTimeout
	}
	headerTimer := time.AfterFunc(probeTimeout, cancelProbe)
	resp, err := r.client.Do(req)
	headerInTime := headerTimer.Stop()
	if r.options.OnEOFProbeDone != nil {
		r.options.OnEOFProbeDone()
	}
	if !headerInTime {
		cancelProbe()
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		return true
	}
	if err != nil {
		cancelProbe()
		return true
	}
	resp.Body = &eofProbeBody{ReadCloser: resp.Body, cancel: cancelProbe}
	switch resp.StatusCode {
	case http.StatusPartialContent:
		start, total, perr := parseContentRange(resp.Header.Get("Content-Range"))
		if perr != nil || start != r.offset {
			_ = resp.Body.Close()
			return true
		}
		if total >= 0 {
			r.total = total
		}
		_ = r.body.Close()
		r.body = resp.Body
		return false
	case http.StatusRequestedRangeNotSatisfiable:
		size, ok := parseRangeNotSatisfiableTotal(resp.Header.Get("Content-Range"))
		_ = resp.Body.Close()
		if !ok || size <= r.offset {
			return true
		}
		r.total = size
		return false
	default:
		_ = resp.Body.Close()
		return true
	}
}

type eofProbeBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b *eofProbeBody) Close() error {
	b.cancel()
	return b.ReadCloser.Close()
}

func parseRangeNotSatisfiableTotal(s string) (int64, bool) {
	const prefix = "bytes */"
	if !strings.HasPrefix(s, prefix) {
		return 0, false
	}
	n, err := strconv.ParseInt(strings.TrimPrefix(s, prefix), 10, 64)
	if err != nil {
		return 0, false
	}
	return n, true
}

func (r *resumeReader) Close() error {
	if r.body == nil {
		return nil
	}
	return r.body.Close()
}

func (r *resumeReader) progressLabel() string {
	if r.total > 0 {
		return fmt.Sprintf("%d of %d bytes", r.offset, r.total)
	}
	return fmt.Sprintf("%d bytes", r.offset)
}

func resumeBackoffFor(consecutive int) time.Duration {
	d := resumeBackoffBase
	for i := 1; i < consecutive; i++ {
		d *= 2
		if d >= resumeBackoffMax {
			return resumeBackoffMax
		}
	}
	return d
}

func sleepContext(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func parseContentRange(s string) (start, total int64, err error) {
	total = -1
	const prefix = "bytes "
	if !strings.HasPrefix(s, prefix) {
		return 0, 0, fmt.Errorf("malformed Content-Range %q", s)
	}
	body := strings.TrimPrefix(s, prefix)
	slash := strings.LastIndexByte(body, '/')
	if slash < 0 {
		return 0, 0, fmt.Errorf("malformed Content-Range %q", s)
	}
	if totalPart := body[slash+1:]; totalPart != "*" {
		if total, err = strconv.ParseInt(totalPart, 10, 64); err != nil {
			return 0, 0, fmt.Errorf("malformed Content-Range %q: %v", s, err)
		}
	}
	dash := strings.IndexByte(body[:slash], '-')
	if dash < 0 {
		return 0, 0, fmt.Errorf("malformed Content-Range %q", s)
	}
	if start, err = strconv.ParseInt(body[:dash], 10, 64); err != nil {
		return 0, 0, fmt.Errorf("malformed Content-Range %q: %v", s, err)
	}
	return start, total, nil
}

func extractSourceDate(rawURL string) string {
	base := rawURL
	if i := strings.LastIndex(base, "/"); i >= 0 {
		base = base[i+1:]
	}
	const marker = "_dump_"
	if i := strings.Index(base, marker); i >= 0 {
		rest := base[i+len(marker):]
		if j := strings.Index(rest, "."); j > 0 {
			return rest[:j]
		}
	}
	return ""
}

type countingReader struct {
	r      io.Reader
	n      int64
	total  int64
	report func(n, total int64)
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	if c.report != nil && n > 0 {
		c.report(c.n, c.total)
	}
	return n, err
}
