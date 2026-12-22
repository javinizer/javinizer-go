package batch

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
	"github.com/mattn/go-sqlite3"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

func TestPreviewOrganize_InvalidJSON(t *testing.T) {
	initTestWebSocket(t)

	cfg := &config.Config{}
	deps := createTestDeps(t, cfg, "")

	router := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/preview", previewOrganize(testkit.GetTestRuntime(deps)))

	w := performJSONRequest(router, "POST", "/batch/some-id/results/TEST-001/preview", bytes.NewBufferString("{bad json"))

	assert.Equal(t, 400, w.Code)
}

func TestPreviewOrganize_JobNotFound(t *testing.T) {
	initTestWebSocket(t)

	cfg := &config.Config{
		Output: config.OutputConfig{
			Template: config.OutputTemplateConfig{
				FolderFormat: "<ID>",
				FileFormat:   "<ID>",
			},
		},
		API: config.APIConfig{
			Security: config.SecurityConfig{
				AllowedDirectories: []string{"/output"},
			},
		},
	}
	deps := createTestDeps(t, cfg, "")

	router := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/preview", previewOrganize(testkit.GetTestRuntime(deps)))

	body, _ := json.Marshal(contracts.OrganizePreviewRequest{
		Destination: "/output",
	})
	w := performJSONRequest(router, "POST", "/batch/nonexistent/results/TEST-001/preview", bytes.NewBuffer(body))

	assert.Equal(t, 404, w.Code)
	assert.Contains(t, w.Body.String(), "Job not found")
}

func newDisplayTitlePreviewConfig(tmpl string) *config.Config {
	return &config.Config{
		Scrapers: config.ScrapersConfig{Priority: []string{"r18dev"}},
		Metadata: config.MetadataConfig{
			NFO: config.NFOConfig{
				Format: config.NFOFormatConfig{DisplayTitle: tmpl},
			},
		},
	}
}

func addDisplayPreviewResult(deps *core.APIDeps) string {
	job := deps.GetJobStore().CreateJobBatch([]string{"preview.mp4"})
	setJobResult(job, "preview.mp4", &resultstore.MovieResult{
		ResultID:      "ABC-001",
		FileMatchInfo: models.FileMatchInfo{MovieID: "MKMP-094"},
		Movie:         &models.Movie{ID: "MKMP-094", ContentID: "MKMP-094", Title: "Stored"},
	})
	return job.GetID()
}

