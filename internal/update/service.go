package update

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/panicutil"
	"github.com/javinizer/javinizer-go/internal/version"
)

// Service handles update checking with caching and background refresh.
type Service struct {
	checker    checker
	store      *stateStore
	statePath  string
	interval   time.Duration
	enabled    bool
	stableOnly bool
	checkMu    sync.Mutex
	bgWg       sync.WaitGroup
}

// UpdateConfig carries the narrow set of config fields the update service reads.
type UpdateConfig struct {
	Enabled                   bool
	VersionCheckIntervalHours int
	StableOnly                bool
}

// NewService creates a new update service with production defaults (the real GitHub checker and the default cache path).
func NewService(cfg UpdateConfig) *Service {
	return NewServiceWithOptions(cfg, ServiceOptions{})
}

// ServiceOptions carries optional overrides for the update service, enabling hermetic tests (a stub Checker and a temp-dir cache path).
type ServiceOptions struct {
	Checker   Checker
	StatePath string
}

// NewServiceWithOptions creates an update service with the given options.
func NewServiceWithOptions(cfg UpdateConfig, opts ServiceOptions) *Service {
	interval := time.Duration(cfg.VersionCheckIntervalHours) * time.Hour
	if interval <= 0 {
		interval = defaultCheckInterval
	}

	statePath := opts.StatePath
	if statePath == "" {
		statePath = updateStatePath()
	}

	store := newStateStore(statePath, interval)

	chk := opts.Checker
	if chk == nil {
		chk = newGitHubChecker(defaultRepo)
	}

	return &Service{
		checker:    chk,
		store:      store,
		statePath:  statePath,
		interval:   interval,
		enabled:    cfg.Enabled,
		stableOnly: cfg.StableOnly,
	}
}

// Interval returns the normalized interval between background update checks.
func (s *Service) Interval() time.Duration {
	return s.interval
}

// GetStatus returns the current update status.
func (s *Service) GetStatus(ctx context.Context) (*updateState, error) {
	if !s.enabled {
		return &updateState{
			Source: UpdateSourceDisabled,
		}, nil
	}

	state, err := s.store.LoadState()
	if err != nil {
		logging.Debugf("Failed to load update state: %v", err)
		return &updateState{
			Source: UpdateSourceError,
			Error:  err.Error(),
		}, nil
	}

	if state == nil {
		return &updateState{
			Source: UpdateSourceNone,
		}, nil
	}

	if s.store.ShouldCheck() {
		s.bgWg.Add(1)
		go func() {
			defer s.bgWg.Done()
			s.BackgroundCheck(context.Background())
		}()
	}

	state.Available = s.computeAvailable(state.Version, state.Prerelease)

	return state, nil
}

func (s *Service) computeAvailable(cachedVersion string, prerelease bool) bool {
	if cachedVersion == "" {
		return false
	}
	isPrerelease := prerelease || IsPrerelease(cachedVersion)
	return CompareVersions(version.Short(), cachedVersion) < 0 && (!isPrerelease || !s.stableOnly)
}

// Wait blocks until any background check goroutine spawned by GetStatus has completed.
func (s *Service) Wait() {
	s.bgWg.Wait()
}

// ForceCheck performs an immediate sync check and updates the cache.
func (s *Service) ForceCheck(ctx context.Context) (*updateState, error) {
	if !s.enabled {
		return &updateState{
			Source: UpdateSourceDisabled,
		}, nil
	}
	s.checkMu.Lock()
	defer s.checkMu.Unlock()
	return s.forceCheckLocked(ctx), nil
}

func (s *Service) forceCheckLocked(ctx context.Context) *updateState {
	logging.Info("Checking for updates...")

	cached, _ := s.store.LoadState()
	if cc, ok := s.checker.(ConditionalChecker); ok {
		etag, skipLatest := "", false
		if cached != nil {
			etag, skipLatest = cached.ETag, cached.NoStableLatest
		}
		cc.SetIfNoneMatch(etag)
		cc.SetSkipLatest(skipLatest)
	}

	latest, err := s.checker.CheckLatestVersion(ctx)
	if err != nil {
		if errors.Is(err, ErrNotModified) {
			if cached != nil && cached.Version != "" {
				cached.CheckedAt = nowISO8601()
				cached.Source = UpdateSourceCached
				cached.Error = ""
				cached.Available = s.computeAvailable(cached.Version, cached.Prerelease)
				_ = s.store.SaveState(cached)
				logging.Debugf("Update check: not modified (304), keeping cached state")
				return cached
			}
			return &updateState{
				Source: UpdateSourceError,
				Error:  "not modified but no cached state available",
			}
		}

		logging.Debugf("Update check failed: %v", err)

		state, loadErr := s.store.LoadState()
		if loadErr == nil && state != nil {
			state.Error = err.Error()
			state.Source = UpdateSourceCached
			state.Available = s.computeAvailable(state.Version, state.Prerelease)
			_ = s.store.SaveState(state)
			return state
		}

		return &updateState{
			Source: UpdateSourceError,
			Error:  err.Error(),
		}
	}

	currentVersion := version.Short()

	isAvailable := CompareVersions(currentVersion, latest.Version) < 0
	isPrerelease := latest.Prerelease || IsPrerelease(latest.Version)

	if isAvailable && isPrerelease && s.stableOnly {
		isAvailable = false
	}

	state := &updateState{
		Version:        latest.Version,
		CheckedAt:      nowISO8601(),
		Available:      isAvailable,
		Prerelease:     isPrerelease,
		Source:         UpdateSourceFresh,
		ETag:           latest.ETag,
		NoStableLatest: latest.NoStableLatest,
	}

	if state.Version != "" {
		if saveErr := s.store.SaveState(state); saveErr != nil {
			logging.Debugf("Failed to save update state: %v", saveErr)
		}
	}

	return state
}

// ShouldCheck determines if a check should be performed.
func (s *Service) ShouldCheck(state *updateState) bool {
	if state == nil || state.CheckedAt == "" {
		return true
	}
	return s.store.ShouldCheck()
}

// BackgroundCheck performs a non-blocking update check.
func (s *Service) BackgroundCheck(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	s.checkMu.Lock()
	defer s.checkMu.Unlock()

	state := s.forceCheckLocked(ctx)

	if state.Source == UpdateSourceError {
		logging.Debugf("Update check failed: %s", state.Error)
		return
	}
	if state.Available {
		logging.Infof("Update available: %s", state.Version)
	} else {
		logging.Debugf("No update available (latest: %s)", state.Version)
	}
}

// StartBackgroundCheck starts a background goroutine for periodic checks.
func (s *Service) StartBackgroundCheck(ctx context.Context, interval time.Duration) <-chan struct{} {
	done := make(chan struct{})
	if !s.enabled {
		close(done)
		return done
	}

	if interval <= 0 {
		interval = defaultCheckInterval
	}

	go func() {
		defer close(done)
		defer func() {
			if r := recover(); r != nil {
				err := panicutil.FormatRecover(r)
				logging.Errorf("Update background check goroutine %v", err)
			}
		}()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				logging.Info("Background update check stopped")
				return
			case <-ticker.C:
				s.BackgroundCheck(ctx)
			}
		}
	}()
	return done
}
