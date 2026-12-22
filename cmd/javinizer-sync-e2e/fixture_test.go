package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/actresscache"
	"github.com/javinizer/javinizer-go/internal/actresscache/artifactstore"
	"github.com/javinizer/javinizer-go/internal/actresscache/offline"
	"github.com/javinizer/javinizer-go/internal/actresscache/sources/r18dump"
	"github.com/javinizer/javinizer-go/internal/actresssync"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/require"
)

func testRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	require.NoError(t, os.Chmod(root, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(root, ".javinizer-sync-e2e"), []byte(disposableMarker), 0o600))
	return root
}

func testFixture(t *testing.T) (string, *database.DB, fixtureDescription) {
	t.Helper()
	privatePlatform(t)
	root := testRoot(t)
	db := fixtureDB(t, root)
	require.NoError(t, provision(root, db))
	b, err := os.ReadFile(filepath.Join(root, "fixture.json"))
	require.NoError(t, err)
	var f fixtureDescription
	require.NoError(t, json.Unmarshal(b, &f))
	return root, db, f
}

func snapshot(t *testing.T, root, variant string) *actresscache.Snapshot {
	t.Helper()
	store, err := artifactstore.Open(filepath.Join(root, "artifacts", variant), offline.DefaultLimits().Store)
	require.NoError(t, err)
	defer func() { require.NoError(t, store.Close()) }()
	v, err := store.Load(t.Context())
	require.NoError(t, err)
	require.False(t, v.Recovered)
	require.Equal(t, "supplied-file-only", v.Manifest.Scope)
	return v.Snapshot
}

func TestFixtureEvidenceProtectionAndGate(t *testing.T) {
	root, db, f := testFixture(t)
	require.Len(t, f.Actors, 7)
	s := snapshot(t, root, "ready")
	require.Len(t, s.Records(), 105)
	require.Equal(t, f.Digests["ready"], s.Digest())
	repo := database.NewActressRepository(db)
	opts := actresssync.Options{Now: time.Now(), MaxAge: 24 * time.Hour, MaxActors: 8}
	for name, a := range f.Actors {
		e, ok := s.Get(a.SourceKey)
		require.True(t, ok)
		require.Equal(t, a.AfterName, e.Metadata.JapaneseName)
		require.Empty(t, e.ExternalIDs)
		require.Equal(t, "sync-browser-fixture-v1", e.Provenance.ParserRevision)
		review, err := repo.ReviewOfflineNameSync(t.Context(), []database.ActressSyncChoice{{ActressID: a.ID, SourceKey: a.SourceKey}}, s, opts)
		if name == "manual" || name == "guarded" {
			require.ErrorIs(t, err, database.ErrActressSyncProtected)
			continue
		}
		require.NoError(t, err)
		require.Equal(t, a.BeforeName, review.Proposals[0].BeforeName)
		require.Equal(t, a.AfterName, review.Proposals[0].AfterName)
	}
	a := f.Actors["managed"]
	choice := []database.ActressSyncChoice{{ActressID: a.ID, SourceKey: a.SourceKey}}
	for _, v := range []string{"stale", "future"} {
		_, err := repo.ReviewOfflineNameSync(t.Context(), choice, snapshot(t, root, v), opts)
		require.ErrorIs(t, err, database.ErrActressSyncStale)
	}
	var count int64
	require.NoError(t, db.Table("actress_sync_jobs").Count(&count).Error)
	require.Zero(t, count)

	review, err := repo.ReviewOfflineNameSync(t.Context(), choice, s, opts)
	require.NoError(t, err)
	job, err := repo.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "fixture-confirm", *review, s, time.Now(), database.ActressSyncQueueLimits{})
	require.NoError(t, err)
	gate := &gatedRepository{ActressRepository: repo, root: root, pauseAfter: 0}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	lease, err := gate.ClaimOfflineNameSync(ctx, job.ID, "worker", time.Now(), time.Minute)
	require.ErrorIs(t, err, context.Canceled)
	require.Nil(t, lease)
	require.FileExists(t, filepath.Join(root, "worker.paused"))
	var before models.MovieCredit
	require.NoError(t, db.First(&before).Error)
	unchanged, err := repo.FindByID(t.Context(), a.ID)
	require.NoError(t, err)
	require.Equal(t, a.BeforeName, unchanged.JapaneseName)
	require.NoError(t, os.WriteFile(filepath.Join(root, "worker.release"), nil, 0o600))
	lease, err = gate.ClaimOfflineNameSync(t.Context(), job.ID, "worker", time.Now(), time.Minute)
	require.NoError(t, err)
	receipt, err := gate.ApplyOfflineNameSync(t.Context(), *lease, s, time.Now())
	require.NoError(t, err)
	require.Equal(t, "applied", receipt.Status)
	require.Equal(t, 1, gate.applied)
	var after models.MovieCredit
	require.NoError(t, db.First(&after).Error)
	require.Equal(t, before, after)
	var translations int64
	require.NoError(t, db.Table("actress_translations").Where("actress_id = ?", a.ID).Count(&translations).Error)
	require.Zero(t, translations)
	require.NoError(t, db.Close())
	db2, err := database.New(&database.Config{Type: "sqlite", DSN: filepath.Join(root, "names.db"), LogLevel: "silent"})
	require.NoError(t, err)
	defer func() { _ = db2.Close() }()
	repo2 := database.NewActressRepository(db2)
	duplicate, err := repo2.SubmitConfirmedOfflineNameSyncWithLimits(t.Context(), "fixture-confirm", *review, nil, time.Now(), database.ActressSyncQueueLimits{})
	require.NoError(t, err)
	require.Equal(t, job.ID, duplicate.ID)
	require.Equal(t, "applied", duplicate.Tasks[0].Status)
	stored, err := repo2.FindByID(t.Context(), a.ID)
	require.NoError(t, err)
	require.Equal(t, a.AfterName, stored.JapaneseName)
}

