package fsutil

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"github.com/spf13/afero"

	"github.com/javinizer/javinizer-go/internal/logging"
)

var (
	publishNoClobberProbe  = PublishNoReplace
	noClobberProbePlatform = runtime.GOOS
	noClobberProbeAbs      = filepath.Abs
	createNoClobberProbe   = CreateExclusiveStagingFileModeBestEffort
	noClobberProbeOps      = caseProbeOps{
		openFile: osCaseProbeOps.openFile,
		stat:     os.Lstat,
		rename:   probeRenameNoReplace,
		remove:   os.Remove,
	}
	noClobberProbeDirID = noClobberDirIdentity
	noClobberProbeStat  = os.Stat
	noClobberCacheMu    sync.Mutex
	noClobberCache      = make(map[string]error)
	noClobberInflight   = make(map[string]*noClobberFlight)
)

// ErrNoClobberProbeUnstable marks a destination whose filesystem identity flipped within every sample window of a probe round: no verdict computed during the round can be trusted to describe the currently-mounted filesystem, so the probe reports indeterminate instead of acting on a possibly-foreign capability answer (codex P2, PR #255).
var ErrNoClobberProbeUnstable = errors.New("no-clobber probe: destination identity unstable across samples")

type noClobberFlight struct {
	done chan struct{}
	err  error
	id   string
}

// ProbeNoClobberPublish refuses an incapable destination before a staging stream starts.
func ProbeNoClobberPublish(fs afero.Fs, dstDir string) error {
	if _, ok := fs.(*afero.OsFs); !ok || noClobberProbePlatform == "windows" {
		return nil
	}
	key, err := noClobberProbeAbs(dstDir)
	if err != nil {
		return fmt.Errorf("resolve no-clobber probe directory: %w", err)
	}
	for round := 0; round < noClobberProbeMaxAttempts; round++ {
		sampledID := noClobberProbeDirID(key)
		cacheKey := key
		if sampledID != "" {
			cacheKey += "|" + sampledID
		}

		noClobberCacheMu.Lock()
		if verdict, ok := noClobberCache[cacheKey]; ok {
			noClobberCacheMu.Unlock()
			if noClobberProbeDirID(key) == sampledID {
				return verdict
			}
			continue
		}
		if flight, ok := noClobberInflight[cacheKey]; ok {
			noClobberCacheMu.Unlock()
			<-flight.done
			if flight.id == noClobberProbeDirID(key) {
				return flight.err
			}
			continue
		}
		flight := &noClobberFlight{done: make(chan struct{})}
		flightKey := cacheKey
		noClobberInflight[flightKey] = flight
		noClobberCacheMu.Unlock()

		conclusive, verdict := false, error(nil)
		for attempt := 0; attempt < noClobberProbeMaxAttempts; attempt++ {
			c, v := runNoClobberProbe(fs, key)
			afterID := noClobberProbeDirID(key)
			if afterID == sampledID {
				conclusive, verdict = c, v
				break
			}
			sampledID = afterID
			cacheKey = key
			if afterID != "" {
				cacheKey += "|" + afterID
			}
			verdict = fmt.Errorf("no-clobber preflight in %s: %w", key, ErrNoClobberProbeUnstable)
		}
		noClobberCacheMu.Lock()
		if conclusive {
			noClobberCache[cacheKey] = verdict
		}
		delete(noClobberInflight, flightKey)
		flight.err = verdict
		flight.id = sampledID
		close(flight.done)
		noClobberCacheMu.Unlock()
		return verdict
	}
	return fmt.Errorf("no-clobber preflight in %s: %w", key, ErrNoClobberProbeUnstable)
}

const noClobberProbeMaxAttempts = 3

func runNoClobberProbe(fs afero.Fs, dir string) (bool, error) {
	var lastErr error
	for attempt := 0; attempt < noClobberProbeMaxAttempts; attempt++ {
		conclusive, collision, selected, err := runNoClobberProbeAttempt(fs, dir)
		if !collision {
			return conclusive, err
		}
		if selected != 0 {
			advanceNoReplaceOrdinalBeyond(selected)
		}
		lastErr = err
	}
	return false, fmt.Errorf("no-clobber preflight in %s: synthetic probe names still occupied after %d attempts (indeterminate): %w", dir, noClobberProbeMaxAttempts, lastErr)
}

func runNoClobberProbeAttempt(fs afero.Fs, dir string) (bool, bool, uint64, error) {
	src, handle, err := createNoClobberProbe(fs, filepath.Join(dir, ".nrprobe"), "", nextNoReplaceOrdinal(), 0o600)
	if err != nil {
		return false, false, 0, fmt.Errorf("create no-clobber probe in %s: %w", dir, err)
	}
	var selected uint64
	if dot := strings.LastIndexByte(src, '.'); dot >= 0 {
		if parsed, perr := strconv.ParseUint(src[dot+1:], 16, 64); perr == nil {
			selected = parsed
		}
	}
	defer func() { _ = handle.Close() }()
	created, err := handle.Stat()
	if err != nil {
		return false, false, selected, fmt.Errorf("capture no-clobber probe identity %s (retained): %w", src, err)
	}
	dst := src + ".published"
	verdict := publishNoClobberProbe(fs, src, dst)
	conclusive := verdict == nil || (errors.Is(verdict, ErrPublishNoReplaceUnsupported) && linkUnsupportedClass(verdict))
	var cleanupErr error
	if verdict == nil {
		cleanupErr = boundProbeCleanup(noClobberProbeOps, dst, created)
	} else {
		cleanupErr = unlinkNoClobberProbe(noClobberProbeOps, src, handle, created)
	}
	if cleanupErr != nil {
		logging.Warnf("no-clobber probe cleanup retained %s / %s: %v", src, dst, cleanupErr)
	}
	if verdict != nil {
		if PublishCompleted(verdict) {
			return false, false, selected, fmt.Errorf("no-clobber preflight in %s: internal probe published with incomplete cleanup; scratch may remain at %s / %s; no payload published: %v", dir, src, dst, verdict)
		}
		if errors.Is(verdict, ErrPublishCollision) {
			return false, true, selected, fmt.Errorf("no-clobber preflight in %s: %w", dir, verdict)
		}
		return conclusive, false, selected, fmt.Errorf("no-clobber preflight in %s: %w", dir, verdict)
	}
	return true, false, selected, nil
}

func unlinkNoClobberProbe(ops caseProbeOps, path string, handle caseProbeFile, created os.FileInfo) error {
	fdInfo, err := handle.Stat()
	if err != nil {
		return fmt.Errorf("fstat no-clobber probe %s: %w", path, err)
	}
	if created == nil || !probeSameFile(created, fdInfo) {
		return fmt.Errorf("no-clobber probe %s descriptor identity unproven: %w", path, ErrTakeAsideForeign)
	}
	pathInfo, err := ops.stat(path)
	if err != nil {
		return fmt.Errorf("lookup no-clobber probe %s: %w", path, err)
	}
	if !probeSameFile(fdInfo, pathInfo) {
		return fmt.Errorf("no-clobber probe %s pathname identity diverged: %w", path, ErrTakeAsideForeign)
	}
	if err := ops.remove(path); err != nil {
		return fmt.Errorf("unlink verified no-clobber probe %s (retained): %w", path, err)
	}
	return nil
}
