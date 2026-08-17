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

func TestZoneCountry(t *testing.T) {
	zc := zoneCountry()
	for tz, want := range map[string]string{
		"Europe/Zurich":  "CH",
		"Europe/Vaduz":   "LI",
		"Europe/Vatican": "VA",
		"Etc/GMT+3":      "", // ocean → no country
	} {
		if got := zc[tz]; got != want {
			t.Errorf("zoneCountry[%q] = %q, want %q", tz, got, want)
		}
	}
	if len(zc) < 300 {
		t.Errorf("zoneCountry has %d zones, expected several hundred", len(zc))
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
		{Name: "Anchor", Type: "poi", Lat: 47.37, Lon: 8.54, Country: "CH"}, // tagged → unchanged
		{Name: "Cafe", Type: "poi", Lat: 47.371, Lon: 8.541},                // Zurich → CH via timezone
		// The Gornergrat regression: Swiss summit whose 0.1° cell is dominated
		// by Italian-tagged features. Majority vote said IT; timezone says CH.
		{Name: "Gornergrat", Type: "poi", Lat: 45.9833, Lon: 7.7832},
		{Name: "RifugioA", Type: "poi", Lat: 45.955, Lon: 7.79, Country: "IT"},
		{Name: "RifugioB", Type: "poi", Lat: 45.96, Lon: 7.785, Country: "IT"},
		// Italian enclave inside Switzerland: timezone polygons resolve it.
		{Name: "Campione", Type: "poi", Lat: 45.97, Lon: 8.97},
		{Name: "Lugano", Type: "poi", Lat: 46.0037, Lon: 8.9511, Country: "CH"},
		// Ocean (Etc/* zone → no tz country): falls back to neighbour cells.
		{Name: "Buoy", Type: "poi", Lat: 30.05, Lon: -40.05, Country: "PT"},
		{Name: "OceanNearBuoy", Type: "poi", Lat: 30.0, Lon: -40.0},
		{Name: "OceanRemote", Type: "poi", Lat: -45.0, Lon: -130.0}, // nothing anywhere → stays empty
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
	for name, want := range map[string]string{
		"Anchor":        "CH",
		"Cafe":          "CH",
		"Gornergrat":    "CH",
		"Campione":      "IT",
		"OceanNearBuoy": "PT",
		"OceanRemote":   "",
	} {
		if got(name) != want {
			t.Errorf("%s country = %q, want %q", name, got(name), want)
		}
	}
}

// Country codes resolve to display names in the caller's language, sourced
// from the index's own place=country features.
func TestCountryNamesLocalized(t *testing.T) {
	db := indexOf(t, []Feature{
		{Name: "Schweiz/Suisse/Svizzera/Svizra", Type: "country", Lat: 46.8, Lon: 8.2, Importance: 1.0,
			Country: "CH", Names: map[string]string{"en": "Switzerland", "fr": "Suisse"}},
	})
	if err := CreateAttributeIndexes(db); err != nil {
		t.Fatal(err)
	}
	m, err := LoadCountryNames(NewIndex(db))
	if err != nil {
		t.Fatal(err)
	}
	old := countryNames
	countryNames = m
	defer func() { countryNames = old }()

	f := Feature{Name: "Zermatt", Country: "CH"}
	localize(&f, "fr")
	if f.CountryName != "Suisse" {
		t.Fatalf("lang=fr country = %q, want Suisse", f.CountryName)
	}
	f = Feature{Name: "Zermatt", Country: "CH"}
	localize(&f, "") // no lang → English fallback
	f.setPlaceName()
	if f.CountryName != "Switzerland" || f.PlaceName != "Zermatt, Switzerland" {
		t.Fatalf("default country = %q, place %q", f.CountryName, f.PlaceName)
	}
	f = Feature{Name: "Unknown", Country: "XX"} // no entry → code stays
	localize(&f, "en")
	f.setPlaceName()
	if f.CountryName != "" || f.PlaceName != "Unknown, XX" {
		t.Fatalf("unmapped country: name %q place %q", f.CountryName, f.PlaceName)
	}
}
