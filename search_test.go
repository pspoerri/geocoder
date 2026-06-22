package main

import "testing"

func TestFtsQuery(t *testing.T) {
	if got := ftsQuery("zurich bahnhofstr"); got != `"zurich"* "bahnhofstr"*` {
		t.Fatalf("ftsQuery = %q", got)
	}
	if got := ftsQuery("   "); got != "" {
		t.Fatalf("empty query should yield empty MATCH, got %q", got)
	}
	// A double-quote in input must be escaped, not break the MATCH syntax.
	if got := ftsQuery(`a"b`); got != `"a""b"*` {
		t.Fatalf("ftsQuery escape = %q", got)
	}
}

func TestSearchRanksCityOverStreet(t *testing.T) {
	path := newTestIndex(t)
	db, err := OpenIndex(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	res, err := Search(db, "zurich", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(res) == 0 {
		t.Fatal("no results for 'zurich'")
	}
	// City (importance 0.95) must outrank the street (0.15).
	if res[0].Type != "city" {
		t.Fatalf("top result type = %q, want city", res[0].Type)
	}
}

// Prefix/partial cases MUST pass with the single unicode61 index. Mid-word
// typos are KNOWN-DEFERRED (Task 3b) and not asserted here.
func TestSearchPrefixRecall(t *testing.T) {
	path := newTestIndex(t)
	db, err := OpenIndex(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{"zur", "zerm", "bahnhof"} {
		res, err := Search(db, q, 5)
		if err != nil {
			t.Fatal(err)
		}
		if len(res) == 0 {
			t.Fatalf("expected prefix recall for %q", q)
		}
	}
}
