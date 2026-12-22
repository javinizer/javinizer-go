package models_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/require"
)

func TestJobParseFilesEmptyPreservesDestination(t *testing.T) {
	job := models.Job{ID: "empty-files", Status: models.JobStatusRunning, Results: `{"retained":true}`}
	before := job
	destination := []string{"/owned/keep-first.mp4", "/owned/keep-second.mp4"}
	want := append([]string(nil), destination...)

	require.NoError(t, job.ParseFiles(&destination))
	require.Equal(t, want, destination, "an absent payload is a no-op, not an empty replacement list")
	require.Equal(t, before, job)
}

func TestJobParseFilesInvalidDestinationCanRetry(t *testing.T) {
	job := models.Job{
		ID: "retry-files", Status: models.JobStatusCompleted,
		Files: `["/媒体/映画.mp4","/媒体/予告.mp4","C:\\動画\\作品.mp4"]`,
	}
	before := job
	var invalidDestination *[]string
	err := job.ParseFiles(invalidDestination)
	var invalidErr *json.InvalidUnmarshalError
	require.ErrorAs(t, err, &invalidErr)
	require.ErrorIs(t, err, invalidErr)
	require.Equal(t, reflect.TypeOf(invalidDestination), invalidErr.Type)
	require.EqualError(t, err, "failed to parse files for job retry-files: "+invalidErr.Error())
	require.Nil(t, invalidDestination)
	require.Equal(t, before, job)

	var destination []string
	require.NoError(t, job.ParseFiles(&destination))
	require.Equal(t, []string{"/媒体/映画.mp4", "/媒体/予告.mp4", `C:\動画\作品.mp4`}, destination)
	require.Equal(t, before, job, "decoding must not rewrite the stored payload or other job fields")
}

func TestAsScraperErrorAbsenceAndWrappedIdentity(t *testing.T) {
	var typedNil *models.ScraperError
	scraperErr := models.NewScraperStatusError("fixture", 429, "retry later")
	for _, tc := range []struct {
		name  string
		input error
		want  *models.ScraperError
	}{
		{name: "no error"},
		{name: "typed nil scraper error", input: typedNil},
		{name: "unrelated error", input: errors.New("ordinary failure")},
		{name: "wrapped scraper error", input: fmt.Errorf("request: %w", scraperErr), want: scraperErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := models.AsScraperError(tc.input)
			require.Equal(t, tc.want != nil, ok)
			if tc.want == nil {
				require.Nil(t, got)
			} else {
				require.Same(t, tc.want, got)
				require.Equal(t, 429, got.StatusCode)
				require.Equal(t, models.ScraperErrorKindRateLimited, got.Kind)
				require.True(t, got.Retryable)
			}
		})
	}
}
