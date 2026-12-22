package videocollision

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNormalize(t *testing.T) {
	for _, policy := range []Policy{"", Fail, Skip, Replace} {
		got, err := Normalize(policy)
		require.NoError(t, err)
		require.NotEmpty(t, got)
	}
	for _, policy := range []Policy{"REPLACE", "true", "keep-both", " fail "} {
		_, err := Normalize(policy)
		require.Error(t, err)
	}
}

func TestConflictErrorActionableTextPreservesFields(t *testing.T) {
	conflict := &ConflictError{
		Code:      "video_collision_review_stale",
		Collision: Collision{SelectedSource: "/a.mp4", Source: "/in/src.mp4", Destination: "/lib/dst.mp4", SourceSize: 123, DestinationSize: 456, Kind: "destination_changed", ReviewToken: "tok"},
	}
	expected := *conflict
	text := conflict.Error()
	for _, want := range []string{conflict.Code, conflict.Collision.Source, conflict.Collision.Destination, conflict.Collision.Kind, "video destination conflict", "refresh video collision review"} {
		require.Contains(t, text, want)
	}
	require.Equal(t, expected, *conflict)
}
