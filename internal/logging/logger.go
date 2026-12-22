package logging

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/sirupsen/logrus"
	"gopkg.in/natefinch/lumberjack.v2"
)

type loggerState struct {
	logger  *logrus.Logger
	closers []io.Closer
}

var globalInit = newLoggerInit()

//nolint:unused // used by same-package tests
var current = &globalInit.current

// Config represents logging configuration
type Config struct {
	Level      string `yaml:"level"`
	Format     string `yaml:"format"`
	Output     string `yaml:"output"`
	MaxSizeMB  int    `yaml:"max_size_mb"`
	MaxBackups int    `yaml:"max_backups"`
	MaxAgeDays int    `yaml:"max_age_days"`
	Compress   bool   `yaml:"compress"`
}

type loggerInit struct {
	mu      sync.Mutex
	current atomic.Value
}

type closeGuardedWriter struct {
	mu     sync.RWMutex
	closed bool
	wc     io.WriteCloser
}

func (w *closeGuardedWriter) Write(p []byte) (int, error) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	if w.closed {
		return 0, os.ErrClosed
	}
	return w.wc.Write(p)
}

func (w *closeGuardedWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	w.closed = true
	return w.wc.Close()
}

func newLoggerInit() *loggerInit {
	li := &loggerInit{}
	return li
}

func resolveLogWriters(cfg *Config) ([]io.Writer, []io.Closer, error) {
	outputs := strings.Split(cfg.Output, ",")
	var writers []io.Writer
	var closers []io.Closer
	ready := false
	defer func() {
		if !ready {
			for _, c := range closers {
				_ = c.Close()
			}
		}
	}()

	for _, output := range outputs {
		output = strings.TrimSpace(output)
		if output == "" {
			continue
		}

		switch output {
		case "stdout":
			writers = append(writers, os.Stdout)
		case "stderr":
			writers = append(writers, os.Stderr)
		default:
			dir := filepath.Dir(output)
			if err := os.MkdirAll(dir, config.DirPerm); err != nil {
				return nil, nil, fmt.Errorf("failed to create log directory %q: %w", dir, err)
			}

			if cfg.MaxSizeMB > 0 {
				if info, err := os.Stat(output); err != nil {
					if !os.IsNotExist(err) {
						return nil, nil, fmt.Errorf("failed to stat log file %q: %w", output, err)
					}
					file, err := os.OpenFile(output, os.O_CREATE|os.O_WRONLY, config.FilePerm)
					if err != nil {
						return nil, nil, fmt.Errorf("failed to create log file %q: %w", output, err)
					}
					_ = file.Close()
				} else if info.IsDir() {
					return nil, nil, fmt.Errorf("log output %q is a directory", output)
				}

				lj := &lumberjack.Logger{
					Filename:   output,
					MaxSize:    cfg.MaxSizeMB,
					MaxBackups: cfg.MaxBackups,
					MaxAge:     cfg.MaxAgeDays,
					Compress:   cfg.Compress,
				}
				guarded := &closeGuardedWriter{wc: lj}
				writers = append(writers, guarded)
				closers = append(closers, guarded)
			} else {
				file, err := os.OpenFile(output, os.O_CREATE|os.O_WRONLY|os.O_APPEND, config.FilePerm)
				if err != nil {
					return nil, nil, fmt.Errorf("failed to open log file %q: %w", output, err)
				}
				guarded := &closeGuardedWriter{wc: file}
				writers = append(writers, guarded)
				closers = append(closers, guarded)
			}
		}
	}

	if len(writers) == 0 {
		return nil, nil, fmt.Errorf("no valid log outputs configured in %q (expected stdout, stderr, or a file path)", cfg.Output)
	}

	ready = true
	return writers, closers, nil
}

type resilientMultiWriter struct {
	mu      sync.Mutex
	writers []io.Writer
}

func (w *resilientMultiWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	wroteAny := false
	var firstErr error
	for _, writer := range w.writers {
		n, err := writer.Write(p)
		if err == nil && n != len(p) {
			err = io.ErrShortWrite
		}
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		wroteAny = true
	}
	if wroteAny || firstErr == nil {
		return len(p), nil
	}
	return 0, firstErr
}

