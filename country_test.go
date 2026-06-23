package main

import (
	"path/filepath"
	"testing"
)

func TestNearestCountry(t *testing.T) {
	r := map[[2]int]string{{10, 10}: "CH", {12, 10}: "DE"}
	// (10,11) is one ring from (10,10) → CH; (12,10) is two rings away.
	if c := nearestCountry(r, 10, 11); c != "CH" {
		t.Fatalf("nearestCountry = %q, want CH", c)
	}
	// Nothing within ~50 cells → empty.
	if c := nearestCountry(r, 500, 500); c != "" {
		t.Fatalf("nearestCountry far away = %q, want empty", c)
	}
}

func TestFillCountry(t *testing.T) {
	db, err := OpenIndex(filepath.Join(t.TempDir(), "x.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := CreateSchema(db); err != nil {
		t.Fatal(err)
	}
	feats := []Feature{
		{Name: "Anchor", Type: "poi", Lat: 47.37, Lon: 8.54, Country: "CH"}, // tagged anchor
		{Name: "Cafe", Type: "poi", Lat: 47.371, Lon: 8.541},               // same cell → CH
		{Name: "FarPeak", Type: "poi", Lat: 47.6, Lon: 8.9},                // nearby empty cell → nearest CH
		{Name: "Remote", Type: "poi", Lat: -40, Lon: -70},                  // far from any anchor → stays empty
	}
	if err := InsertFeatures(db, feats); err != nil {
		t.Fatal(err)
	}
	if err := fillCountry(db); err != nil {
		t.Fatal(err)
	}

	got := func(name string) string {
		var c string
		if err := db.QueryRow(`SELECT country FROM features WHERE name=?`, name).Scan(&c); err != nil {
			t.Fatal(err)
		}
		return c
	}
	if got("Cafe") != "CH" {
		t.Errorf("Cafe country = %q, want CH (same cell as anchor)", got("Cafe"))
	}
	if got("FarPeak") != "CH" {
		t.Errorf("FarPeak country = %q, want CH (nearest populated cell)", got("FarPeak"))
	}
	if got("Remote") != "" {
		t.Errorf("Remote country = %q, want empty (no anchor within range)", got("Remote"))
	}
	if got("Anchor") != "CH" {
		t.Errorf("Anchor country = %q, want CH (unchanged)", got("Anchor"))
	}
}
