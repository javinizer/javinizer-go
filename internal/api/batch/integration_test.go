package batch

import (
	"encoding/json"
	"math/rand"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/websocket"
)

func TestBroadcastProgress_NilRuntime(t *testing.T) {
	// Should not panic with nil runtime
	broadcastProgress(nil, nil)
}

func TestOrganizeProgressPercent(t *testing.T) {
	// Guards the 0-100 scale the frontend OrganizeStatusCard renders. A regression
	// to 0-1 (or removing the *100) would make the bar show 0%-1% for the whole
	// run and snap to 100% only on the terminal broadcast — the original bug.
	tests := []struct {
		name      string
		processed int
		total     int
		want      float64
	}{
		{"empty", 0, 0, -1},
		{"zero total", 3, 0, -1},
		{"negative total", 1, -1, -1},
		{"none processed", 0, 5, 0},
		{"midway", 3, 5, 60},
		{"all processed", 5, 5, 100},
		{"over-count clamped", 6, 5, 100},
		{"single file done", 1, 1, 100},
		{"negative processed clamped to 0", -2, 5, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, organizeProgressPercent(tc.processed, tc.total))
		})
	}
}

func TestMakeOrganizeProgressBroadcaster_ConcurrentMonotonicDelivery(t *testing.T) {
	// MAJOR-C1 guard: under concurrency the broadcaster must deliver STRICTLY
	// increasing progress to the sink — the mutex serializes the high-water check
	// and the sink call, so a higher count can never be emitted before a lower
	// one. (An atomic-only filter would NOT guarantee this: the filter can win
	// while a concurrent higher count is already in flight to the sink.) Launch
	// goroutines with processed 1..n in scrambled order; assert recorded
	// progresses are strictly increasing and end at 100%. A broken impl that
	// dropped the mutex (e.g. reverted to a racy filter) would let a regression
	// through and fail the strictly-increasing assertion. Run under -race.
	var mu sync.Mutex
	var recorded []float64
	sink := func(m *websocket.ProgressMessage) {
		mu.Lock()
		recorded = append(recorded, m.Progress)
		mu.Unlock()
	}
	bcast := makeOrganizeProgressBroadcaster(&stubControlledJob{}, false, sink)
	const n = 50
	order := rand.Perm(n) // 0..n-1, scrambled dispatch order
	var wg sync.WaitGroup
	for _, v := range order {
		wg.Add(1)
		go func(processed int) {
			defer wg.Done()
			bcast(processed, n) // processed is 1..n
		}(v + 1)
	}
	wg.Wait()
	require.NotEmpty(t, recorded, "at least the max (n) must always be emitted")
	for i := 1; i < len(recorded); i++ {
		assert.Greater(t, recorded[i], recorded[i-1],
			"delivered progress must be strictly increasing (no regression under concurrency)")
	}
	assert.Equal(t, 100.0, recorded[len(recorded)-1], "final delivery must be 100%% (the max count)")
}

func TestMakeOrganizeProgressBroadcaster_TotalZeroIsNoOp(t *testing.T) {
	// total<=0 must early-return before the sink, so nothing is recorded and the
	// job is never dereferenced for its ID beyond buildOrganizeProgressMessage's
	// guard (which returns first on pct<0). Uses a sink that would fail the test
	// if reached.
	sink := func(*websocket.ProgressMessage) {
		t.Fatal("sink must not be called for total<=0")
	}
	bcast := makeOrganizeProgressBroadcaster(&stubControlledJob{}, false, sink)
	bcast(0, 0) // total<=0: buildOrganizeProgressMessage returns (nil,false) → early return
}