func TestInspectorReadOnlyAndValidation(t *testing.T) {
	root, db, _ := testFixture(t)
	var before, after int64
	require.NoError(t, db.Table("actress_sync_jobs").Count(&before).Error)
	out, err := os.CreateTemp(t.TempDir(), "inspect")
	require.NoError(t, err)
	defer func() { _ = out.Close() }()
	oldOut := os.Stdout
	os.Stdout = out
	defer func() { os.Stdout = oldOut }()
	require.NoError(t, inspect(root))
	b, err := os.ReadFile(out.Name())
	require.NoError(t, err)
	var rows map[string][]map[string]any
	require.NoError(t, json.Unmarshal(b, &rows))
	require.Len(t, rows, 8)
	require.Len(t, rows["actors"], 7)
	require.Empty(t, rows["jobs"])
	require.Len(t, rows["credits"], 1)
	require.Equal(t, "Manual display", rows["credits"][0]["override_name"])
	require.NoError(t, db.Table("actress_sync_jobs").Count(&after).Error)
	require.Equal(t, before, after)

	require.Error(t, validateRoot("relative"))
	badRoot := testRoot(t)
	info, err := os.Stat(badRoot)
	require.NoError(t, err)
	if info.Mode().Perm()&0o077 == 0 {
		require.NoError(t, validateRoot(badRoot))
	} else {
		require.ErrorContains(t, validateRoot(badRoot), "private directory")
	}
	require.NoError(t, os.WriteFile(filepath.Join(badRoot, ".javinizer-sync-e2e"), []byte("wrong"), 0o600))
	require.Error(t, validateRoot(badRoot))
	symRoot, target := testRoot(t), filepath.Join(t.TempDir(), "external")
	require.NoError(t, os.WriteFile(target, nil, 0o600))
	if runtime.GOOS != "windows" {
		require.NoError(t, os.Symlink(target, filepath.Join(symRoot, "names.db")))
		require.Error(t, validateRoot(symRoot))
	}

	oldArgs := os.Args
	defer func() { os.Args = oldArgs }()
	os.Args = []string{"fixture"}
	for _, tc := range [][2]string{{"JAVINIZER_SYNC_E2E_MODE", "invalid"}, {"JAVINIZER_SYNC_E2E_PORT", "80"}, {"JAVINIZER_SYNC_E2E_PAUSE_AFTER", "-2"}} {
		t.Run(tc[0], func(t *testing.T) {
			r := testRoot(t)
			t.Setenv("JAVINIZER_SYNC_E2E_ROOT", r)
			t.Setenv(tc[0], tc[1])
			require.Error(t, run())
			require.NoFileExists(t, filepath.Join(r, "names.db"))
		})
	}
	emptyRoot := testRoot(t)
	require.Error(t, inspect(emptyRoot))
	t.Setenv("JAVINIZER_SYNC_E2E_ROOT", emptyRoot)
	for _, args := range [][]string{{"fixture", "unknown"}, {"fixture", "inspect"}} {
		os.Args = args
		require.Error(t, run())
	}
	os.Args = []string{"fixture"}
	require.NoError(t, os.WriteFile(filepath.Join(emptyRoot, "fixture.json"), []byte("{}"), 0o600))
	info, err = os.Stat(emptyRoot)
	require.NoError(t, err)
	if info.Mode().Perm()&0o077 == 0 {
		require.ErrorContains(t, run(), "incomplete fixture initialization")
	} else {
		require.ErrorContains(t, run(), "private directory")
	}
	require.NoFileExists(t, filepath.Join(emptyRoot, "names.db"))
}