func TestPreviewDisplayTitle_MissingMovie(t *testing.T) {
	initTestWebSocket(t)

	deps := createTestDeps(t, newDisplayTitlePreviewConfig("[<ID>] <TITLE>"), "")
	batchDeps := testkit.GetTestRuntime(deps)

	router := newTestRouter(http.MethodPost, "/api/v1/batch/:id/results/:resultId/display-title-preview", previewDisplayTitle(batchDeps))

	w := performJSONRequest(router, "POST", "/api/v1/batch/test-id/results/ABC-001/display-title-preview", bytes.NewReader([]byte(`{}`)))

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestPreviewDisplayTitle_InvalidJSON(t *testing.T) {
	initTestWebSocket(t)

	deps := createTestDeps(t, newDisplayTitlePreviewConfig("[<ID>] <TITLE>"), "")
	batchDeps := testkit.GetTestRuntime(deps)

	router := newTestRouter(http.MethodPost, "/api/v1/batch/:id/results/:resultId/display-title-preview", previewDisplayTitle(batchDeps))

	w := performJSONRequest(router, "POST", "/api/v1/batch/test-id/results/ABC-001/display-title-preview", bytes.NewReader([]byte(`{not json`)))

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestPreviewDisplayTitle_FactoryUnavailable(t *testing.T) {
	initTestWebSocket(t)

	cfg := newDisplayTitlePreviewConfig("[<ID>] <TITLE>")
	cfg.Matching = config.MatchingConfig{RegexEnabled: true, RegexPattern: `(unclosed[`}

	deps := createTestDeps(t, cfg, "")
	batchDeps := testkit.GetTestRuntime(deps)
	jobID := addDisplayPreviewResult(deps)

	router := newTestRouter(http.MethodPost, "/api/v1/batch/:id/results/:resultId/display-title-preview", previewDisplayTitle(batchDeps))

	body, _ := json.Marshal(contracts.DisplayTitlePreviewRequest{
		Movie: &contracts.MovieView{ID: "MKMP-094", Title: "Ayaka Tomoda"},
	})
	w := performJSONRequest(router, "POST", "/api/v1/batch/"+jobID+"/results/ABC-001/display-title-preview", bytes.NewReader(body))

	assert.Equal(t, http.StatusInternalServerError, w.Code)
}

func TestPreviewOrganizeCancellationAfterAuthoritativeReadDoesNotMutate(t *testing.T) {
	root := t.TempDir()
	filePath := filepath.Join(root, "IPX-535.mp4")
	videoBytes := []byte("unchanged video")
	require.NoError(t, os.WriteFile(filePath, videoBytes, 0o644))
	cfg := config.DefaultConfig(nil, nil)
	cfg.API.Security.AllowedDirectories = []string{root}
	cfg.Output.Operation.OperationMode = "in-place"
	deps := createTestDeps(t, cfg, "")
	rt := testkit.GetTestRuntime(deps)
	repo := deps.Repos.MovieRepo
	movie := &models.Movie{ID: "IPX-535", ContentID: "ipx00535", Title: "Authoritative title"}
	require.NoError(t, repo.Create(context.Background(), movie))
	beforeMovie, err := repo.FindByContentID(context.Background(), movie.ContentID)
	require.NoError(t, err)
	job := createJobWithWF(deps, cfg, []string{filePath})
	setJobResult(job, filePath, &resultstore.MovieResult{
		ResultID: "preview-result", Revision: 7,
		FileMatchInfo: models.FileMatchInfo{Path: filePath, MovieID: movie.ID},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: movie.ID, ContentID: movie.ContentID, Title: "Stale job title"},
	})
	setJobStatus(job, models.JobStatusCompleted)
	beforeStatus := job.GetStatus()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	projectionRepo, ok := repo.(database.MovieProjectionRepositoryInterface)
	require.True(t, ok)
	reads := 0
	deps.Repos.MovieRepo = authorityProjectionRepo{
		authorityLookupRepo: authorityLookupRepo{
			MovieRepositoryInterface: repo,
			findByID:                 repo.FindByID,
			findByContentID: func(readCtx context.Context, contentID string) (*models.Movie, error) {
				reads++
				require.NoError(t, readCtx.Err(), "the authority lookup must succeed before cancellation")
				loaded, readErr := repo.FindByContentID(readCtx, contentID)
				require.NoError(t, readErr)
				require.Equal(t, beforeMovie, loaded)
				// Cancel at a synchronous repository boundary, not a timer or
				// context callback. The real Preview must reject this context.
				cancel()
				return loaded, nil
			},
		},
		findProjection: projectionRepo.FindAuthoritativeProjections,
	}
	router := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/preview", previewOrganize(rt))
	req := httptest.NewRequest(http.MethodPost, "/batch/"+job.GetID()+"/results/preview-result/preview", bytes.NewBufferString(`{"operation_mode":"in-place"}`)).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, 1, reads)
	require.ErrorIs(t, ctx.Err(), context.Canceled)
	require.Equal(t, http.StatusInternalServerError, w.Code)
	var response contracts.ErrorResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
	require.Equal(t, "Preview failed: context canceled", response.Error, "must reach Preview rather than fail authority resolution")
	require.Equal(t, beforeStatus, job.GetStatus(), "preview failure must not start apply or edit job results")
	afterMovie, err := repo.FindByContentID(context.Background(), movie.ContentID)
	require.NoError(t, err)
	require.Equal(t, beforeMovie, afterMovie)
	operations, err := deps.Repos.BatchFileOpRepo.FindByBatchJobID(context.Background(), job.GetID())
	require.NoError(t, err)
	require.Empty(t, operations)
	got, err := os.ReadFile(filePath)
	require.NoError(t, err)
	require.Equal(t, videoBytes, got)
	entries, err := os.ReadDir(root)
	require.NoError(t, err)
	require.Len(t, entries, 1, "preview failure must not generate or organize files")
	require.Equal(t, filepath.Base(filePath), entries[0].Name())
}

