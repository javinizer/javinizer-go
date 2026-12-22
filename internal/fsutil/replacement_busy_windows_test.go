//go:build windows

package fsutil

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/windows"
)

func TestWindowsProcessNativeSelfEvidence(t *testing.T) {
	pid := os.Getpid()
	require.Equal(t, replacementPIDAlive, replacementProbePIDAliveAwarePlatform(pid))
	start := replacementProcessStartTimePlatform(pid)
	require.NotNil(t, start)
	require.Positive(t, start.UnixNano())
}

func windowsProcessContractOps(t *testing.T, pid int, creation windows.Filetime, openErr, timesErr, closeErr error) (replacementWindowsProcessOps, *[]string) {
	t.Helper()
	const handle = windows.Handle(123)
	var calls []string
	return replacementWindowsProcessOps{
		openProcess: func(gotPID int) (windows.Handle, error) {
			calls = append(calls, "open")
			require.Equal(t, pid, gotPID)
			if openErr != nil {
				return 0, openErr
			}
			return handle, nil
		},
		getProcessTimes: func(got windows.Handle, created, exit, kernel, user *windows.Filetime) error {
			calls = append(calls, "times")
			require.Equal(t, handle, got)
			require.NotNil(t, created)
			require.NotNil(t, exit)
			require.NotNil(t, kernel)
			require.NotNil(t, user)
			if timesErr != nil {
				return timesErr
			}
			*created = creation
			return nil
		},
		closeHandle: func(got windows.Handle) error {
			calls = append(calls, "close")
			require.Equal(t, handle, got)
			return closeErr
		},
	}, &calls
}

func TestWindowsProcessStartTimeLocalAdapterContract(t *testing.T) {
	validNanos := time.Date(2024, 5, 6, 7, 8, 9, 123456700, time.UTC).UnixNano()
	closeFail := errors.New("simulated close failure")
	for _, tc := range []struct {
		name                        string
		pid                         int
		nanos                       int64
		openErr, timesErr, closeErr error
		wantNanos                   int64
		wantCalls                   []string
	}{
		{"zero PID", 0, 0, nil, nil, nil, 0, nil},
		{"negative PID", -1, 0, nil, nil, nil, 0, nil},
		{"open denied", 42, 0, windows.ERROR_ACCESS_DENIED, nil, nil, 0, []string{"open"}},
		{"query denied", 42, 0, nil, windows.ERROR_ACCESS_DENIED, nil, 0, []string{"open", "times", "close"}},
		{"query and close fail", 42, 0, nil, windows.ERROR_ACCESS_DENIED, closeFail, 0, []string{"open", "times", "close"}},
		{"valid creation", 42, validNanos, nil, nil, nil, validNanos, []string{"open", "times", "close"}},
		{"close failure preserves evidence", 42, validNanos, nil, nil, closeFail, validNanos, []string{"open", "times", "close"}},
		{"Unix epoch is not evidence", 42, 0, nil, nil, nil, 0, []string{"open", "times", "close"}},
		{"before Unix epoch is not evidence", 42, -100, nil, nil, nil, 0, []string{"open", "times", "close"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ops, calls := windowsProcessContractOps(t, tc.pid, windows.NsecToFiletime(tc.nanos), tc.openErr, tc.timesErr, tc.closeErr)
			got := replacementProcessStartTimeWithOps(tc.pid, ops)
			if tc.wantNanos == 0 {
				require.Nil(t, got)
			} else {
				require.NotNil(t, got)
				require.True(t, got.Equal(time.Unix(0, tc.wantNanos)))
			}
			require.Equal(t, tc.wantCalls, *calls)
		})
	}
}

func TestWindowsProcessLivenessLocalAdapterContract(t *testing.T) {
	for _, tc := range []struct {
		name              string
		pid               int
		openErr, closeErr error
		want              replacementPIDLiveness
		wantCalls         []string
	}{
		{"zero PID", 0, nil, nil, replacementPIDDead, nil},
		{"negative PID", -1, nil, nil, replacementPIDDead, nil},
		{"open proves alive", 42, nil, nil, replacementPIDAlive, []string{"open", "close"}},
		{"close failure retains liveness", 42, nil, errors.New("simulated close failure"), replacementPIDAlive, []string{"open", "close"}},
		{"invalid PID is dead", 42, windows.ERROR_INVALID_PARAMETER, nil, replacementPIDDead, []string{"open"}},
		{"wrapped invalid PID is dead", 42, fmt.Errorf("open: %w", windows.ERROR_INVALID_PARAMETER), nil, replacementPIDDead, []string{"open"}},
		{"access denied is undecidable", 42, windows.ERROR_ACCESS_DENIED, nil, replacementPIDUnprobeable, []string{"open"}},
		{"wrapped access denied is undecidable", 42, fmt.Errorf("open: %w", windows.ERROR_ACCESS_DENIED), nil, replacementPIDUnprobeable, []string{"open"}},
		{"other failure is undecidable", 42, errors.New("simulated open failure"), nil, replacementPIDUnprobeable, []string{"open"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ops, calls := windowsProcessContractOps(t, tc.pid, windows.Filetime{}, tc.openErr, nil, tc.closeErr)
			require.Equal(t, tc.want, replacementProbePIDAliveAwareWithOps(tc.pid, ops))
			require.Equal(t, tc.wantCalls, *calls)
		})
	}
}

