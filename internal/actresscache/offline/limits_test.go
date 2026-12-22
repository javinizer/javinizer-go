package offline

import (
	"bytes"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/actresscache"
	"github.com/javinizer/javinizer-go/internal/actresscache/artifactstore"
	"github.com/javinizer/javinizer-go/internal/actresscache/sources/r18dump"
	"github.com/stretchr/testify/require"
)

func TestOfflineLimitsLoadViewAndPresentationURL(t *testing.T) {
	l := DefaultLimits()
	require.Equal(t, l.Store.Artifact, l.Source.Output)
	l.Store.Artifact.MaxBytes = 0
	require.NotZero(t, DefaultLimits().Store.Artifact.MaxBytes)
	_, err := LoadView(t.Context(), "relative/path")
	require.Error(t, err)
	dir := t.TempDir()
	_, err = LoadView(t.Context(), dir)
	require.ErrorIs(t, err, artifactstore.ErrEmpty)
	if runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
		l = DefaultLimits()
		store, err := artifactstore.Open(dir, l.Store)
		require.NoError(t, err)
		snap, receipt, err := r18dump.Convert(t.Context(), strings.NewReader("COPY public.derived_actress (id,name_romaji) FROM stdin;\nfixture\tSynthetic Name\n\\.\n"), actresscache.Provenance{SourceURL: "https://r18.dev/dump", ParserRevision: "test", ObservedAt: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)}, l.Source)
		require.NoError(t, err)
		_, err = store.Publish(t.Context(), bytes.NewReader(snap.Bytes()), receipt)
		require.NoError(t, err)
		require.NoError(t, store.Close())
		view, err := LoadView(t.Context(), dir)
		require.NoError(t, err)
		require.Equal(t, snap.Digest(), view.Snapshot.Digest())
	}
	require.Equal(t, "https://r18.dev/dump", PresentationURL("https://user:pass@r18.dev/dump?token=1#frag"))
	require.Empty(t, PresentationURL("javascript:alert(1)"))
	require.Empty(t, PresentationURL("://bad"))
}
