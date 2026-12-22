//go:build darwin || linux

package fsutil_test

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/history"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
)

const primaryUndoOwnerDestination = "JAVINIZER_TEST_PRIMARY_UNDO_OWNER_DESTINATION"

func TestPrimaryUndoLiveReplacementOwnerHelper(t *testing.T) {
	dest := os.Getenv(primaryUndoOwnerDestination)
	if dest == "" {
		return
	}
	release, token, err := fsutil.AcquireReplacementBusyEx(afero.NewOsFs(), dest)
	require.NoError(t, err)
	defer release()
	_, err = fmt.Fprintln(os.Stdout, token)
	require.NoError(t, err)
	_, err = io.Copy(io.Discard, os.Stdin)
	require.NoError(t, err)
}

func TestPrimaryUndoLiveReplacementOwnerPreservesPendingRestore(t *testing.T) {
	for _, age := range []time.Duration{0, time.Hour} {
		t.Run(age.String(), func(t *testing.T) {
			if age > 0 && runtime.GOOS != "darwin" {
				t.Skip("Darwin lacks process-start evidence; Linux recognizes aged token as PID reuse")
			}
			root := t.TempDir()
			src := filepath.Join(root, "incoming", "ABC-123.mp4")
			dst := filepath.Join(root, "library", "ABC-123.mp4")
			bk := dst + ".dlbak.0123456789abcdef"
			require.NoError(t, os.MkdirAll(filepath.Dir(src), 0o755))
			require.NoError(t, os.MkdirAll(filepath.Dir(dst), 0o755))
			require.NoError(t, os.WriteFile(src, []byte("unmoved primary video"), 0o600))
			require.NoError(t, os.WriteFile(bk, []byte("previous library video"), 0o600))

			db, err := database.New(&database.Config{Type: "sqlite", DSN: filepath.Join(root, "history.sqlite"), LogLevel: "silent"})
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, db.Close()) })
			require.NoError(t, db.AutoMigrate(&models.BatchFileOperation{}, &models.Job{}))
			repo := database.NewBatchFileOperationRepository(db)
			job := models.Job{ID: "live-primary-replacement", Status: models.JobStatusFailed, TotalFiles: 1, Failed: 1}
			require.NoError(t, db.Create(&job).Error)
			op := &models.BatchFileOperation{
				BatchJobID: job.ID, MovieID: "ABC-123",
				OriginalPath: src, OperationType: models.OperationTypeMove,
				RevertStatus: models.RevertStatusApplied,
				GeneratedFiles: models.MarshalLedgerJSON(models.GeneratedFilesJSON{
					MoveBack:     []models.FileMove{{OriginalPath: src, NewPath: dst}},
					Replacements: []models.ReplacementEntry{{Destination: dst, Backup: bk, DestSeq: 1}},
				}),
			}
			require.NoError(t, repo.Create(t.Context(), op))
			origLedger, err := models.ParseGeneratedFiles(op.GeneratedFiles)
			require.NoError(t, err)

			childCtx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			t.Cleanup(cancel)
			child := exec.CommandContext(childCtx, os.Args[0], "-test.run=^TestPrimaryUndoLiveReplacementOwnerHelper$")
			child.Env = append(os.Environ(), primaryUndoOwnerDestination+"="+dst)
			var stderr bytes.Buffer
			child.Stderr = &stderr
			stdin, err := child.StdinPipe()
			require.NoError(t, err)
			stdout, err := child.StdoutPipe()
			require.NoError(t, err)
			require.NoError(t, child.Start())
			waited := false
			t.Cleanup(func() {
				if !waited {
					_ = stdin.Close()
					_ = child.Process.Kill()
					_ = child.Wait()
					if stderr.Len() > 0 {
						t.Logf("replacement owner stderr: %s", stderr.String())
					}
				}
			})
			token, err := bufio.NewReader(stdout).ReadString('\n')
			require.NoError(t, err)
			token = strings.TrimSpace(token)
			require.Contains(t, token, fmt.Sprintf("pid=%d,", child.Process.Pid))
			marker := fsutil.ReplacementBusyPath(dst)
			if age > 0 {
				token = fmt.Sprintf("pid=%d,time=%d", child.Process.Pid, time.Now().Add(-age).UnixNano())
				require.NoError(t, os.WriteFile(marker, []byte(token), 0o600))
			}
			require.NoError(t, child.Process.Signal(syscall.Signal(0)))
			markerBefore, err := os.Stat(marker)
			require.NoError(t, err)

			res, err := history.NewReverter(afero.NewOsFs(), repo).RevertBatch(t.Context(), op.BatchJobID)
			require.NoError(t, err)
			require.Equal(t, 1, res.Failed)
			require.Len(t, res.Outcomes, 1)
			require.Contains(t, res.Outcomes[0].Error, fsutil.ErrReplacementBusy.Error())
			require.NoFileExists(t, dst)
			for p, want := range map[string]string{src: "unmoved primary video", bk: "previous library video", marker: token} {
				data, re := os.ReadFile(p)
				require.NoError(t, re)
				require.Equal(t, want, string(data))
			}
			markerAfter, err := os.Stat(marker)
			require.NoError(t, err)
			require.True(t, os.SameFile(markerBefore, markerAfter))
			stored, err := repo.FindByID(t.Context(), op.ID)
			require.NoError(t, err)
			require.Equal(t, models.RevertStatusApplied, stored.RevertStatus)
			ledger, err := models.ParseGeneratedFiles(stored.GeneratedFiles)
			require.NoError(t, err)
			require.True(t, ledger.UndoStarted)
			require.Equal(t, origLedger.MoveBack, ledger.MoveBack)
			require.Equal(t, origLedger.Replacements, ledger.Replacements)
			var storedJob models.Job
			require.NoError(t, db.First(&storedJob, "id = ?", job.ID).Error)
			require.Equal(t, job.Status, storedJob.Status)
			require.Equal(t, job.PruneVersion, storedJob.PruneVersion)
			require.Equal(t, job.EnvelopeGeneration, storedJob.EnvelopeGeneration)
			require.Nil(t, storedJob.RevertedAt)
			require.NoError(t, child.Process.Signal(syscall.Signal(0)))

			require.NoError(t, stdin.Close())
			err = child.Wait()
			waited = true
			require.NoError(t, err, "replacement owner stderr: %s", stderr.String())

			release, succTok, err := fsutil.AcquireReplacementBusyEx(afero.NewOsFs(), dst)
			require.NoError(t, err)
			t.Cleanup(release)
			require.NotEqual(t, token, succTok)
			release()
			require.NoFileExists(t, marker)
			require.NoFileExists(t, dst)
			for p, want := range map[string]string{src: "unmoved primary video", bk: "previous library video"} {
				data, re := os.ReadFile(p)
				require.NoError(t, re)
				require.Equal(t, want, string(data))
			}
			retained, err := repo.FindByID(t.Context(), op.ID)
			require.NoError(t, err)
			require.Equal(t, models.RevertStatusApplied, retained.RevertStatus)
			require.Equal(t, stored.GeneratedFiles, retained.GeneratedFiles)
		})
	}
}