func TestResolveOrganizeApplyConfig_OnFileProgressBroadcastsToHub(t *testing.T) {
	// tests MINOR-1 definitive closure: prove the resolver wires a REAL
	// broadcasting sink (newOrganizeBroadcastSink → broadcastProgress → hub), not
	// a no-op, by driving the resolved OnFileProgress through a running WS hub to
	// a real client connection and asserting the delivered JSON. A no-op sink, a
	// sink wired to the wrong runtime, or a broken broadcastProgress path all fail
	// here (the client would receive nothing and ReadMessage would time out). The
	// organize path is exercised; the update path shares the same sink helper.
	rt := core.NewAPIRuntime(nil) // nil deps: in-place resolution never dereferences deps
	rt.Runtime = core.NewRuntimeState()
	hub := rt.Runtime.ResetWebSocketHub() // starts a running hub
	connections, err := newTestWSConn()
	require.NoError(t, err)
	t.Cleanup(connections.Close)
	serverConn, clientConn := connections.serverConn, connections.clientConn
	var writePumpDone <-chan struct{}
	t.Cleanup(func() {
		rt.Runtime.Shutdown()
		if writePumpDone != nil {
			select {
			case <-writePumpDone:
			case <-time.After(2 * time.Second):
				t.Error("timeout waiting for websocket WritePump shutdown")
			}
		}
	})
	writePumpDone, err = registerClientOnHub(hub, serverConn, clientConn)
	require.NoError(t, err)

	applyOpts, err := resolveOrganizeApplyConfig(core.NewSnapshotForTesting(rt, core.APIConfig{}), &stubControlledJob{}, contracts.OrganizeRequest{
		OperationMode: string(operationmode.OperationModeInPlace),
	})
	require.NoError(t, err)
	require.NotNil(t, applyOpts.OnFileProgress, "OnFileProgress must be wired")

	// Drive the resolved hook: 3 of 5 files → 60% pending.
	applyOpts.OnFileProgress(3, 5)

	// The client must receive the broadcast progress message. Skip any probe
	// retry already queued before registration acknowledgement was observed.
	require.NoError(t, clientConn.SetReadDeadline(time.Now().Add(2*time.Second)))
	data, err := readUntilMessage(clientConn, "stub-job")
	require.NoError(t, err, "client must receive the OnFileProgress broadcast (a no-op sink would time out here)")
	var msg websocket.ProgressMessage
	require.NoError(t, json.Unmarshal(data, &msg))
	assert.Equal(t, "stub-job", msg.JobID, "JobID must be the job's id, proving the sink is wired to the right job/runtime")
	assert.Equal(t, websocket.ProgressStatusPending, msg.Status, "intermediate progress is non-terminal pending")
	assert.Equal(t, 60.0, msg.Progress, "progress must reach the hub on the 0-100 scale")
	assert.Contains(t, msg.Message, "3 of 5", "message must carry the processed/total counts")
}

func TestResolveUpdateApplyConfig_OnFileProgressBroadcastsToHub(t *testing.T) {
	// tests MINOR-2 closure: the update resolver (resolveUpdateApplyConfig)
	// wires the SAME real broadcasting sink as the organize resolver, not a
	// no-op. Mirrors TestResolveOrganizeApplyConfig_OnFileProgressBroadcastsToHub
	// but drives resolveUpdateApplyConfig. A regression that wired the update
	// branch's OnFileProgress to a no-op sink (or the wrong runtime) would leave
	// the client receiving nothing and ReadMessage would time out here. The
	// update path differs from organize only in the terminal status string
	// (update_completed vs organization_completed), which is unit-tested
	// separately in TestMakeOrganizeCompleteBroadcaster_MessageContent; this
	// test pins the hub-forwarding seam for the update resolver specifically.
	rt := core.NewAPIRuntime(nil) // nil deps: update resolution never dereferences deps for the hook
	rt.Runtime = core.NewRuntimeState()
	hub := rt.Runtime.ResetWebSocketHub() // starts a running hub
	connections, err := newTestWSConn()
	require.NoError(t, err)
	t.Cleanup(connections.Close)
	serverConn, clientConn := connections.serverConn, connections.clientConn
	var writePumpDone <-chan struct{}
	t.Cleanup(func() {
		rt.Runtime.Shutdown()
		if writePumpDone != nil {
			select {
			case <-writePumpDone:
			case <-time.After(2 * time.Second):
				t.Error("timeout waiting for websocket WritePump shutdown")
			}
		}
	})
	writePumpDone, err = registerClientOnHub(hub, serverConn, clientConn)
	require.NoError(t, err)

	applyOpts, err := resolveUpdateApplyConfig(core.NewSnapshotForTesting(rt, core.APIConfig{}), &stubControlledJob{}, contracts.UpdateRequest{})
	require.NoError(t, err)
	require.NotNil(t, applyOpts.OnFileProgress, "OnFileProgress must be wired on the update path")

	// Drive the resolved hook: 2 of 5 files → 40% pending.
	applyOpts.OnFileProgress(2, 5)

	// The client must receive the broadcast progress message. Skip any probe
	// retry already queued before registration acknowledgement was observed.
	require.NoError(t, clientConn.SetReadDeadline(time.Now().Add(2*time.Second)))
	data, err := readUntilMessage(clientConn, "stub-job")
	require.NoError(t, err, "client must receive the update-path OnFileProgress broadcast (a no-op sink would time out here)")
	var msg websocket.ProgressMessage
	require.NoError(t, json.Unmarshal(data, &msg))
	assert.Equal(t, "stub-job", msg.JobID, "JobID must be the job's id, proving the update sink is wired to the right job/runtime")
	assert.Equal(t, websocket.ProgressStatusPending, msg.Status, "intermediate progress is non-terminal pending")
	assert.Equal(t, 40.0, msg.Progress, "progress must reach the hub on the 0-100 scale")
	assert.Contains(t, msg.Message, "2 of 5", "message must carry the processed/total counts")
}
