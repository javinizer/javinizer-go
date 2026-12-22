package upgrade_test

import (
	"bytes"
	"context"
	"errors"
	"testing"

	upgradecmd "github.com/javinizer/javinizer-go/cmd/javinizer/commands/upgrade"
	"github.com/javinizer/javinizer-go/internal/update"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUpgradeCommand(t *testing.T) {
	for _, tc := range []struct {
		name, wantLog string
		result        *update.UpgradeResult
		runErr        error
		wantErr       bool
	}{
		{"success", "", &update.UpgradeResult{Upgraded: true, LatestVersion: "v1.0.0"}, nil, false},
		{"error prints to stderr", "Upgrade failed: network down", &update.UpgradeResult{}, errors.New("network down"), true},
		{"handoff is not an error", "Upgrade failed", &update.UpgradeResult{Handoff: true}, errors.New("would clobber brew"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			restore := upgradecmd.SetRunUpgrade(func(context.Context, update.UpgradeOptions) (*update.UpgradeResult, error) {
				called = true
				return tc.result, tc.runErr
			})
			defer upgradecmd.SetRunUpgrade(restore)
			var stdout, stderr bytes.Buffer
			cmd := upgradecmd.NewCommand()
			cmd.SetOut(&stdout)
			cmd.SetErr(&stderr)
			cmd.SetArgs(nil)
			err := cmd.Execute()
			assert.True(t, called && (err != nil) == tc.wantErr)
			if tc.wantLog != "" {
				assert.Contains(t, stderr.String(), tc.wantLog)
			}
			require.Equal(t, tc.wantErr, err != nil)
		})
	}
}
