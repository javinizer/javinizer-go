package batch

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

type stubScraper struct{ name string }

func (s *stubScraper) Name() string { return s.name }
func (s *stubScraper) Search(_ context.Context, id string) (*models.ScraperResult, error) {
	parts := strings.Split(id, "-")
	valid := len(parts) == 2 && len(parts[0]) > 0 && len(parts[1]) > 0
	for _, r := range parts[0] {
		valid = valid && ((r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z'))
	}
	if len(parts) == 2 {
		for _, r := range parts[1] {
			valid = valid && (r >= '0' && r <= '9')
		}
	}
	if !valid {
		return nil, fmt.Errorf("movie not found: %s", id)
	}
	d, _ := time.Parse("2006-01-02", "2024-01-15")
	return &models.ScraperResult{
		Source: s.name, SourceURL: "https://example.com/results/" + id, Language: "ja", ID: id, ContentID: id,
		Title: "Test Movie " + id, OriginalTitle: "テストムービー " + id, Description: "Test movie",
		ReleaseDate: &d, Runtime: 120, Director: "Test Director", Maker: "Test Studio", Label: "Test Label", Series: "Test Series",
		Actresses: []models.ActressInfo{{FirstName: "Test", LastName: "Actress 1", JapaneseName: "テスト女優1", DMMID: 1001}, {FirstName: "Test", LastName: "Actress 2", JapaneseName: "テスト女優2", DMMID: 1002}},
		Genres:    []string{"Drama", "Action"}, PosterURL: "https://example.com/posters/" + id + ".jpg", CoverURL: "https://example.com/covers/" + id + ".jpg",
		ScreenshotURL: []string{"https://example.com/screens/" + id + "-1.jpg", "https://example.com/screens/" + id + "-2.jpg"},
		TrailerURL:    "https://example.com/trailers/" + id + ".mp4",
	}, nil
}
func (s *stubScraper) GetURL(_ context.Context, id string) (string, error) {
	return "https://example.com/results/" + id, nil
}
func (s *stubScraper) IsEnabled() bool                 { return true }
func (s *stubScraper) Close() error                    { return nil }
func (s *stubScraper) Config() *models.ScraperSettings { return &models.ScraperSettings{Enabled: true} }

func makeBatchFiles(t *testing.T, dir string, count int, patterns []string) []string {
	t.Helper()
	files := make([]string, count)
	for i := range files {
		files[i] = seedFile(t, filepath.Join(dir, fmt.Sprintf(patterns[i%len(patterns)], i+1)), "")
	}
	return files
}

func validBatchFiles(t *testing.T, count int) ([]string, string) {
	t.Helper()
	dir := t.TempDir()
	return makeBatchFiles(t, dir, count, []string{"IPX-%03d.mp4", "SSIS-%03d.mkv", "STARS-%03d.avi", "ABW-%03d.mp4", "MIDV-%03d.mkv"}), dir
}

func TestProcessBatchJobConcurrentScenarios(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping concurrent integration test in short mode")
	}
	cfgFor := func(prio string, workers int) *config.Config {
		return &config.Config{Scrapers: config.ScrapersConfig{Priority: []string{prio}}, Performance: config.PerformanceConfig{MaxWorkers: workers, WorkerTimeout: 30}}
	}
	t.Run("basic", func(t *testing.T) {
		files, _ := validBatchFiles(t, 10)
		cfg := cfgFor("r18dev", 3)
		deps := createTestDeps(t, cfg, "")
		job := deps.JobStore.CreateJobBatch(files)
		require.NoError(t, testStartScrape(context.Background(), job, cfg, deps.CoreDeps.DB, deps.CoreDeps.ScraperRegistry, nil, false, false))
		st := job.GetStatus()
		assert.Equal(t, models.JobStatusCompleted, st.Status)
		assert.Equal(t, len(files), st.TotalFiles)
		assert.Equal(t, 100.0, st.Progress)
		assert.Len(t, st.Results, len(files))
		assert.Equal(t, len(files), st.Completed+st.Failed)
	})
	t.Run("cancellation", func(t *testing.T) {
		files, _ := validBatchFiles(t, 25)
		cfg := cfgFor("r18dev", 2)
		deps := createTestDeps(t, cfg, "")
		job := deps.JobStore.CreateJobBatch(files)
		done := make(chan struct{})
		go func() {
			_ = testStartScrape(context.Background(), job, cfg, deps.CoreDeps.DB, deps.CoreDeps.ScraperRegistry, nil, false, false)
			close(done)
		}()
		time.Sleep(500 * time.Millisecond)
		job.Lifecycle().Cancel()
		waitSignal(t, done, "job cancel")
		st := job.GetStatus()
		assert.Contains(t, []models.JobStatus{models.JobStatusCancelled, models.JobStatusCompleted}, st.Status)
		assert.Less(t, st.Completed, len(files))
	})
	t.Run("race reads", func(t *testing.T) {
		files, _ := validBatchFiles(t, 20)
		cfg := cfgFor("r18dev", 5)
		deps := createTestDeps(t, cfg, "")
		job := deps.JobStore.CreateJobBatch(files)
		done, readsDone := make(chan struct{}), make(chan struct{})
		go func() {
			_ = testStartScrape(context.Background(), job, cfg, deps.CoreDeps.DB, deps.CoreDeps.ScraperRegistry, nil, false, false)
			close(done)
		}()
		go func() {
			defer close(readsDone)
			for i := 0; i < 100 && job.GetStatus().Status != models.JobStatusCompleted; i++ {
				time.Sleep(10 * time.Millisecond)
			}
		}()
		<-done
		<-readsDone
		assert.Equal(t, models.JobStatusCompleted, job.GetStatus().Status)
	})
	t.Run("database safety", func(t *testing.T) {
		files, dir := validBatchFiles(t, 1)
		files = append(files, seedFile(t, filepath.Join(dir, "sub1", "IPX-001.mp4"), ""), seedFile(t, filepath.Join(dir, "sub2", "IPX-001.mp4"), ""))
		cfg := cfgFor("stub", 1)
		deps := createTestDeps(t, cfg, "")
		deps.CoreDeps.GetRegistry().RegisterInstance(&stubScraper{name: "stub"})
		job := deps.JobStore.CreateJobBatch(files)
		require.NoError(t, testStartScrape(context.Background(), job, cfg, deps.CoreDeps.DB, deps.CoreDeps.ScraperRegistry, []string{"stub"}, false, false))
		st := job.GetStatus()
		assert.True(t, st.Status == models.JobStatusCompleted && st.Completed == len(files) && st.Failed == 0)
		movie, err := deps.Repos.MovieRepo.FindByID(context.Background(), "IPX-001")
		require.NoError(t, err)
		assert.Equal(t, [2]string{"Test Movie IPX-001", "Test Studio"}, [2]string{movie.Title, movie.Maker})
	})
	t.Run("worker pool error handling", func(t *testing.T) {
		valid, dir := validBatchFiles(t, 5)
		invalid := makeBatchFiles(t, dir, 5, []string{"movie_backup_%d.mp4", "random123video.mkv", "nohyphenhere%d.avi", "123456.mp4", "xy.mp4"})
		files := make([]string, 0, len(valid)+len(invalid))
		for i := range valid {
			files = append(files, valid[i], invalid[i])
		}
		cfg := cfgFor("stub", 3)
		deps := createTestDeps(t, cfg, "")
		deps.CoreDeps.GetRegistry().RegisterInstance(&stubScraper{name: "stub"})
		job := deps.JobStore.CreateJobBatch(files)
		require.NoError(t, testStartScrape(context.Background(), job, cfg, deps.CoreDeps.DB, deps.CoreDeps.ScraperRegistry, []string{"stub"}, false, false))
		st := job.GetStatus()
		assert.True(t, st.Status == models.JobStatusCompleted && st.Completed == len(valid) && st.Failed == len(invalid))
		for _, f := range valid {
			assert.True(t, st.Results[f].Status == models.JobStatusCompleted && st.Results[f].Movie != nil)
		}
		for _, f := range invalid {
			assert.True(t, st.Results[f].Status == models.JobStatusFailed && st.Results[f].Error != "")
		}
	})
}

func TestJobEventBroadcasterConcurrentSends(t *testing.T) {
	files := make([]string, 10)
	for i := range files {
		files[i] = fmt.Sprintf("/test/file-%d.mp4", i)
	}
	job := worker.NewJobStore(nil, nil, nil, "", nil, nil).CreateJobBatch(files)
	sub := job.Subscribe()
	defer sub.Close()
	var mu sync.Mutex
	var events []worker.JobEvent
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ev := range sub.Events() {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		}
	}()
	var wg sync.WaitGroup
	for g := 0; g < 10; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			mid := fmt.Sprintf("movie-%d", id)
			job.SendJobEvent(worker.JobEvent{JobID: job.ID, MovieID: mid, Step: worker.StepScrape, Message: "Starting"})
			for i := 0; i < 10; i++ {
				job.SendJobEvent(worker.JobEvent{JobID: job.ID, MovieID: mid, Step: worker.StepScrape, Progress: float64(i) / 10, Message: "Processing"})
				time.Sleep(time.Millisecond)
			}
			job.SendJobEvent(worker.JobEvent{JobID: job.ID, MovieID: mid, Step: worker.StepComplete, Message: "Done"})
		}(g)
	}
	wg.Wait()
	job.CloseEventBroadcaster()
	<-done
	mu.Lock()
	defer mu.Unlock()
	assert.GreaterOrEqual(t, len(events), 120)
}

