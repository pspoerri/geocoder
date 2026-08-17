package main

import (
	"context"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestBuildAndSearchMonaco(t *testing.T) {
	if _, err := exec.LookPath("osmium"); err != nil {
		t.Skip("osmium not installed; skipping integration test")
	}
	dir := t.TempDir()
	raw := filepath.Join(dir, "monaco.osm.pbf")

	// Fetch the smallest real extract.
	resp, err := http.Get("https://download.geofabrik.de/europe/monaco-latest.osm.pbf")
	if err != nil || resp.StatusCode != 200 {
		t.Skipf("cannot download Monaco extract: %v", err)
	}
	out, err := os.Create(raw)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := out.ReadFrom(resp.Body); err != nil {
		t.Fatal(err)
	}
	out.Close()
	resp.Body.Close()

	located := filepath.Join(dir, "located.osm.pbf")
	if err := exec.Command("osmium", "add-locations-to-ways", raw, "-o", located).Run(); err != nil {
		t.Fatalf("osmium add-locations-to-ways: %v", err)
	}

	idx := filepath.Join(dir, "monaco.sqlite")
	db, err := OpenIndex(idx)
	if err != nil {
		t.Fatal(err)
	}
	if err := CreateSchema(db); err != nil {
		t.Fatal(err)
	}
	var feats []Feature
	if err := extract(located, func(f Feature) { feats = append(feats, f) }); err != nil {
		t.Fatal(err)
	}
	if len(feats) == 0 {
		t.Fatal("extracted zero features from Monaco")
	}
	if err := InsertFeatures(db, feats); err != nil {
		t.Fatal(err)
	}
	if err := PopulateFTS(db); err != nil {
		t.Fatal(err)
	}
	if err := PopulateRtree(db); err != nil {
		t.Fatal(err)
	}

	res, err := Search(context.Background(), NewIndex(db), SearchQuery{Text: "monaco", Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) == 0 {
		t.Fatal("no search results for 'monaco'")
	}

	// Reverse a point inside Monaco → some nearby named feature.
	rev, err := Reverse(context.Background(), NewIndex(db), 43.7384, 7.4246, nil)
	if err != nil {
		t.Fatal(err)
	}
	if rev == nil {
		t.Fatal("reverse found no feature inside Monaco")
	}
	db.Close()
}
