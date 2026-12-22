package logging

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/natefinch/lumberjack.v2"
)

type stubWriter struct{ fn func([]byte) (int, error) }

func (s stubWriter) Write(p []byte) (int, error) { return s.fn(p) }

type cleanupBarrier struct{ done chan struct{} }

func (c cleanupBarrier) Close() error { close(c.done); return nil }

type observedCleanupPanic struct{ recovered chan<- struct{} }

func (p observedCleanupPanic) String() string { p.recovered <- struct{}{}; return "cleanup panic" }

type panickingLogCloser struct{ value observedCleanupPanic }

func (c panickingLogCloser) Close() error { panic(c.value) }

func logAllLevels(l Logger, p string) {
	l.Debug(p + "-d")
	l.Debugf("%s-df", p)
	l.Info(p + "-i")
	l.Infof("%s-if", p)
	l.Warn(p + "-w")
	l.Warnf("%s-wf", p)
	l.Error(p + "-e")
	l.Errorf("%s-ef", p)
}

func isolateGlobal(t *testing.T) {
	t.Helper()
	prev, prevCur := globalInit, current
	globalInit = newLoggerInit()
	current = &globalInit.current
	t.Cleanup(func() { CloseLogger(); globalInit, current = prev, prevCur })
}

func TestLoggerInitFormatsLevelsAndWriters(t *testing.T) {
	dir := t.TempDir()
	log1, log2, log3 := filepath.Join(dir, "1.log"), filepath.Join(dir, "2.log"), filepath.Join(dir, "3.log")
	require.NoError(t, InitLogger(nil))
	require.NoError(t, InitLogger(&Config{Level: "info", Format: "text", Output: "stderr"}))
	require.Error(t, InitLogger(&Config{Level: "invalid", Format: "text", Output: "stdout"}))
	require.Error(t, InitLogger(&Config{Level: "info", Format: "invalid", Output: "stdout"}))
	require.ErrorContains(t, InitLogger(&Config{Level: "info", Format: "text", Output: " , "}), "no valid log outputs")

	require.NoError(t, InitLogger(&Config{Level: "debug", Format: "text", Output: log1}))
	defer CloseLogger()
	logAllLevels(GlobalLogger(), "g")
	logAllLevels(L(), "l")
	logAllLevels(NoOpLogger(), "n")
	b1, err := os.ReadFile(log1)
	require.NoError(t, err)
	for _, want := range []string{"g-d", "g-df", "g-i", "g-if", "g-w", "g-wf", "g-e", "g-ef", "l-d", "l-e"} {
		assert.Contains(t, string(b1), want)
	}

	w := OutputWriter()
	_, err = w.Write([]byte("line-one\n"))
	require.NoError(t, err)
	require.NoError(t, InitLogger(&Config{Level: "info", Format: "json", Output: log2}))
	WithField("job_id", 42).Info("wf1")
	WithFields(logrus.Fields{"job_id": 42, "file": "a.mp4"}).Info("wf2")
	_, err = w.Write([]byte("line-two\n\n"))
	require.NoError(t, err)
	_, err = ErrorOutputWriter().Write([]byte("panic-line\n"))
	require.NoError(t, err)
	b2, err := os.ReadFile(log2)
	require.NoError(t, err)
	for _, want := range []string{`"job_id":42`, `"msg":"wf1"`, `"msg":"wf2"`, `"msg":"line-two"`, `"msg":"panic-line"`} {
		assert.Contains(t, string(b2), want)
	}

	require.NoError(t, InitLogger(&Config{Level: "error", Format: "json", Output: log3}))
	_, _ = w.Write([]byte("filtered-info\n"))
	_, _ = ErrorOutputWriter().Write([]byte("proxy-error\n"))
	b3, err := os.ReadFile(log3)
	require.NoError(t, err)
	assert.NotContains(t, string(b3), "filtered-info")
	assert.Contains(t, string(b3), `"msg":"proxy-error"`)
}