func buildLogrusLogger(cfg *Config, writers []io.Writer) (*logrus.Logger, error) {
	logger := logrus.New()

	level, err := logrus.ParseLevel(cfg.Level)
	if err != nil {
		return nil, fmt.Errorf("invalid log level %q: %w", cfg.Level, err)
	}
	logger.SetLevel(level)

	switch strings.ToLower(cfg.Format) {
	case "json":
		logger.SetFormatter(&logrus.JSONFormatter{
			TimestampFormat: "2006-01-02 15:04:05",
		})
	case "text", "":
		logger.SetFormatter(&logrus.TextFormatter{
			FullTimestamp:   true,
			TimestampFormat: "2006-01-02 15:04:05",
		})
	default:
		return nil, fmt.Errorf("invalid log format %q (must be 'text' or 'json')", cfg.Format)
	}

	if len(writers) == 1 {
		logger.SetOutput(writers[0])
	} else {
		logger.SetOutput(&resilientMultiWriter{writers: writers})
	}

	return logger, nil
}

func closeLoggerClosers(state *loggerState, errFormat string) {
	for _, c := range state.closers {
		func(closer io.Closer) {
			defer func() {
				if r := recover(); r != nil {
					_, _ = fmt.Fprintf(os.Stderr, "Logger closer panicked: %v\n", r)
				}
			}()
			if err := closer.Close(); err != nil {
				_, _ = fmt.Fprintf(os.Stderr, errFormat, err)
			}
		}(c)
	}
}

func (li *loggerInit) Init(cfg *Config) error {
	li.mu.Lock()
	defer li.mu.Unlock()
	return li.initLocked(cfg)
}

func (li *loggerInit) initLocked(cfg *Config) error {
	if cfg == nil {
		cfg = &Config{
			Level:  "info",
			Format: "text",
			Output: "stdout",
		}
	}

	writers, closers, err := resolveLogWriters(cfg)
	if err != nil {
		return err
	}

	logger, err := buildLogrusLogger(cfg, writers)
	if err != nil {
		for _, c := range closers {
			_ = c.Close()
		}
		return err
	}

	newState := &loggerState{
		logger:  logger,
		closers: closers,
	}

	prevValue := li.current.Swap(newState)

	if prevValue != nil {
		prevState, ok := prevValue.(*loggerState)
		if ok && prevState != nil {
			closeLoggerClosers(prevState, "Warning: failed to close old log file: %v\n")
		}
	}

	return nil
}

// InitLogger initializes or reloads the global logger based on configuration.
func InitLogger(cfg *Config) error {
	return globalInit.Init(cfg)
}

func (li *loggerInit) close() {
	li.mu.Lock()
	defer li.mu.Unlock()

	prevValue := li.current.Swap((*loggerState)(nil))
	if prevValue == nil {
		return
	}
	prevState, ok := prevValue.(*loggerState)
	if !ok || prevState == nil {
		return
	}
	closeLoggerClosers(prevState, "Warning: failed to close log file during shutdown: %v\n")
}

// CloseLogger synchronously closes the current logger's file handles and resets the global logger state to nil.
func CloseLogger() {
	globalInit.close()
}

// L returns the current Logger instance from the package-level singleton.
func L() Logger {
	return globalInit.L()
}

func getLogger() *logrus.Logger {
	return globalInit.getLogrus()
}

func (li *loggerInit) L() Logger {
	return &logrusLoggerAdapter{init: li}
}

func (li *loggerInit) getLogrus() *logrus.Logger {
	v := li.current.Load()
	if v == nil {
		li.mu.Lock()
		v = li.current.Load()
		if v == nil {
			_ = li.initLocked(nil)
			v = li.current.Load()
		}
		li.mu.Unlock()
	}

	state, ok := v.(*loggerState)
	if !ok || state == nil {
		return logrus.StandardLogger()
	}

	return state.logger
}

type logrusLoggerAdapter struct {
	init *loggerInit
}

func (a *logrusLoggerAdapter) logger() *logrus.Logger { return a.init.getLogrus() }

func (a *logrusLoggerAdapter) Debug(args ...any)                 { a.logger().Debug(args...) }
func (a *logrusLoggerAdapter) Debugf(format string, args ...any) { a.logger().Debugf(format, args...) }
func (a *logrusLoggerAdapter) Info(args ...any)                  { a.logger().Info(args...) }
func (a *logrusLoggerAdapter) Infof(format string, args ...any)  { a.logger().Infof(format, args...) }
func (a *logrusLoggerAdapter) Warn(args ...any)                  { a.logger().Warn(args...) }
func (a *logrusLoggerAdapter) Warnf(format string, args ...any)  { a.logger().Warnf(format, args...) }
func (a *logrusLoggerAdapter) Error(args ...any)                 { a.logger().Error(args...) }
func (a *logrusLoggerAdapter) Errorf(format string, args ...any) { a.logger().Errorf(format, args...) }

//nolint:unused // used by same-package tests
func closeLogger() {
	if globalInit.current.Load() == nil {
		return
	}
	CloseLogger()
}

// Debug logs a debug message
func Debug(args ...any) {
	getLogger().Debug(args...)
}

