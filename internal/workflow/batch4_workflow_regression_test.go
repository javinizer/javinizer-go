package workflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/template"
)

type recordingPreviewStrategy struct {
	plannedMatches []models.FileMatchInfo
	plannedDests   []string
}

func (s *recordingPreviewStrategy) Plan(match models.FileMatchInfo, _ *models.Movie, destDir string, _ bool) (*organizer.OrganizePlan, error) {
	s.plannedMatches = append(s.plannedMatches, match)
	s.plannedDests = append(s.plannedDests, destDir)
	return &organizer.OrganizePlan{
		SourcePath:         match.Path,
		TargetFile:         match.Name,
		TargetDir:          destDir,
		TargetPath:         destDir + "/" + match.Name,
		PreserveSourcePath: true,
	}, nil
}

func (s *recordingPreviewStrategy) Validate(_ *organizer.OrganizePlan) error {
	return nil
}

func (s *recordingPreviewStrategy) Execute(_ *organizer.OrganizePlan) (*organizer.OrganizeResult, error) {
	return &organizer.OrganizeResult{}, nil
}

func TestPreviewOrchestrator_MultiFileUNCPreparesPathsAndBindsPerFile(t *testing.T) {
	fs := afero.NewMemMapFs()
	src1 := `\\server\share\dir1\IPX-123-pt1.mp4`
	src2 := `\\server\share\dir2\IPX-123-pt2.mp4`
	require.NoError(t, afero.WriteFile(fs, src1, []byte("part1"), 0o644))
	require.NoError(t, afero.WriteFile(fs, src2, []byte("part2"), 0o644))

	strat := &recordingPreviewStrategy{}
	orch := newPreviewOrchestrator(fs, nil, PreviewConfig{
		OpMode: operationmode.OperationModeOrganize,
		ResolveStrategy: func(operationmode.OperationMode) organizer.OperationStrategy {
			return strat
		},
	}, nfo.NFONameConfig{}, template.NewEngine(), nil)

	movie := &models.Movie{ID: "IPX-123", Title: "Test"}
	files := []models.FileMatchInfo{
		{Path: src1, Name: "IPX-123-pt1.mp4", Extension: ".mp4", MovieID: "IPX-123", IsMultiPart: true, PartNumber: 1},
		{Path: src2, Name: "IPX-123-pt2.mp4", Extension: ".mp4", MovieID: "IPX-123", IsMultiPart: true, PartNumber: 2},
	}

	preview, err := orch.Execute(context.Background(), PreviewCmd{
		Movie:         movie,
		FileResults:   files,
		Destination:   `\\server\dest`,
		OperationMode: operationmode.OperationModeOrganize,
		SkipNFO:       true,
		SkipDownload:  true,
	})
	require.NoError(t, err)
	require.Equal(t, []string{src1, src2}, preview.VideoFiles)

	require.GreaterOrEqual(t, len(strat.plannedMatches), 4)
	for _, m := range strat.plannedMatches {
		assert.False(t, strings.Contains(m.Path, `\`), "Plan must receive prepared POSIX path, got %q", m.Path)
	}
	for _, d := range strat.plannedDests {
		assert.Equal(t, "//server/dest", d)
	}
}

func TestDefaultArtifactSweepSecretKey_ColdStartConcurrencyAndPublishError(t *testing.T) {
	t.Run("concurrent cold start never reads 0-byte corrupt key", func(t *testing.T) {
		dir := t.TempDir()
		keyPath := filepath.Join(dir, "Javinizer", artifactStageSecretName)

		oldPath := artifactSweepSecretPath
		t.Cleanup(func() { artifactSweepSecretPath = oldPath })
		artifactSweepSecretPath = func() (string, error) { return keyPath, nil }

		const workers = 16
		start := make(chan struct{})
		keys := make([][]byte, workers)
		errs := make([]error, workers)
		var wg sync.WaitGroup
		for i := 0; i < workers; i++ {
			idx := i
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				keys[idx], errs[idx] = defaultArtifactSweepSecretKey()
			}()
		}
		close(start)
		wg.Wait()

		for i := 0; i < workers; i++ {
			require.NoError(t, errs[i])
			require.Len(t, keys[i], artifactStageSecretBytes)
			assert.Equal(t, keys[0], keys[i])
		}

		entries, err := os.ReadDir(filepath.Dir(keyPath))
		require.NoError(t, err)
		require.Len(t, entries, 1)
		assert.Equal(t, artifactStageSecretName, entries[0].Name())
	})

	t.Run("non-collision publish error discards temp file and returns error", func(t *testing.T) {
		dir := t.TempDir()
		keyPath := filepath.Join(dir, "Javinizer", artifactStageSecretName)

		oldPath, oldPublish := artifactSweepSecretPath, artifactSweepPublishKey
		t.Cleanup(func() {
			artifactSweepSecretPath, artifactSweepPublishKey = oldPath, oldPublish
		})
		artifactSweepSecretPath = func() (string, error) { return keyPath, nil }
		artifactSweepPublishKey = func(src, _ string) error {
			return errors.New("publish denied")
		}

		key, err := defaultArtifactSweepSecretKey()
		require.ErrorContains(t, err, "publish artifact sweep key")
		require.ErrorContains(t, err, "publish denied")
		assert.Nil(t, key)

		entries, rerr := os.ReadDir(filepath.Dir(keyPath))
		require.NoError(t, rerr)
		assert.Empty(t, entries)
	})
}