func TestOutputHelpersAndNoStdoutLeak(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want []string
	}{
		{"stdout", nil}, {"stderr", nil}, {"", nil},
		{"stdout,/a.log,/b.log", []string{"/a.log", "/b.log"}},
		{"stdout , /x.log ", []string{"/x.log"}},
	} {
		assert.Equal(t, tc.want, GetFileOutputs(tc.in))
	}
	for _, tc := range []struct{ in, def, want string }{
		{"stdout,a.log", "tui.log", "a.log"},
		{"stdout,stderr", "tui.log", "tui.log"},
		{"", "tui.log", "tui.log"},
		{"stdout,/a.log,/b.log", "tui.log", "/a.log,/b.log"},
		{"stdout", "", ""},
	} {
		assert.Equal(t, tc.want, FileOnlyOutput(tc.in, tc.def))
	}

	r, w, err := os.Pipe()
	require.NoError(t, err)
	orig := os.Stdout
	os.Stdout = w
	initErr := InitLogger(&Config{Level: "info", Format: "text", Output: FileOnlyOutput("stdout", "")})
	_ = w.Close()
	os.Stdout = orig
	out, err := io.ReadAll(r)
	require.NoError(t, err)
	_ = r.Close()
	assert.Error(t, initErr)
	assert.Empty(t, out)
}

func TestResilientMultiWriterAndCloseGuard(t *testing.T) {
	short := stubWriter{func(p []byte) (int, error) { return len(p) - 1, nil }}
	err1, err2 := errors.New("e1"), errors.New("e2")
	fail1 := stubWriter{func([]byte) (int, error) { return 0, err1 }}
	fail2 := stubWriter{func([]byte) (int, error) { return 0, err2 }}
	var healthy bytes.Buffer

	l1, err := buildLogrusLogger(&Config{Level: "info", Format: "text"}, []io.Writer{short, &healthy})
	require.NoError(t, err)
	n, err := l1.Out.Write([]byte("hello"))
	require.True(t, err == nil && n == 5 && healthy.String() == "hello")

	l2, err := buildLogrusLogger(&Config{Level: "info", Format: "text"}, []io.Writer{short, fail2})
	require.NoError(t, err)
	n, err = l2.Out.Write([]byte("hello"))
	require.True(t, errors.Is(err, io.ErrShortWrite) && n == 0)

	l3, err := buildLogrusLogger(&Config{Level: "info", Format: "text"}, []io.Writer{fail1, fail2})
	require.NoError(t, err)
	n, err = l3.Out.Write([]byte("hello"))
	require.True(t, errors.Is(err, err1) && n == 0)

	dir := t.TempDir()
	rotPath := filepath.Join(dir, "rot.log")
	cg := &closeGuardedWriter{wc: &lumberjack.Logger{Filename: rotPath, MaxSize: 1}}
	n, err = cg.Write([]byte("hi\n"))
	require.True(t, err == nil && n == 3)
	require.NoError(t, cg.Close())
	require.NoError(t, cg.Close())
	require.NoError(t, os.Remove(rotPath))
	n, err = cg.Write([]byte("nope\n"))
	require.True(t, n == 0 && errors.Is(err, os.ErrClosed))
	_, statErr := os.Stat(rotPath)
	assert.True(t, os.IsNotExist(statErr))
}

func TestFailedReloadLazyInitAndRotationErrors(t *testing.T) {
	li := newLoggerInit()
	l := li.getLogrus()
	require.True(t, l.Level == logrus.InfoLevel && l.Out == os.Stdout && l == li.getLogrus())

	dir := t.TempDir()
	sub := filepath.Join(dir, "sub")
	require.NoError(t, os.Mkdir(sub, 0o755))
	first := filepath.Join(dir, "first.log")
	_, _, err := resolveLogWriters(&Config{Level: "info", Format: "text", Output: first + "," + sub, MaxSizeMB: 10})
	require.ErrorContains(t, err, "is a directory")
	require.NoError(t, os.Remove(first))

	for _, kind := range []string{"dir", "open", "rot-stat", "rot-create"} {
		t.Run(kind, func(t *testing.T) {
			root := t.TempDir()
			activePath, fPath, bad := filepath.Join(root, "active.log"), filepath.Join(root, "f.log"), filepath.Join(root, "bad")
			init := newLoggerInit()
			require.NoError(t, init.Init(&Config{Level: "info", Format: "text", Output: activePath}))
			active := init.getLogrus()
			t.Cleanup(func() { init.close() })
			rot, want := 0, ""
			switch kind {
			case "dir":
				require.NoError(t, os.WriteFile(bad, []byte("x"), 0o600))
				bad, want = filepath.Join(bad, "o.log"), "failed to create log directory"
			case "open":
				require.NoError(t, os.Mkdir(bad, 0o700))
				want = "failed to open log file"
			case "rot-stat":
				rot, want = 1, "failed to stat log file"
				if err := os.Symlink(bad, bad); err != nil {
					t.Skip(err)
				}
			case "rot-create":
				rot, want = 1, "failed to create log file"
				if err := os.Symlink(filepath.Join(root, "missing", "t.log"), bad); err != nil {
					t.Skip(err)
				}
			}
			require.ErrorContains(t, init.Init(&Config{Level: "info", Format: "text", Output: fPath + "," + bad, MaxSizeMB: rot}), want)
			require.Same(t, active, init.getLogrus())
			require.NoError(t, os.Remove(fPath))
		})
	}
}

