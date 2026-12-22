package r18devdump

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"regexp"
	"strings"
	"sync/atomic"
)

// Receive-phase classification sentinels.
var (
	ErrReceiveStalled = errors.New("receive stalled: no data arrived within the stall timeout")
	ErrReceiveTimeout = errors.New("server receive timeout before the request deadline was lifted")
)

type receiveState int32

const (
	recvActive receiveState = iota
	recvCompleted
	recvWatchdogAborted
	recvServerTimedOut
)

type receiveDisposition int

const (
	dispStaging receiveDisposition = iota
	dispEnvelope
	dispOversize
	dispStalled
	dispServerTimeout
	dispSpoolFailure
)

type receiveWrapper struct {
	inner    io.ReadCloser
	watchdog *stallWatchdog
	onBytes  func(n int64)
	state    atomic.Int32
	oversize atomic.Bool
}

func newReceiveWrapper(inner io.ReadCloser, watchdog *stallWatchdog, onBytes func(n int64)) *receiveWrapper {
	w := &receiveWrapper{inner: inner, watchdog: watchdog, onBytes: onBytes}
	w.state.Store(int32(recvActive))
	return w
}

func (w *receiveWrapper) Read(p []byte) (int, error) {
	n, err := w.inner.Read(p)
	var mbe *http.MaxBytesError
	if errors.As(err, &mbe) {
		w.oversize.Store(true)
		return n, err
	}
	if errors.Is(err, os.ErrDeadlineExceeded) {
		if w.state.CompareAndSwap(int32(recvActive), int32(recvServerTimedOut)) {
			return n, fmt.Errorf("%w: %v", ErrReceiveTimeout, err)
		}
		if receiveState(w.state.Load()) == recvWatchdogAborted {
			return n, fmt.Errorf("%w: %v", ErrReceiveStalled, err)
		}
		return n, err
	}
	if n > 0 {
		if w.watchdog != nil {
			w.watchdog.Ping()
		}
		if w.onBytes != nil {
			w.onBytes(int64(n))
		}
	}
	return n, err
}

func (w *receiveWrapper) Close() error { return w.inner.Close() }

func (w *receiveWrapper) onStall(setDeadline func()) {
	if w.state.CompareAndSwap(int32(recvActive), int32(recvWatchdogAborted)) {
		setDeadline()
	}
}

func (w *receiveWrapper) terminalState() receiveState {
	return receiveState(w.state.Load())
}

func (w *receiveWrapper) classify(parseErr error) receiveDisposition {
	var mbe *http.MaxBytesError
	if w.oversize.Load() || errors.As(parseErr, &mbe) {
		return dispOversize
	}
	if w.state.CompareAndSwap(int32(recvActive), int32(recvCompleted)) {
		if parseErr == nil {
			return dispStaging
		}
		var pathErr *os.PathError
		if errors.As(parseErr, &pathErr) || errors.Is(parseErr, io.ErrShortWrite) {
			return dispSpoolFailure
		}
		return dispEnvelope
	}
	switch w.terminalState() {
	case recvWatchdogAborted:
		return dispStalled
	case recvServerTimedOut:
		return dispServerTimeout
	}
	return dispServerTimeout
}

var controlChars = regexp.MustCompile(`[\x00-\x1f\x7f]`)

const maxProvenanceLen = 255

type provenanceCapture struct {
	raw     string
	tooLong bool
}

func captureProvenance(filenameParam string) provenanceCapture {
	if controlChars.MatchString(filenameParam) {
		filenameParam = controlChars.ReplaceAllString(filenameParam, ".")
	}
	if len(filenameParam) > maxProvenanceLen {
		return provenanceCapture{tooLong: true}
	}
	return provenanceCapture{raw: filenameParam}
}

var errProvenance = errors.New("upload provenance rejection")

func (c provenanceCapture) token() (string, error) {
	if c.tooLong {
		return "", fmt.Errorf("%w: filename exceeds %d bytes", errProvenance, maxProvenanceLen)
	}
	s := c.raw
	if s == "" {
		return "", fmt.Errorf("%w: empty filename", errProvenance)
	}
	if strings.Contains(s, "://") {
		return "", fmt.Errorf("%w: filename must not be a URL", errProvenance)
	}
	s = strings.ReplaceAll(s, "\x5c", "/")
	base := path.Base(s)
	switch base {
	case "", ".", "/", "..", "\\":
		return "", fmt.Errorf("%w: degenerate filename %q", errProvenance, s)
	}
	return base, nil
}
