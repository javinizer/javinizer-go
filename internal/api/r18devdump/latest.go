package r18devdump

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/r18devdump"
)

const (
	latestSizeTTL     = time.Hour
	latestSizeTimeout = 10 * time.Second
)

type latestDumpResponse struct {
	DownloadBytes           int64 `json:"download_bytes" example:"281450544"`
	EstimatedInstalledBytes int64 `json:"estimated_installed_bytes" example:"1477615356"`
}

// latestSizeCache remembers the published dump size so that opening Settings does not contact r18.dev every time.
type latestSizeCache struct {
	mu        sync.Mutex
	bytes     int64
	fetchedAt time.Time
}

func (l *latestSizeCache) get(ctx context.Context, client *http.Client) (int64, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.bytes > 0 && time.Since(l.fetchedAt) < latestSizeTTL {
		return l.bytes, nil
	}
	ctx, cancel := context.WithTimeout(ctx, latestSizeTimeout)
	defer cancel()
	size, err := r18devdump.LatestSize(ctx, client)
	if err != nil {
		return 0, err
	}
	l.bytes, l.fetchedAt = size, time.Now()
	return size, nil
}

// @Summary Get the size of the latest r18.dev dump
// @Description Report the compressed size of the latest published dump and an estimate of the disk space it uses once installed. Nothing is downloaded. The size is cached for an hour.
// @Tags r18dev
// @Produce json
// @Success 200 {object} latestDumpResponse
// @Failure 502 {object} map[string]string "r18.dev could not be reached or did not report a size"
// @Router /api/v1/r18dev/dump/latest [get]
func (h *dumpHandler) getLatest(c *gin.Context) {
	size, err := h.latestSize.get(c.Request.Context(), h.httpClient)
	if err != nil {
		core.WriteError(c, http.StatusBadGateway, err.Error())
		return
	}
	c.JSON(http.StatusOK, latestDumpResponse{DownloadBytes: size, EstimatedInstalledBytes: r18devdump.EstimateInstalledSize(size)})
}