func previewTableSnapshot(t *testing.T, db *database.DB) string {
	t.Helper()
	var tables []string
	require.NoError(t, db.Raw("SELECT name FROM sqlite_master WHERE type='table' ORDER BY name").Scan(&tables).Error)
	out := map[string]any{}
	for _, table := range tables {
		var rows []map[string]interface{}
		require.NoError(t, db.Raw(fmt.Sprintf("SELECT * FROM %q ORDER BY rowid", table)).Find(&rows).Error)
		out[table] = rows
	}
	data, err := json.Marshal(out)
	require.NoError(t, err)
	return string(data)
}

func TestPreviewCastErrorsNeverReturnProvisionalMovie(t *testing.T) {
	for _, mode := range []string{"no database", "persisted missing", "cast changed", "lookup failed", "rename failed", "upsert failed", "rollback failed", "invalid rename and rollback failed", "canceled"} {
		t.Run(mode, func(t *testing.T) {
			deps := createTestDeps(t, newDisplayTitlePreviewConfig("<ACTORS>"), "")
			a := models.Actress{FirstName: "Original", Verified: true, Origin: "user"}
			require.NoError(t, deps.Repos.DB.Create(&a).Error)
			authority, err := deps.Repos.MovieRepo.Upsert(t.Context(), &models.Movie{ContentID: "ERROR-401", ID: "ERROR-401", Title: "Title", Actresses: []models.Actress{a}})
			require.NoError(t, err)
			baseline := authority.Clone()
			candidate := contracts.MovieViewToModel(contracts.MovieViewFromModel(authority))
			candidate.Actresses[0].FirstName = "Edited"
			version := models.ActressCastVersion(authority.Actresses)
			db := deps.Repos.DB
			ctx := t.Context()
			status := http.StatusInternalServerError
			switch mode {
			case "no database":
				db, status = nil, http.StatusServiceUnavailable
			case "persisted missing":
				authority.ContentID, candidate.ContentID = "MISSING", "MISSING"
				status = http.StatusConflict
			case "cast changed":
				require.NoError(t, db.Model(&models.Actress{}).Where("id=?", a.ID).Update("first_name", "Concurrent").Error)
				status = http.StatusConflict
			case "lookup failed":
				require.NoError(t, db.Exec("ALTER TABLE movies RENAME TO hidden_movies").Error)
			case "rename failed":
				require.NoError(t, db.Exec("CREATE TRIGGER deny_preview_rename BEFORE UPDATE ON actresses BEGIN SELECT RAISE(ABORT,'denied rename'); END").Error)
			case "upsert failed":
				require.NoError(t, db.Exec("CREATE TRIGGER deny_preview_movie BEFORE UPDATE OF title ON movies BEGIN SELECT RAISE(ABORT,'denied upsert'); END").Error)
			case "rollback failed", "invalid rename and rollback failed":
				if mode == "invalid rename and rollback failed" {
					candidate.Actresses[0].FirstName = ""
					status = http.StatusBadRequest
				}
				pool, err := db.DB.DB()
				require.NoError(t, err)
				pool.SetMaxOpenConns(1)
				conn, err := pool.Conn(t.Context())
				require.NoError(t, err)
				require.NoError(t, conn.Raw(func(c any) error {
					c.(*sqlite3.SQLiteConn).RegisterAuthorizer(func(op int, a, _, _ string) int {
						if op == sqlite3.SQLITE_TRANSACTION && a == "ROLLBACK" {
							return sqlite3.SQLITE_DENY
						}
						return sqlite3.SQLITE_OK
					})
					return nil
				}))
				require.NoError(t, conn.Close())
			case "canceled":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
				status = http.StatusServiceUnavailable
			}
			before := previewTableSnapshot(t, deps.Repos.DB)
			original := candidate.Clone()
			projected, resolveErr := previewProposedCast(ctx, db, authority, baseline, candidate, previewCastView(candidate, version), true)
			require.Nil(t, projected)
			require.NotNil(t, resolveErr)
			require.Equal(t, status, resolveErr.Status, resolveErr.Err)
			if mode == "invalid rename and rollback failed" {
				// Preserve the existing joined-error classification convention:
				// the typed input error still yields 400, but cleanup failure must
				// never leak a provisional movie or durable writes.
				require.Contains(t, resolveErr.Err, "must retain at least one non-empty name")
				require.Contains(t, resolveErr.Err, "rollback movie preview")
			}
			require.Equal(t, before, previewTableSnapshot(t, deps.Repos.DB))
			require.Equal(t, original, candidate)
		})
	}
}

