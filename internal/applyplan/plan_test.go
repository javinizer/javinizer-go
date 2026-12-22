package applyplan

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/videocollision"
)

func TestApplyPlan(t *testing.T) {
	for _, tc := range []struct {
		plan      *Plan
		update    bool
		mode      operationmode.OperationMode
		dest      string
		forceName bool
	}{
		{Default(VideoOperationOrganize, "/dest"), false, operationmode.OperationModeOrganize, "/dest", false},
		{Default(VideoOperationRenameInPlace, "/stale"), false, operationmode.OperationModeInPlace, "", false},
		{Default(VideoOperationRenameFile, "/stale"), false, operationmode.OperationModeInPlaceNoRenameFolder, "", true},
		{Default(VideoOperationLeaveInPlace, "/stale"), true, operationmode.OperationModeMetadataArtwork, "", false},
		{Default(VideoOperationMetadataArtwork, "/stale"), false, operationmode.OperationModeMetadataArtwork, "", false},
	} {
		p, err := Project(tc.plan)
		require.NoError(t, err)
		assert.True(t, p.Update == tc.update && p.OperationMode == tc.mode && p.Destination == tc.dest && p.ForceRenameFile == tc.forceName)
	}
	_, err := Project(&Plan{Version: Version1, VideoOperation: "bad"})
	assert.Error(t, err)
	got, err := Normalize(nil)
	require.True(t, err == nil && got == nil)
	for _, p := range []*Plan{
		{Version: Version1, VideoOperation: VideoOperationLeaveInPlace},
		{Version: Version1, VideoOperation: VideoOperationLeaveInPlace, Merge: &MergePolicy{}},
		{Version: Version1, VideoOperation: VideoOperationLeaveInPlace, Merge: &MergePolicy{ScalarStrategy: ScalarFillMissingOnly, ArrayStrategy: ArrayMerge, SourcePreset: PresetGapFill}},
		{Version: Version1, VideoOperation: VideoOperationRenameFile, Destination: " /stale ", Merge: &MergePolicy{ScalarStrategy: ScalarPreferScraper, ArrayStrategy: ArrayReplace}},
		{Version: Version1, VideoOperation: VideoOperationRenameFile, NFOOutput: NFOOutputSkip, MediaPolicy: MediaPolicySkip},
	} {
		n, err := Normalize(p)
		require.True(t, err == nil && (p.VideoOperation != VideoOperationRenameFile || n.Merge == nil))
	}
	for _, bad := range []*Plan{
		Default(VideoOperationOrganize, ""),
		{Version: 1, VideoOperation: VideoOperationLeaveInPlace, NFOOutput: NFOOutputSkip, MediaPolicy: MediaPolicySkip, Merge: &MergePolicy{ScalarStrategy: ScalarPreferNFO, ArrayStrategy: ArrayMerge}},
		{Version: 1, VideoOperation: VideoOperationMetadataArtwork, NFOOutput: NFOOutputSkip, MediaPolicy: MediaPolicySkip},
		{Version: 1, VideoOperation: VideoOperationOrganize, Destination: "/dest", NFOOutput: NFOOutputWrite, MediaPolicy: MediaPolicyReplace},
		{VideoOperation: VideoOperationOrganize, Destination: "/dest", NFOOutput: NFOOutputWrite, MediaPolicy: MediaPolicyMissing},
		{Version: 2, VideoOperation: VideoOperationOrganize, Destination: "/dest", NFOOutput: NFOOutputWrite, MediaPolicy: MediaPolicyMissing},
		{Version: 1, VideoOperation: "unknown", NFOOutput: NFOOutputWrite, MediaPolicy: MediaPolicyMissing},
		{Version: 1, VideoOperation: VideoOperationLeaveInPlace, Merge: &MergePolicy{ScalarStrategy: ScalarFillMissingOnly, ArrayStrategy: ArrayReplace, SourcePreset: PresetGapFill}},
		{Version: 1, VideoOperation: VideoOperationLeaveInPlace, Merge: &MergePolicy{SourcePreset: Preset("unknown")}},
	} {
		_, err := Normalize(bad)
		assert.Error(t, err)
	}
	for _, bad := range []*Plan{
		nil,
		{Version: Version1, VideoOperation: VideoOperationRenameFile, Destination: "/dest", NFOOutput: NFOOutputWrite, MediaPolicy: MediaPolicyMissing},
		{Version: Version1, VideoOperation: VideoOperationOrganize, Destination: "/dest", NFOOutput: "bad", MediaPolicy: MediaPolicyMissing},
		{Version: Version1, VideoOperation: VideoOperationOrganize, Destination: "/dest", NFOOutput: NFOOutputWrite, MediaPolicy: "bad"},
		{Version: Version1, VideoOperation: VideoOperationLeaveInPlace, NFOOutput: NFOOutputWrite, MediaPolicy: MediaPolicyMissing},
		{Version: Version1, VideoOperation: VideoOperationLeaveInPlace, NFOOutput: NFOOutputWrite, MediaPolicy: MediaPolicyMissing, Merge: &MergePolicy{ScalarStrategy: "bad", ArrayStrategy: ArrayMerge}},
		{Version: Version1, VideoOperation: VideoOperationLeaveInPlace, NFOOutput: NFOOutputWrite, MediaPolicy: MediaPolicyMissing, Merge: &MergePolicy{ScalarStrategy: ScalarPreferNFO, ArrayStrategy: "bad"}},
		{Version: Version1, VideoOperation: VideoOperationOrganize, Destination: "/dest", NFOOutput: NFOOutputWrite, MediaPolicy: MediaPolicyMissing, Merge: &MergePolicy{ScalarStrategy: ScalarPreferNFO, ArrayStrategy: ArrayMerge}},
	} {
		assert.Error(t, Validate(bad))
	}
	for _, tc := range []struct {
		p Preset
		s ScalarStrategy
		a ArrayStrategy
	}{{PresetConservative, ScalarPreserveExisting, ArrayMerge}, {PresetGapFill, ScalarFillMissingOnly, ArrayMerge}, {PresetAggressive, ScalarPreferScraper, ArrayReplace}} {
		s, a, err := PresetStrategies(tc.p)
		require.True(t, err == nil && s == tc.s && a == tc.a)
	}
	_, _, err = PresetStrategies(Preset("unknown"))
	assert.Error(t, err)
}

func TestVideoCollisionPolicyCompatibilityAndSeparation(t *testing.T) {
	var legacy Plan
	require.NoError(t, json.Unmarshal([]byte(`{"version":1,"video_operation":"organize","destination":"/output","nfo_output":"write","media_policy":"missing"}`), &legacy))
	p, err := Project(&legacy)
	require.True(t, err == nil && p.VideoCollisionPolicy == videocollision.Fail)
	for _, policy := range []videocollision.Policy{"", videocollision.Fail, videocollision.Skip, videocollision.Replace, "keep-both", "REPLACE"} {
		plan := Default(VideoOperationOrganize, "/output")
		plan.VideoCollisionPolicy = policy
		before := *plan
		err := Validate(plan)
		require.Equal(t, before, *plan)
		if policy == "keep-both" || policy == "REPLACE" {
			require.ErrorContains(t, err, "invalid video_collision_policy")
			_, err = Project(plan)
			require.Error(t, err)
		} else if require.NoError(t, err); policy != "" {
			proj, err := Project(plan)
			require.True(t, err == nil && proj.VideoCollisionPolicy == policy && !proj.OverwriteExistingMedia)
		}
	}
}