type fixturePublicationProbe struct {
	publish func(context.Context, io.Reader, r18dump.Receipt) (artifactstore.Result, error)
	close   func() error
}

func (p fixturePublicationProbe) Publish(ctx context.Context, r io.Reader, receipt r18dump.Receipt) (artifactstore.Result, error) {
	return p.publish(ctx, r, receipt)
}
func (p fixturePublicationProbe) Close() error { return p.close() }

func TestPublishFixtureGenerationAndArtifact(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "missing-store")
	digest, err := publishFixtureGeneration(t.Context(), strings.NewReader("SELECT 1;\n"), dir, time.Now().UTC(), offline.DefaultLimits())
	require.EqualError(t, err, "missing actress COPY block")
	require.Empty(t, digest)
	require.NoDirExists(t, dir)

	publishErr, closeErr := errors.New("publish failed"), errors.New("close failed")
	durable := artifactstore.Result{Published: true, FilesSynced: true, DirectorySynced: true}
	for _, tc := range []struct {
		name                           string
		result                         artifactstore.Result
		publishErr, errorOnClose, want error
		incomplete                     bool
	}{
		{"durable", durable, nil, nil, nil, false},
		{"publish error", artifactstore.Result{}, publishErr, nil, publishErr, false},
		{"publish precedes close", artifactstore.Result{}, publishErr, closeErr, publishErr, false},
		{"close after durable", durable, nil, closeErr, closeErr, false},
		{"close precedes durability", artifactstore.Result{}, nil, closeErr, closeErr, false},
		{"not published", artifactstore.Result{FilesSynced: true, DirectorySynced: true}, nil, nil, nil, true},
		{"files not synced", artifactstore.Result{Published: true, DirectorySynced: true}, nil, nil, nil, true},
		{"dir not synced", artifactstore.Result{Published: true, FilesSynced: true}, nil, nil, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			input := strings.NewReader("fixture artifact")
			receipt := r18dump.Receipt{SHA256: strings.Repeat("a", 64), Bytes: 123, Rows: 7, ActressRows: 3, EmptyActressBlock: true}
			var calls []string
			probe := fixturePublicationProbe{
				publish: func(got context.Context, r io.Reader, gotReceipt r18dump.Receipt) (artifactstore.Result, error) {
					calls = append(calls, "publish")
					require.Same(t, ctx, got)
					require.Same(t, input, r)
					require.Equal(t, receipt, gotReceipt)
					return tc.result, tc.publishErr
				},
				close: func() error { calls = append(calls, "close"); return tc.errorOnClose },
			}
			err := publishFixtureArtifact(ctx, probe, input, receipt)
			require.Equal(t, []string{"publish", "close"}, calls)
			if tc.want != nil {
				require.ErrorIs(t, err, tc.want)
			} else if tc.incomplete {
				require.EqualError(t, err, "fixture not durably published")
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestFixtureChildProcess(t *testing.T) {
	if os.Getenv("JAVINIZER_SYNC_TEST_CHILD") != "1" {
		return
	}
	os.Args = []string{"fixture"}
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

func startFixtureProcess(t *testing.T, root, mode, port string) func() {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestFixtureChildProcess$")
	cmd.Env = append(os.Environ(), "JAVINIZER_SYNC_TEST_CHILD=1", "JAVINIZER_SYNC_E2E_ROOT="+root, "JAVINIZER_SYNC_E2E_MODE="+mode, "JAVINIZER_SYNC_E2E_PORT="+port, "JAVINIZER_SYNC_E2E_PAUSE_AFTER=-1")
	stdout, err := cmd.StdoutPipe()
	require.NoError(t, err)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	require.NoError(t, cmd.Start())
	done, ready := make(chan error, 1), make(chan struct{})
	go func() {
		sc, once := bufio.NewScanner(stdout), false
		for sc.Scan() {
			if strings.Contains(sc.Text(), "javinizer-sync-e2e: ready") && !once {
				close(ready)
				once = true
			}
		}
	}()
	go func() { done <- cmd.Wait() }()
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case err := <-done:
			require.NoError(t, err, stderr.String())
		case <-time.After(20 * time.Second):
			_ = cmd.Process.Kill()
			<-done
			t.Fatal("fixture failed graceful shutdown")
		}
	}
	t.Cleanup(stop)
	select {
	case <-ready:
	case err := <-done:
		stopped = true
		t.Fatalf("fixture exited: %v %s", err, stderr.String())
	case <-time.After(60 * time.Second):
		_ = cmd.Process.Kill()
		<-done
		stopped = true
		t.Fatal("fixture readiness timed out")
	}
	return stop
}

func fixtureHTTP(t *testing.T, client *http.Client, method, url, body string) []byte {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url, strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(b))
	return b
}

func TestRealServerReadinessAuthAndRestart(t *testing.T) {
	privatePlatform(t)
	for _, mode := range []string{"ready", "disabled", "missing", "stale", "future"} {
		t.Run(mode, func(t *testing.T) {
			l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
			require.NoError(t, err)
			port := strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
			require.NoError(t, l.Close())
			root := testRoot(t)
			stop := startFixtureProcess(t, root, mode, port)
			base := "http://127.0.0.1:" + port
			jar, err := cookiejar.New(nil)
			require.NoError(t, err)
			client := &http.Client{Jar: jar, Timeout: 10 * time.Second}
			fixtureHTTP(t, client, http.MethodPost, base+"/api/v1/auth/login", `{"username":"admin","password":"adminpassword123","remember_me":true}`)
			require.Contains(t, string(fixtureHTTP(t, client, http.MethodGet, base+"/api/v1/actress-name-sync/status", "")), `"enabled":`)
			manifest, err := os.ReadFile(filepath.Join(root, "fixture.json"))
			require.NoError(t, err)
			stop()
			if mode == "ready" {
				stop2 := startFixtureProcess(t, root, mode, port)
				defer stop2()
				fixtureHTTP(t, client, http.MethodGet, base+"/api/v1/actress-name-sync/status", "")
				after, err := os.ReadFile(filepath.Join(root, "fixture.json"))
				require.NoError(t, err)
				require.Equal(t, manifest, after)
			}
		})
	}
}