func TestPreviewCastCreatesOnlyProvisionalNewIdentities(t *testing.T) {
	deps := createTestDeps(t, newDisplayTitlePreviewConfig("<ACTORS>"), "")
	authority := &models.Movie{ContentID: "NEW-401", ID: "NEW-401", Title: "Title", Actresses: []models.Actress{}}
	candidate := authority.Clone()
	candidate.Actresses = []models.Actress{{FirstName: "New"}}
	before := previewTableSnapshot(t, deps.Repos.DB)
	projection, resolveErr := previewProposedCast(t.Context(), deps.Repos.DB, authority, authority, candidate, previewCastView(candidate, models.ActressCastVersion(authority.Actresses)), false)
	require.Nil(t, resolveErr)
	require.Len(t, projection.Credits, 1)
	require.NotZero(t, projection.Credits[0].ActressID)
	require.Equal(t, "New", projection.Credits[0].Actress.FirstName)
	require.Zero(t, candidate.Actresses[0].ID)
	require.Equal(t, before, previewTableSnapshot(t, deps.Repos.DB))
}

func previewCastView(movie *models.Movie, version string) *contracts.MovieView {
	view := contracts.MovieViewFromModel(movie)
	view.CastVersion = version
	return view
}

func TestCreditPreviewCandidateRenameMatchesSavedQuarantine(t *testing.T) {
	deps := createTestDeps(t, newDisplayTitlePreviewConfig("<ACTORS>"), "")
	a := models.Actress{FirstName: "Original", Origin: "scraper"}
	b := models.Actress{FirstName: "Edited", Origin: "scraper"}
	require.NoError(t, deps.Repos.DB.Create(&a).Error)
	require.NoError(t, deps.Repos.DB.Create(&b).Error)
	m := models.Movie{ContentID: "REVIEW-CANDIDATE", ID: "REVIEW-CANDIDATE", Title: "Title", Actresses: []models.Actress{a}}
	_, err := deps.Repos.MovieRepo.Upsert(t.Context(), &m)
	require.NoError(t, err)
	authority, err := deps.Repos.MovieRepo.FindByContentID(t.Context(), m.ContentID)
	require.NoError(t, err)
	require.Len(t, authority.Actresses, 1)
	require.False(t, authority.Actresses[0].AmbiguityQuarantined)
	job := deps.JobStore.CreateJobBatch([]string{"synthetic.mp4"})
	job.Controller().SetJobStatus(models.JobStatusCompleted)
	setJobResult(job, "synthetic.mp4", &resultstore.MovieResult{ResultID: "candidate", Revision: 1, Status: models.JobStatusCompleted, FileMatchInfo: models.FileMatchInfo{Path: "synthetic.mp4", MovieID: m.ID}, Movie: authority, PersistedMovie: true})
	router := gin.New()
	rt := testkit.GetTestRuntime(deps)
	router.POST("/batch/:id/results/:resultId/display-title-preview", previewDisplayTitle(rt))
	router.PATCH("/batch/:id/results/:resultId", updateBatchMovie(rt))
	view := contracts.MovieViewFromModel(authority)
	view.Actresses[0].FirstName = "Edited"
	view.Actresses[0].Verified, view.Actresses[0].Origin, view.Actresses[0].NameKey = true, "user", "forged"
	beforeTables := previewTableSnapshot(t, deps.Repos.DB)
	path := "/batch/" + job.GetID() + "/results/candidate"
	preview := doJSON(t, router, http.MethodPost, path+"/display-title-preview", contracts.DisplayTitlePreviewRequest{Movie: view})
	require.Equal(t, http.StatusOK, preview.Code, preview.Body.String())
	var p contracts.DisplayTitlePreviewResponse
	require.NoError(t, json.Unmarshal(preview.Body.Bytes(), &p))
	require.Equal(t, beforeTables, previewTableSnapshot(t, deps.Repos.DB))
	revision := uint64(1)
	patch := doJSON(t, router, http.MethodPatch, path, contracts.UpdateMovieRequest{Movie: view, ExpectedResultRevision: &revision})
	require.Equal(t, http.StatusOK, patch.Code, patch.Body.String())
	stored, err := deps.Repos.MovieRepo.FindByContentID(t.Context(), m.ContentID)
	require.NoError(t, err)
	require.Empty(t, stored.DisplayTitle)
	require.True(t, stored.Credits[0].Actress.AmbiguityQuarantined)
	require.Equal(t, p.DisplayTitle, stored.DisplayTitle)
}

