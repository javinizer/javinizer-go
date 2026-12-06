package models

import "testing"

func TestActressCastVersionCanonicalizesOrderAndFields(t *testing.T) {
	actresses := []Actress{
		{ID: 2, DMMID: 20, FirstName: "Beta", LastName: "Actress", NameKey: "beta-actress"},
		{ID: 1, DMMID: 10, FirstName: "Alpha", LastName: "Actress", NameKey: "alpha-actress"},
		{ID: 1, DMMID: 11, FirstName: "Alpha", LastName: "Other", NameKey: "alpha-other"},
	}
	reordered := []Actress{actresses[2], actresses[0], actresses[1]}
	version := ActressCastVersion(actresses)
	if got := ActressCastVersion(reordered); got != version {
		t.Fatalf("reordered actresses changed cast version: got %q want %q", got, version)
	}
	if actresses[0].ID != 2 {
		t.Fatalf("ActressCastVersion mutated input order")
	}
	changed := append([]Actress(nil), actresses...)
	changed[0].ThumbURL = "https://example.invalid/changed.jpg"
	if got := ActressCastVersion(changed); got == version {
		t.Fatalf("cast field change did not change version: %q", got)
	}
}

func TestActressCastVersionTieBreakingDelimiterAndFullFields(t *testing.T) {
	a := Actress{ID: 1, DMMID: 10, FirstName: "ab", LastName: "c"}
	b := Actress{ID: 1, DMMID: 10, FirstName: "a", LastName: "bc"}
	if got1, got2 := ActressCastVersion([]Actress{a, b}), ActressCastVersion([]Actress{b, a}); got1 != got2 {
		t.Fatalf("delimiter collision broke order invariance: %q vs %q", got1, got2)
	}

	c := Actress{ID: 1, DMMID: 10, FirstName: "Same", LastName: "Name", ThumbURL: "https://a.invalid/1.jpg", Aliases: "x", Origin: "dmm", Verified: false}
	d := Actress{ID: 1, DMMID: 10, FirstName: "Same", LastName: "Name", ThumbURL: "https://b.invalid/2.jpg", Aliases: "y", Origin: "r18dev", Verified: true}
	if got1, got2 := ActressCastVersion([]Actress{c, d}), ActressCastVersion([]Actress{d, c}); got1 != got2 {
		t.Fatalf("extra field differences broke order invariance: %q vs %q", got1, got2)
	}
}