func TestReplacementBusyReleaseSharingClassification(t *testing.T) {
	for _, tc := range []struct {
		name    string
		err     error
		allowed bool
	}{
		{"native", windows.ERROR_SHARING_VIOLATION, true},
		{"wrapped", fmt.Errorf("take-aside: %w", windows.ERROR_SHARING_VIOLATION), true},
		{"nil", nil, false},
		{"access_denied", windows.ERROR_ACCESS_DENIED, false},
		{"lookalike", errors.New(windows.ERROR_SHARING_VIOLATION.Error()), false},
		{"foreign_precedence", errors.Join(windows.ERROR_SHARING_VIOLATION, ErrTakeAsideForeign), false},
		{"vanished_precedence", errors.Join(windows.ERROR_SHARING_VIOLATION, ErrTakeAsideVanished), false},
		{"restore_failed_precedence", errors.Join(windows.ERROR_SHARING_VIOLATION, ErrTakeAsideRestoreFailed), false},
	} {
		t.Run(tc.name, func(t *testing.T) { require.Equal(t, tc.allowed, replacementBusyCanMarkReleased(tc.err)) })
	}
}

type busyReleaseFailureFS struct {
	afero.Fs
	marker string
	fault  *releaseStatusFile
}

func (fs *busyReleaseFailureFS) OpenFile(path string, flag int, mode os.FileMode) (afero.File, error) {
	h, err := fs.Fs.OpenFile(path, flag, mode)
	if err != nil || path != fs.marker || flag != os.O_RDWR || fs.fault == nil {
		return h, err
	}
	fs.fault.File = h
	return fs.fault, nil
}

func TestReplacementBusyReleaseReportsStatusFailureAndRetainsRetry(t *testing.T) {
	for _, tc := range []struct {
		name    string
		visible bool
	}{{"write-refused", false}, {"visible-sync-failure", true}} {
		t.Run(tc.name, func(t *testing.T) {
			dest := filepath.Join(t.TempDir(), "poster.jpg")
			fs := &busyReleaseFailureFS{Fs: afero.NewOsFs(), marker: ReplacementBusyPath(dest)}
			release, token, err := AcquireReplacementBusyEx(fs, dest)
			require.NoError(t, err)
			t.Cleanup(release)
			reader, err := os.Open(fs.marker)
			require.NoError(t, err)
			t.Cleanup(func() { _ = reader.Close() })
			require.ErrorIs(t, os.Rename(fs.marker, fs.marker+".moved"), windows.ERROR_SHARING_VIOLATION)
			fault := errors.New("release status persistence failed")
			status := &releaseStatusFile{writeErr: fault}
			if tc.visible {
				status = &releaseStatusFile{writeN: 1, syncErr: fault}
			}
			fs.fault = status
			var logs bytes.Buffer
			t.Cleanup(logging.SetOutput(&logs))
			release()
			require.Equal(t, 1, status.writes)
			require.Equal(t, 1, status.closes)
			require.Contains(t, logs.String(), fmt.Sprintf("release status (visible=%t)", tc.visible))
			require.Contains(t, logs.String(), fault.Error())
			data, err := os.ReadFile(fs.marker)
			require.NoError(t, err)
			if tc.visible {
				require.Equal(t, token[:len(token)-1]+"1", string(data))
				require.Equal(t, 1, status.syncs)
			} else {
				require.Equal(t, token, string(data))
				require.Zero(t, status.syncs)
				_, _, err = AcquireReplacementBusyEx(fs.Fs, dest)
				require.ErrorIs(t, err, ErrReplacementBusy)
				fs.fault = nil
				release()
				data, err = os.ReadFile(fs.marker)
				require.NoError(t, err)
				require.Equal(t, token[:len(token)-1]+"1", string(data))
			}
			fs.fault = nil
			require.NoError(t, reader.Close())
			succRel, succTok, err := AcquireReplacementBusyEx(fs.Fs, dest)
			require.NoError(t, err)
			t.Cleanup(succRel)
			release()
			data, err = os.ReadFile(fs.marker)
			require.NoError(t, err)
			require.Equal(t, succTok, string(data))
			succRel()
			require.NoFileExists(t, fs.marker)
		})
	}
}
