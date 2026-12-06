package actressmetadata

import (
	"bytes"
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/javinizer/javinizer-go/internal/actresscache"
)

func limits() actresscache.Limits {
	return actresscache.Limits{MaxBytes: 100000, MaxRecordBytes: 10000, MaxRecords: 100, MaxStringBytes: 1000, MaxTotalStringBytes: 100000, MaxAliases: 10, MaxExternalIDs: 10, MaxTokensPerRecord: 200}
}

func fixture(t *testing.T) *actresscache.Snapshot {
	t.Helper()
	data, err := os.ReadFile("../actresscache/testdata/evidence-v1.ndjson")
	if err != nil {
		t.Fatal(err)
	}
	s, err := actresscache.Decode(context.Background(), bytes.NewReader(data), limits())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func provider(t *testing.T, s *actresscache.Snapshot, source string) *SnapshotProvider {
	t.Helper()
	p, err := NewSnapshotProvider(s, source)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func claim(value string) Query {
	return Query{Claim: &actresscache.ExternalID{Namespace: "dmm", Value: value}}
}

func ref(source, id string) Query { return Query{Reference: &Reference{Source: source, ID: id}} }

func TestPinnedSnapshotAndCopies(t *testing.T) {
	ctx := context.Background()
	old := fixture(t)
	var store actresscache.Store
	if _, err := store.Replace(ctx, bytes.NewReader(old.Bytes()), limits()); err != nil {
		t.Fatal(err)
	}
	p := provider(t, store.Current(), "fixture_a")
	empty, err := actresscache.Build(ctx, nil, limits())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.Replace(ctx, bytes.NewReader(empty.Bytes()), limits()); err != nil {
		t.Fatal(err)
	}
	result, err := p.LookupEvidence(ctx, ref("fixture_a", "actor-1"))
	if err != nil || result.Outcome != Available || result.SnapshotDigest != old.Digest() {
		t.Fatalf("%+v %v", result, err)
	}
	result.Evidence.Metadata.Aliases[0] = "changed"
	again, _ := p.LookupEvidence(ctx, ref("fixture_a", "actor-1"))
	if again.Evidence.Metadata.Aliases[0] == "changed" {
		t.Fatal("mutable snapshot")
	}
	refreshed, _ := provider(t, store.Current(), "fixture_a").LookupEvidence(ctx, ref("fixture_a", "actor-1"))
	if refreshed.Outcome != Unmatched || refreshed.SnapshotDigest == old.Digest() {
		t.Fatal(refreshed)
	}
	missing, _ := provider(t, nil, "fixture_a").LookupEvidence(ctx, claim("7"))
	if missing.Outcome != NoSnapshot || missing.SnapshotDigest != "" {
		t.Fatal(missing)
	}
}

func TestAmbiguousClaimAndR18DevProvider(t *testing.T) {
	s := fixture(t)
	res, err := provider(t, s, "fixture_a").LookupEvidence(context.Background(), claim("7"))
	if err != nil || res.Outcome != Ambiguous || res.Evidence != nil {
		t.Fatalf("%+v %v", res, err)
	}
	r18 := NewR18DevSnapshotProvider(s)
	if r18.source != R18DevSource {
		t.Fatalf("unexpected source: %s", r18.source)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := r18.LookupEvidence(ctx, claim("7")); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestDigitsAndNamesAreNotAuthority(t *testing.T) {
	records := fixture(t).Records()[:1]
	records[0].Source = "r18dev"
	records[0].SourceID = "7"
	records[0].ExternalIDs = nil
	s, err := actresscache.Build(context.Background(), records, limits())
	if err != nil {
		t.Fatal(err)
	}
	p := provider(t, s, "r18dev")
	for _, q := range []Query{claim("7"), ref("dmm", "7"), ref("r18dev", records[0].Metadata.JapaneseName)} {
		result, err := p.LookupEvidence(context.Background(), q)
		if err != nil || result.Outcome != Unmatched {
			t.Fatalf("%+v %v", result, err)
		}
	}
	exact, _ := p.LookupEvidence(context.Background(), ref("r18dev", "7"))
	if exact.Outcome != Available {
		t.Fatal(exact)
	}
	records[0].ExternalIDs = []actresscache.ExternalID{{Namespace: "dmm", Value: "07"}}
	s, err = actresscache.Build(context.Background(), records, limits())
	if err != nil {
		t.Fatal(err)
	}
	p = provider(t, s, "r18dev")
	for value, want := range map[string]Outcome{"7": Unmatched, "07": Available} {
		got, _ := p.LookupEvidence(context.Background(), claim(value))
		if got.Outcome != want {
			t.Fatal(got)
		}
	}
}

func TestValidationAndNoMovieCapability(t *testing.T) {
	for _, q := range []Query{{}, {Reference: &Reference{Source: "a", ID: "7"}, Claim: &actresscache.ExternalID{Namespace: "dmm", Value: "7"}}, {Reference: &Reference{Source: "a", ID: ""}}, {Claim: &actresscache.ExternalID{Namespace: "DMM", Value: "7"}}} {
		if _, err := provider(t, nil, "a").LookupEvidence(context.Background(), q); err == nil {
			t.Fatal("invalid query")
		}
	}
	if _, err := NewSnapshotProvider(nil, "__skip__"); err == nil {
		t.Fatal("invalid source")
	}
	typ := reflect.TypeOf((*SnapshotProvider)(nil))
	for i := 0; i < typ.NumMethod(); i++ {
		if strings.Contains(strings.ToLower(typ.Method(i).Name), "scrape") {
			t.Fatal("movie capability leaked")
		}
	}
}