func TestBatchJobResultConsistency(t *testing.T) {
	const n = 50
	files := make([]string, n)
	for i := range files {
		files[i] = fmt.Sprintf("/test/file-%d.mp4", i)
	}
	job := worker.NewJobStore(nil, nil, nil, "", nil, nil).CreateJobBatch(files)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			time.Sleep(time.Duration(idx%10) * time.Millisecond)
			now := time.Now()
			setJobResult(job, files[idx], &resultstore.MovieResult{
				FileMatchInfo: models.FileMatchInfo{Path: files[idx], MovieID: fmt.Sprintf("TEST-%03d", idx)},
				Status:        models.JobStatusCompleted, Movie: &models.Movie{ID: fmt.Sprintf("TEST-%03d", idx)},
				StartedAt: now, EndedAt: &now,
			})
		}(i)
	}
	var reads atomic.Int32
	readsDone := make(chan struct{})
	go func() {
		defer close(readsDone)
		for i := 0; i < 100; i++ {
			st := job.GetStatus()
			assert.True(t, st.TotalFiles == n && st.Completed <= n && st.Failed <= n && st.Progress <= 100.0)
			reads.Add(1)
			time.Sleep(5 * time.Millisecond)
		}
	}()
	wg.Wait()
	<-readsDone
	st := job.GetStatus()
	assert.True(t, st.Completed == n && st.Failed == 0 && st.Progress == 100.0 && len(st.Results) == n)
	t.Logf("performed %d concurrent status reads", reads.Load())
}
