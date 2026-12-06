package logging

import (
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/natefinch/lumberjack.v2"
)

func TestResolveLogWriters_RejectsDirectoryWithRotation(t *testing.T) {
	dir := t.TempDir()
	logDir := filepath.Join(dir, "subdir")
	require.NoError(t, os.Mkdir(logDir, 0o755))

	firstPath := filepath.Join(dir, "first.log")
	_, _, err := resolveLogWriters(&Config{
		Level:     "info",
		Format:    "text",
		Output:    firstPath + "," + logDir,
		MaxSizeMB: 10,
	})
	require.ErrorContains(t, err, "is a directory")
	require.NoError(t, os.Remove(firstPath))
}

func TestCloseGuardedWriter_BlocksPostCloseLumberjackReopen(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "rotating.log")
	lj := &lumberjack.Logger{
		Filename: logPath,
		MaxSize:  1,
	}
	w := &closeGuardedWriter{wc: lj}

	n, err := w.Write([]byte("before close\n"))
	require.NoError(t, err)
	assert.Equal(t, len("before close\n"), n)

	require.NoError(t, w.Close())
	require.NoError(t, w.Close())

	require.NoError(t, os.Remove(logPath))

	n, err = w.Write([]byte("after close\n"))
	assert.Zero(t, n)
	assert.ErrorIs(t, err, os.ErrClosed)
	_, statErr := os.Stat(logPath)
	assert.True(t, os.IsNotExist(statErr), "Write after Close must not reopen lumberjack file")
}

func TestLoggerInit_ConcurrentLazyInitAndConfiguredInit(t *testing.T) {
	for range 25 {
		dir := t.TempDir()
		logPath := filepath.Join(dir, "configured.log")
		li := newLoggerInit()

		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)

		go func() {
			defer wg.Done()
			<-start
			_ = li.getLogrus()
		}()

		go func() {
			defer wg.Done()
			<-start
			require.NoError(t, li.Init(&Config{
				Level:     "info",
				Format:    "text",
				Output:    logPath,
				MaxSizeMB: 1,
			}))
		}()

		close(start)
		wg.Wait()

		logger := li.getLogrus()
		require.NotSame(t, os.Stdout, logger.Out, "lazy init must never overwrite configured file logger")
		logger.Info("marker-after-race")
		li.close()

		data, err := os.ReadFile(logPath)
		require.NoError(t, err)
		assert.Contains(t, string(data), "marker-after-race")
	}
}

func TestLoggerInit_ConcurrentReloadWriteAndClose(t *testing.T) {
	dir := t.TempDir()
	li := newLoggerInit()
	t.Cleanup(func() { li.close() })

	require.NoError(t, li.Init(&Config{
		Level:     "info",
		Format:    "text",
		Output:    filepath.Join(dir, "a.log"),
		MaxSizeMB: 1,
	}))

	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for range 50 {
			li.L().Info("concurrent write")
		}
	}()
	go func() {
		defer wg.Done()
		for i := range 20 {
			name := "a.log"
			if i%2 == 1 {
				name = "b.log"
			}
			_ = li.Init(&Config{
				Level:     "info",
				Format:    "text",
				Output:    filepath.Join(dir, name),
				MaxSizeMB: 1,
			})
		}
	}()
	go func() {
		defer wg.Done()
		for range 10 {
			li.close()
		}
	}()
	wg.Wait()
}