// Debugf logs a formatted debug message
func Debugf(format string, args ...any) {
	getLogger().Debugf(format, args...)
}

// Info logs an info message
func Info(args ...any) {
	getLogger().Info(args...)
}

// Infof logs a formatted info message
func Infof(format string, args ...any) {
	getLogger().Infof(format, args...)
}

// Warn logs a warning message
func Warn(args ...any) {
	getLogger().Warn(args...)
}

// Warnf logs a formatted warning message
func Warnf(format string, args ...any) {
	getLogger().Warnf(format, args...)
}

// Error logs an error message
func Error(args ...any) {
	getLogger().Error(args...)
}

// Errorf logs a formatted error message
func Errorf(format string, args ...any) {
	getLogger().Errorf(format, args...)
}

// WithField returns a logrus.Entry with a single structured field.
func WithField(key string, value any) *logrus.Entry {
	return getLogger().WithField(key, value)
}

// WithFields returns a logrus.Entry with multiple structured fields.
func WithFields(fields logrus.Fields) *logrus.Entry {
	return getLogger().WithFields(fields)
}

// FileOnlyOutput returns the comma-separated file targets from output, stripping stdout/stderr.
func FileOnlyOutput(output, defaultPath string) string {
	files := GetFileOutputs(output)
	if len(files) == 0 {
		return defaultPath
	}
	return strings.Join(files, ",")
}

// Logger is the seam interface for structured logging.
type Logger interface {
	Debug(args ...any)
	Debugf(format string, args ...any)
	Info(args ...any)
	Infof(format string, args ...any)
	Warn(args ...any)
	Warnf(format string, args ...any)
	Error(args ...any)
	Errorf(format string, args ...any)
}

type globalLogger struct{}

// GlobalLogger returns a Logger that delegates to the package-level logging functions (Debug, Info, Warn, Error, etc.).
func GlobalLogger() Logger {
	return &globalLogger{}
}

func (g *globalLogger) Debug(args ...any) { Debug(args...) }
func (g *globalLogger) Debugf(format string, args ...any) {
	Debugf(format, args...)
}
func (g *globalLogger) Info(args ...any) { Info(args...) }
func (g *globalLogger) Infof(format string, args ...any) {
	Infof(format, args...)
}
func (g *globalLogger) Warn(args ...any) { Warn(args...) }
func (g *globalLogger) Warnf(format string, args ...any) {
	Warnf(format, args...)
}
func (g *globalLogger) Error(args ...any) { Error(args...) }
func (g *globalLogger) Errorf(format string, args ...any) {
	Errorf(format, args...)
}

// NoOpLogger returns a Logger that discards all output.
func NoOpLogger() Logger {
	return &noOpLogger{}
}

type noOpLogger struct{}

func (n *noOpLogger) Debug(_ ...any)            {}
func (n *noOpLogger) Debugf(_ string, _ ...any) {}
func (n *noOpLogger) Info(_ ...any)             {}
func (n *noOpLogger) Infof(_ string, _ ...any)  {}
func (n *noOpLogger) Warn(_ ...any)             {}
func (n *noOpLogger) Warnf(_ string, _ ...any)  {}
func (n *noOpLogger) Error(_ ...any)            {}
func (n *noOpLogger) Errorf(_ string, _ ...any) {}

type formattedLogWriter struct {
	init  *loggerInit
	isErr bool
}

func (w *formattedLogWriter) Write(p []byte) (int, error) {
	logger := w.init.getLogrus()
	for _, rawLine := range strings.Split(string(p), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		if w.isErr {
			logger.Error(line)
		} else {
			logger.Info(line)
		}
	}
	return len(p), nil
}

// OutputWriter returns an io.Writer that routes written lines through the active logger's configured formatter and follows InitLogger reloads.
func OutputWriter() io.Writer {
	return &formattedLogWriter{init: globalInit}
}

// ErrorOutputWriter returns an io.Writer that routes written lines at error level through the active logger's configured formatter and follows reloads.
func ErrorOutputWriter() io.Writer {
	return &formattedLogWriter{init: globalInit, isErr: true}
}

// SetOutput swaps the global logger's output writer and returns a restoration function.
func SetOutput(w io.Writer) func() {
	l := getLogger()
	prev := l.Out
	l.SetOutput(w)
	return func() { l.SetOutput(prev) }
}

// GetFileOutputs extracts file paths from a comma-separated output string.
func GetFileOutputs(output string) []string {
	outputs := strings.Split(output, ",")
	var files []string
	for _, o := range outputs {
		o = strings.TrimSpace(o)
		if o != "" && o != "stdout" && o != "stderr" {
			files = append(files, o)
		}
	}
	if len(files) == 0 {
		return nil
	}
	return files
}
