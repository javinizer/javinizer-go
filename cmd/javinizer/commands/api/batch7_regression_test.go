package api

import (
	"net"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/config"
)

func TestAPIRun_NilCommandContextAndBindError(t *testing.T) {
	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "config.yaml")
	cfg := config.DefaultConfig(nil, nil)
	cfg.Database.DSN = ":memory:"
	cfg.System.TempDir = tmpDir
	cfg.System.VersionCheckEnabled = false

	blocker, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = blocker.Close() }()
	port := blocker.Addr().(*net.TCPAddr).Port
	cfg.Server.Host = "127.0.0.1"
	cfg.Server.Port = port
	require.NoError(t, config.Save(cfg, cfgPath))

	cmd := &cobra.Command{Use: "web"}
	err = run(cmd, cfgPath, "127.0.0.1", port)
	require.Error(t, err)
}
