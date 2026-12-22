package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/system"
	"github.com/javinizer/javinizer-go/internal/updater"
)

type stubUpdater struct {
	mu             sync.Mutex
	status         updater.Status
	upgradeResult  *updater.UpgradeResult
	upgradeErr     error
	upgradeOpts    updater.UpgradeOptions
	upgradeCalled  bool
	relaunchErr    error
	relaunchCalled bool
}

func (s *stubUpdater) Upgrade(_ context.Context, opts updater.UpgradeOptions) (*updater.UpgradeResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.upgradeOpts, s.upgradeCalled = opts, true
	return s.upgradeResult, s.upgradeErr
}

func (s *stubUpdater) Status() updater.Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status
}

func (s *stubUpdater) Relaunch(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.relaunchCalled = true
	return s.relaunchErr
}

func (s *stubUpdater) state() (upgraded, relaunched, force bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.upgradeCalled, s.relaunchCalled, s.upgradeOpts.Force
}

type stubDeps struct {
	commandutil.CoreDepsReader
	env     system.Environment
	updater updater.BundleUpdater
}

func (s *stubDeps) InstallEnvironment() system.Environment { return s.env }
func (s *stubDeps) BundleUpdater() updater.BundleUpdater   { return s.updater }

func newStub(u *stubUpdater) *stubUpdater {
	if u.status.State == "" {
		u.status.State = updater.StateIdle
	}
	return u
}
func newDesktopDeps(u updater.BundleUpdater) *stubDeps {
	return &stubDeps{env: system.EnvironmentDesktop, updater: u}
}

func doDesktopReq(method, path string, h gin.HandlerFunc, body io.Reader, jsonCT bool) *httptest.ResponseRecorder {
	r := gin.New()
	r.Handle(method, path, h)
	req := httptest.NewRequest(method, path, body)
	if jsonCT {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestUpgrade_Handler(t *testing.T) {
	cases := []struct {
		name                            string
		deps                            *stubDeps
		body                            string
		wantCode                        int
		wantSub                         string
		wantUpgrade, wantForce, wantRel bool
	}{
		{"404 non-desktop", &stubDeps{env: system.EnvironmentCLI, updater: newStub(&stubUpdater{})}, "", http.StatusNotFound, "", false, false, false},
		{"404 no updater", &stubDeps{env: system.EnvironmentDesktop}, "", http.StatusNotFound, "", false, false, false},
		{"409 in progress status", newDesktopDeps(newStub(&stubUpdater{status: updater.Status{State: updater.StateDownloading}})), "", http.StatusConflict, "", false, false, false},
		{"409 ErrAlreadyInProgress", newDesktopDeps(newStub(&stubUpdater{upgradeErr: updater.ErrAlreadyInProgress})), `{}`, http.StatusConflict, "already in progress", true, false, false},
		{"400 invalid body", newDesktopDeps(newStub(&stubUpdater{})), "{not valid json", http.StatusBadRequest, "invalid request body", false, false, false},
		{"500 upgrade error", newDesktopDeps(newStub(&stubUpdater{upgradeErr: errors.New("simulated download failure")})), "", http.StatusInternalServerError, "", true, false, false},
		{"200 up-to-date", newDesktopDeps(newStub(&stubUpdater{upgradeResult: &updater.UpgradeResult{UpToDate: true, LatestVersion: "1.2.3"}})), "", http.StatusOK, "up-to-date", true, false, false},
		{"200 relaunching", newDesktopDeps(newStub(&stubUpdater{upgradeResult: &updater.UpgradeResult{LatestVersion: "1.2.3"}})), `{"force":true}`, http.StatusOK, "relaunching", true, true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := doDesktopReq(http.MethodPost, "/desktop/upgrade", upgrade(tc.deps), strings.NewReader(tc.body), true)
			assert.Equal(t, tc.wantCode, rec.Code)
			if tc.wantSub != "" {
				assert.Contains(t, rec.Body.String(), tc.wantSub)
			}
			stub, _ := tc.deps.updater.(*stubUpdater)
			if tc.wantUpgrade {
				require.NotNil(t, stub)
				assert.Eventually(t, func() bool { u, _, _ := stub.state(); return u }, time.Second, 5*time.Millisecond)
			}
			if tc.wantForce {
				_, _, f := stub.state()
				assert.True(t, f)
			}
			if tc.wantRel {
				assert.Eventually(t, func() bool { _, r, _ := stub.state(); return r }, time.Second, 5*time.Millisecond)
				var resp upgradeResponse
				require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
				assert.Equal(t, upgradeResponse{Status: "relaunching", Version: "1.2.3"}, resp)
			} else if stub != nil {
				assert.Never(t, func() bool { _, r, _ := stub.state(); return r }, 100*time.Millisecond, 10*time.Millisecond)
			}
		})
	}
}

func TestUpgradeStatus_Handler(t *testing.T) {
	for _, tc := range []struct {
		name     string
		deps     *stubDeps
		wantCode int
	}{
		{"404 non-desktop", &stubDeps{env: system.EnvironmentCLI, updater: newStub(&stubUpdater{})}, http.StatusNotFound},
		{"404 no updater", &stubDeps{env: system.EnvironmentDesktop}, http.StatusNotFound},
		{"200 returns status", newDesktopDeps(newStub(&stubUpdater{status: updater.Status{State: updater.StateRelaunching, Version: "1.2.3"}})), http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := doDesktopReq(http.MethodGet, "/desktop/upgrade/status", upgradeStatus(tc.deps), nil, false)
			require.Equal(t, tc.wantCode, rec.Code)
			if tc.wantCode == http.StatusOK {
				var resp updater.Status
				require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
				assert.Equal(t, updater.StateRelaunching, resp.State)
				assert.Equal(t, "1.2.3", resp.Version)
			}
		})
	}
}

func TestRegisterRoutes(t *testing.T) {
	g := gin.New().Group("/api/v1")
	assert.NotPanics(t, func() { RegisterRoutes(g, g.Group(""), &core.APIDeps{CoreDeps: &commandutil.CoreDeps{}}) })
}
