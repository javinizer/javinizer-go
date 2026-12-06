package offline

import (
	"bytes"
	"errors"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/actresscache"
	"github.com/javinizer/javinizer-go/internal/actresscache/artifactstore"
	"github.com/javinizer/javinizer-go/internal/actresscache/sources/r18dump"
)

func TestDefaultLimitsMatchAndValidate(t *testing.T) {
	limits := DefaultLimits()
	if limits.Source.Output != limits.Store.Artifact || limits.Source.MaxInputBytes != limits.Store.MaxSourceBytes || limits.Source.MaxRows != limits.Store.MaxSourceRows {
		t.Fatal("converter and store limits diverged")
	}
	store, err := artifactstore.Open(t.TempDir(), limits.Store)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	snapshot, _, err := r18dump.Convert(t.Context(), strings.NewReader("COPY public.derived_actress (id,name_romaji) FROM stdin;\nfixture\tSynthetic Name\n\\.\n"), actresscache.Provenance{
		SourceURL: "https://r18.dev/dump", ParserRevision: "test", ObservedAt: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC),
	}, limits.Source)
	if err != nil || snapshot == nil {
		t.Fatalf("finite defaults invalid: %v", err)
	}
	limits.Store.Artifact.MaxBytes = 0
	if DefaultLimits().Store.Artifact.MaxBytes == 0 {
		t.Fatal("mutating returned limits changed future defaults")
	}
}

func TestLoadViewAndPresentationURL(t *testing.T) {
	if _, err := LoadView(t.Context(), "relative/path"); err == nil {
		t.Fatal("expected relative directory to fail")
	}
	dir := t.TempDir()
	if _, err := LoadView(t.Context(), dir); !errors.Is(err, artifactstore.ErrEmpty) {
		t.Fatalf("expected ErrEmpty on empty dir, got %v", err)
	}
	if runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
		limits := DefaultLimits()
		store, err := artifactstore.Open(dir, limits.Store)
		if err != nil {
			t.Fatal(err)
		}
		snapshot, receipt, err := r18dump.Convert(t.Context(), strings.NewReader("COPY public.derived_actress (id,name_romaji) FROM stdin;\nfixture\tSynthetic Name\n\\.\n"), actresscache.Provenance{
			SourceURL: "https://r18.dev/dump", ParserRevision: "test", ObservedAt: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC),
		}, limits.Source)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.Publish(t.Context(), bytes.NewReader(snapshot.Bytes()), receipt); err != nil {
			t.Fatal(err)
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
		view, err := LoadView(t.Context(), dir)
		if err != nil || view.Snapshot == nil || view.Snapshot.Digest() != snapshot.Digest() {
			t.Fatalf("unexpected view: %+v err=%v", view, err)
		}
	}

	if got := PresentationURL("https://user:pass@r18.dev/dump?token=1#frag"); got != "https://r18.dev/dump" {
		t.Fatalf("unexpected sanitized URL: %q", got)
	}
	if got := PresentationURL("javascript:alert(1)"); got != "" {
		t.Fatalf("expected non-http scheme rejected, got %q", got)
	}
	if got := PresentationURL("://bad"); got != "" {
		t.Fatalf("expected parse error rejected, got %q", got)
	}
}
