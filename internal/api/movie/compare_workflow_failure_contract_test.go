package movie_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/javinizer/javinizer-go/internal/api/contracts"
	movieapi "github.com/javinizer/javinizer-go/internal/api/movie"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/workflow"
	"github.com/stretchr/testify/require"
)

type compareFailureContractWorkflow struct {
	t      *testing.T
	calls  int
	cmd    workflow.CompareCmd
	err    error
	cancel context.CancelFunc
	result *workflow.CompareResult
}

func (w *compareFailureContractWorkflow) Compare(ctx context.Context, cmd workflow.CompareCmd) (*workflow.CompareResult, error) {
	require.NoError(w.t, ctx.Err())
	w.calls++
	w.cmd = cmd
	if w.cancel != nil {
		w.cancel()
	}
	return w.result, w.err
}
func (w *compareFailureContractWorkflow) Scrape(context.Context, scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
	w.t.Fatal("unexpected scrape")
	return nil, nil, nil
}
func (w *compareFailureContractWorkflow) Apply(context.Context, workflow.ApplyCmd) (*workflow.ApplyResult, error) {
	w.t.Fatal("unexpected apply")
	return nil, nil
}
func (w *compareFailureContractWorkflow) Preview(context.Context, workflow.PreviewCmd) (*workflow.PreviewResult, error) {
	w.t.Fatal("unexpected preview")
	return nil, nil
}
func (w *compareFailureContractWorkflow) ScanAndMatch(context.Context, workflow.ScanAndMatchCmd) (*workflow.ScanAndMatchResult, error) {
	w.t.Fatal("unexpected scan")
	return nil, nil
}

func TestCompareWorkflowFailuresRespectTypedMappingAndCancellationPrecedence(t *testing.T) {
	for _, tc := range []struct {
		name   string
		cause  error
		status int
	}{
		{"invalid preset", workflow.ErrInvalidPreset, http.StatusBadRequest},
		{"merge failed", workflow.ErrMergeFailed, http.StatusInternalServerError},
	} {
		for _, cancelAt := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/cancel=%v", tc.name, cancelAt), func(t *testing.T) {
				root := t.TempDir()
				path := filepath.Join(root, "ABC-001.nfo")
				orig := []byte(`<movie><id>ABC-001</id><title>Original NFO</title></movie>`)
				require.NoError(t, os.WriteFile(path, orig, 0o600))
				canon, err := filepath.EvalSymlinks(path)
				require.NoError(t, err)
				parent, cancel := context.WithCancel(t.Context())
				defer cancel()
				adapterErr := fmt.Errorf("comparison adapter: %w", tc.cause)
				adapter := &compareFailureContractWorkflow{t: t, err: adapterErr, result: &workflow.CompareResult{Movie: &models.Movie{ID: "ABC-001", Title: "Partial"}, NFOExists: true, NFOPath: "ABC-001.nfo"}}
				if cancelAt {
					adapter.cancel = cancel
				}
				calls := 0
				deps := movieapi.NewMovieDeps(nil, movieapi.WithWorkflow(func() workflow.WorkflowInterface { calls++; return adapter }))
				deps.AllowedDirs = []string{root}
				r := gin.New()
				movieapi.RegisterRoutes(r.Group("/api/v1"), deps)
				in := contracts.NFOComparisonRequest{NFOPath: path, SelectedScrapers: []string{"adapter-source"}}
				payload, err := json.Marshal(in)
				require.NoError(t, err)
				send := func(ctx context.Context) *httptest.ResponseRecorder {
					req := httptest.NewRequest("POST", "/api/v1/movies/ABC-001/compare-nfo", bytes.NewReader(payload)).WithContext(ctx)
					req.Header.Set("Content-Type", "application/json")
					w := httptest.NewRecorder()
					r.ServeHTTP(w, req)
					return w
				}
				out := send(parent)
				wantCode, wantErr := tc.status, adapterErr.Error()
				if cancelAt {
					wantCode, wantErr = http.StatusGatewayTimeout, "compare timed out"
				}
				require.Equal(t, wantCode, out.Code)
				var failure map[string]any
				require.NoError(t, json.Unmarshal(out.Body.Bytes(), &failure))
				require.Equal(t, map[string]any{"error": wantErr}, failure)
				resolved, err := workflow.ResolveSeamStrings(workflow.SeamStringsInput{})
				require.NoError(t, err)
				require.Equal(t, workflow.CompareCmd{MovieID: "ABC-001", NFOPath: canon, ScalarStrategy: resolved.ScalarStrategy, ArrayStrategy: resolved.ArrayStrategy, SelectedScrapers: in.SelectedScrapers}, adapter.cmd)
				adapter.err, adapter.cancel = nil, nil
				out = send(t.Context())
				require.Equal(t, 200, out.Code)
				require.Contains(t, out.Body.String(), "Partial")
				require.Equal(t, 2, adapter.calls)
				require.Equal(t, 2, calls)
				got, err := os.ReadFile(path)
				require.NoError(t, err)
				require.Equal(t, orig, got)
			})
		}
	}
}