func TestLifecycleCleanupPanicAndConcurrency(t *testing.T) {
	t.Run("close before init and internal close", func(t *testing.T) {
		isolateGlobal(t)
		dir := t.TempDir()
		failed, good := filepath.Join(dir, "fail.log"), filepath.Join(dir, "good.log")
		retained := L()
		require.ErrorContains(t, InitLogger(&Config{Level: "bad", Format: "json", Output: failed}), "invalid log level")
		CloseLogger()
		CloseLogger()
		require.NoError(t, os.Remove(failed))
		require.NoError(t, InitLogger(&Config{Level: "info", Format: "json", Output: good}))
		retained.Info("ok")
		CloseLogger()
		data, err := os.ReadFile(good)
		require.NoError(t, err)
		require.Contains(t, string(data), `"msg":"ok"`)
		require.NoError(t, os.Remove(good))
	})

	t.Run("internal close before init", func(t *testing.T) {
		isolateGlobal(t)
		retained := L()
		closeLogger()
		closeLogger()
		require.Nil(t, current.Load())
		p := filepath.Join(t.TempDir(), "after.log")
		require.NoError(t, InitLogger(&Config{Level: "info", Format: "json", Output: p}))
		retained.Info("after")
		closeLogger()
		data, err := os.ReadFile(p)
		require.NoError(t, err)
		require.Contains(t, string(data), `"msg":"after"`)
	})

	t.Run("cleanup continues after closed file and panic", func(t *testing.T) {
		isolateGlobal(t)
		for _, fn := range []func(){CloseLogger, closeLogger} {
			globalInit = newLoggerInit()
			current = &globalInit.current
			f, err := os.Create(filepath.Join(t.TempDir(), "c.log"))
			require.NoError(t, err)
			require.NoError(t, f.Close())
			done := make(chan struct{})
			globalInit.current.Store(&loggerState{logger: logrus.New(), closers: []io.Closer{f, cleanupBarrier{done}}})
			fn()
			<-done
			fn()
		}

		li := newLoggerInit()
		rec := make(chan struct{}, 1)
		li.current.Store(&loggerState{logger: logrus.New(), closers: []io.Closer{panickingLogCloser{observedCleanupPanic{rec}}}})
		p := filepath.Join(t.TempDir(), "rep.log")
		require.NoError(t, li.Init(&Config{Level: "info", Format: "text", Output: p}))
		defer li.close()
		select {
		case <-rec:
		case <-time.After(5 * time.Second):
			t.Fatal("cleanup panic not recovered")
		}
		li.getLogrus().Info("usable")
		b, err := os.ReadFile(p)
		require.NoError(t, err)
		require.Contains(t, string(b), "usable")
	})

	t.Run("concurrent reload write and close", func(t *testing.T) {
		dir := t.TempDir()
		li := newLoggerInit()
		t.Cleanup(li.close)
		require.NoError(t, li.Init(&Config{Level: "info", Format: "text", Output: filepath.Join(dir, "a.log"), MaxSizeMB: 1}))
		var wg sync.WaitGroup
		wg.Add(3)
		go func() {
			defer wg.Done()
			for range 50 {
				li.L().Info("w")
			}
		}()
		go func() {
			defer wg.Done()
			for i := range 20 {
				name := "a.log"
				if i%2 == 1 {
					name = "b.log"
				}
				_ = li.Init(&Config{Level: "info", Format: "text", Output: filepath.Join(dir, name), MaxSizeMB: 1})
			}
		}()
		go func() {
			defer wg.Done()
			for range 10 {
				li.close()
			}
		}()
		wg.Wait()
	})
}
