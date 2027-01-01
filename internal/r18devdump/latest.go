package r18devdump

import (
	"context"
	"fmt"
	"net/http"
)

// LatestSize returns the compressed size in bytes of the latest published dump, without downloading it.
func LatestSize(ctx context.Context, client *http.Client) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, DumpURLOverride(), nil)
	if err != nil {
		return 0, fmt.Errorf("build request: %w", err)
	}
	setDumpHeaders(req)
	resp, err := client.Do(req)
	if err != nil {
		return 0, fmt.Errorf("check latest dump: %w", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("dump endpoint returned status %d", resp.StatusCode)
	}
	if resp.ContentLength <= 0 {
		return 0, fmt.Errorf("dump endpoint did not report a size")
	}
	return resp.ContentLength, nil
}

// EstimateInstalledSize predicts the sidecar size for a compressed dump size. The December 2026 dump grows 5.24 times on import (281 MB to 1.48 GB).
func EstimateInstalledSize(compressed int64) int64 { return compressed * 21 / 4 }
