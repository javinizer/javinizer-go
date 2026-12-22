package batch

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestMain(m *testing.M) {
	gin.SetMode(gin.TestMode)
	os.Exit(runBatchTests(m))
}

func runBatchTests(m *testing.M) (code int) {
	orig, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	dir, err := os.MkdirTemp("", "javinizer-batch-tests-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			fmt.Fprintln(os.Stderr, err)
			code = 1
		}
	}()
	if err := os.Chdir(dir); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer func() {
		if err := os.Chdir(orig); err != nil {
			fmt.Fprintln(os.Stderr, err)
			code = 1
		}
	}()
	return m.Run()
}

func TestBatchWorkingDirectoryIsolation(t *testing.T) {
	const receiptEnv = "JAVINIZER_BATCH_TEST_WORKDIR_RECEIPT"
	if receipt := os.Getenv(receiptEnv); receipt != "" {
		_, err := os.Stat("stale-fixture")
		require.True(t, os.IsNotExist(err), "inherited stale fixture: %v", err)
		cwd, err := os.Getwd()
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(receipt, []byte(cwd), 0o600))
		require.NoError(t, os.MkdirAll("data/temp/posters/leaked-job", 0o755))
		return
	}
	parent := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(parent, "stale-fixture"), []byte("preserve"), 0o600))
	receipt := filepath.Join(parent, "receipt")
	bin, err := os.Executable()
	require.NoError(t, err)
	cmd := exec.Command(bin, "-test.run=^TestBatchWorkingDirectoryIsolation$")
	cmd.Dir = parent
	cmd.Env = append(os.Environ(), receiptEnv+"="+receipt)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)
	cwd, err := os.ReadFile(receipt)
	require.NoError(t, err)
	_, err = os.Stat(string(cwd))
	require.True(t, os.IsNotExist(err), "workdir not cleaned: %s: %v", cwd, err)
	data, err := os.ReadFile(filepath.Join(parent, "stale-fixture"))
	require.NoError(t, err)
	require.Equal(t, "preserve", string(data))
}