type uncAdmissionFS struct {
	afero.Fs
	statPaths []string
}

func (fs *uncAdmissionFS) Stat(name string) (os.FileInfo, error) {
	fs.statPaths = append(fs.statPaths, name)
	return nil, os.ErrPermission
}

func TestPreviewOrganizeRejectsUNCBeforePathOrWorkflowAccess(t *testing.T) {
	// UNC detection is cross-platform. This exercises the real registered
	// endpoint without simulating Windows or accessing any remote share.
	tests := []struct {
		name        string
		destination string
	}{
		{"standard", `\\unc-policy.invalid\media`},
		{"Win32 namespace", `\\?\uNc\unc-policy.invalid\media`},
		{"NT namespace", `\??\UnC\unc-policy.invalid\media`},
		{"device namespace", `\\.\unC\unc-policy.invalid\media`},
		{"server only", `\\unc-policy.invalid`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			source := filepath.Join(root, "IPX-535.mp4")
			video := []byte("unchanged source video")
			require.NoError(t, os.WriteFile(source, video, 0o600))
			cfg := config.DefaultConfig(nil, nil)
			cfg.System.TempDir = filepath.Join(root, "temp")
			cfg.Output.Operation.OperationMode = "organize"
			// Even an explicitly listed destination/server cannot override
			// AllowUNC=false. Rejection must precede filesystem validation.
			cfg.API.Security.AllowedDirectories = []string{root, tt.destination}
			cfg.API.Security.AllowedUNCServers = []string{"unc-policy.invalid"}
			cfg.API.Security.AllowUNC = false
			deps := createTestDeps(t, cfg, "")
			fs := &uncAdmissionFS{Fs: afero.NewMemMapFs()}
			deps.Fs = fs

			// A legacy job has no ApplyPlan to replace the request's explicit
			// organize mode or destination, and no running workflow.
			job := deps.JobStore.CreateJobBatch([]string{source})
			setJobResult(job, source, &resultstore.MovieResult{
				ResultID: "preview-result", Revision: 7,
				FileMatchInfo: models.FileMatchInfo{Path: source, MovieID: "IPX-535"},
				Status:        models.JobStatusCompleted,
				Movie:         &models.Movie{ID: "IPX-535", ContentID: "ipx00535", Title: "Unchanged title"},
			})
			setJobStatus(job, models.JobStatusCompleted)
			before := job.GetStatus()
			require.Nil(t, before.ApplyPlan)

			// Authority resolution precedes workflow construction. Observe
			// both lookup methods so a forbidden preview cannot reach either.
			reads := 0
			repo := deps.Repos.MovieRepo
			deps.Repos.MovieRepo = authorityLookupRepo{
				MovieRepositoryInterface: repo,
				findByContentID: func(ctx context.Context, id string) (*models.Movie, error) {
					reads++
					return repo.FindByContentID(ctx, id)
				},
				findByID: func(ctx context.Context, id string) (*models.Movie, error) {
					reads++
					return repo.FindByID(ctx, id)
				},
			}

			router := gin.New()
			RegisterRoutes(router.Group(""), testkit.GetTestRuntime(deps))
			body, err := json.Marshal(contracts.OrganizePreviewRequest{
				Destination: tt.destination, OperationMode: "organize",
			})
			require.NoError(t, err)
			response := performJSONRequest(router, http.MethodPost, "/batch/"+job.GetID()+"/results/preview-result/preview", bytes.NewReader(body))

			require.Equal(t, http.StatusForbidden, response.Code, response.Body.String())
			var denied contracts.ErrorResponse
			require.NoError(t, json.Unmarshal(response.Body.Bytes(), &denied))
			require.Equal(t, "Access denied to requested directory", denied.Error)
			require.Empty(t, fs.statPaths, "UNC denial must precede path validation")
			require.Zero(t, reads, "UNC denial must precede movie resolution and workflow execution")
			require.Equal(t, before, job.GetStatus(), "denial must not mutate job, result, or revision")
			operations, err := deps.Repos.BatchFileOpRepo.FindByBatchJobID(context.Background(), job.GetID())
			require.NoError(t, err)
			require.Empty(t, operations)
			after, err := os.ReadFile(source)
			require.NoError(t, err)
			require.Equal(t, video, after)
		})
	}
}
