package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"io"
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
	mu                        sync.Mutex
	status                    updater.Status
	upgradeResult             *updater.UpgradeResult
	upgradeErr, relaunchErr   error
	upgradeOpts               updater.UpgradeOptions
	upgradeCalled, relaunched bool
}

func (s *stubUpdater) Upgrade(_ context.Context, opts updater.UpgradeOptions) (*updater.UpgradeResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.upgradeOpts, s.upgradeCalled = opts, true
	return s.upgradeResult, s.upgradeErr
}
func (s *stubUpdater) Status() updater.Status { s.mu.Lock(); defer s.mu.Unlock(); return s.status }
func (s *stubUpdater) Relaunch(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.relaunched = true
	return s.relaunchErr
}
func (s *stubUpdater) state() (bool, bool, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.upgradeCalled, s.relaunched, s.upgradeOpts.Force
}

type stubDeps struct {
	commandutil.CoreDepsReader
	env     system.Environment
	updater updater.BundleUpdater
}

func (s *stubDeps) InstallEnvironment() system.Environment { return s.env }
func (s *stubDeps) BundleUpdater() updater.BundleUpdater   { return s.updater }

func newDesktopDeps(u *stubUpdater) *stubDeps {
	if u.status.State == "" {
		u.status.State = updater.StateIdle
	}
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
	for _, tc := range []struct {
		name                            string
		deps                            *stubDeps
		body, wantSub                   string
		wantCode                        int
		wantUpgrade, wantForce, wantRel bool
	}{
		{"404 non-desktop", &stubDeps{env: system.EnvironmentCLI, updater: &stubUpdater{status: updater.Status{State: updater.StateIdle}}}, "", "", 404, false, false, false},
		{"404 no updater", &stubDeps{env: system.EnvironmentDesktop}, "", "", 404, false, false, false},
		{"409 in progress status", newDesktopDeps(&stubUpdater{status: updater.Status{State: updater.StateDownloading}}), "", "", 409, false, false, false},
		{"409 ErrAlreadyInProgress", newDesktopDeps(&stubUpdater{upgradeErr: updater.ErrAlreadyInProgress}), `{}`, "already in progress", 409, true, false, false},
		{"400 invalid body", newDesktopDeps(&stubUpdater{}), "{not valid json", "invalid request body", 400, false, false, false},
		{"500 upgrade error", newDesktopDeps(&stubUpdater{upgradeErr: errors.New("simulated download failure")}), "", "", 500, true, false, false},
		{"200 up-to-date", newDesktopDeps(&stubUpdater{upgradeResult: &updater.UpgradeResult{UpToDate: true, LatestVersion: "1.2.3"}}), "", "up-to-date", 200, true, false, false},
		{"200 relaunching", newDesktopDeps(&stubUpdater{upgradeResult: &updater.UpgradeResult{LatestVersion: "1.2.3"}}), `{"force":true}`, "relaunching", 200, true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := doDesktopReq("POST", "/desktop/upgrade", upgrade(tc.deps), strings.NewReader(tc.body), true)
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
		{"404 non-desktop", &stubDeps{env: system.EnvironmentCLI, updater: &stubUpdater{status: updater.Status{State: updater.StateIdle}}}, 404},
		{"404 no updater", &stubDeps{env: system.EnvironmentDesktop}, 404},
		{"200 returns status", newDesktopDeps(&stubUpdater{status: updater.Status{State: updater.StateRelaunching, Version: "1.2.3"}}), 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := doDesktopReq("GET", "/desktop/upgrade/status", upgradeStatus(tc.deps), nil, false)
			require.Equal(t, tc.wantCode, rec.Code)
			if tc.wantCode == 200 {
				var resp updater.Status
				require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
				assert.Equal(t, updater.Status{State: updater.StateRelaunching, Version: "1.2.3"}, resp)
			}
		})
	}
}

func TestRegisterRoutes(t *testing.T) {
	g := gin.New().Group("/api/v1")
	assert.NotPanics(t, func() { RegisterRoutes(g, g.Group(""), &core.APIDeps{CoreDeps: &commandutil.CoreDeps{}}) })
}
