package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ringsaturn/tzf"
)

func TestSearchHandlerUTF8(t *testing.T) {
	var err error
	finder, err = tzf.NewDefaultFinder()
	if err != nil {
		t.Fatal(err)
	}
	db, err := OpenIndex(newTestIndex(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	w := httptest.NewRecorder()
	searchHandler(NewIndex(db))(w, httptest.NewRequest(http.MethodGet, "/search?q=zurich", nil))

	if ct := w.Header().Get("Content-Type"); ct != "application/json; charset=utf-8" {
		t.Fatalf("Content-Type = %q, want application/json; charset=utf-8", ct)
	}
	// Body must carry the real UTF-8 ü (0xC3 0xBC), not \u-escaped or mojibake.
	if !bytes.Contains(w.Body.Bytes(), []byte("Zürich")) {
		t.Fatalf("body lacks UTF-8 'Zürich': %s", w.Body.String())
	}
	var got []Feature
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) == 0 || got[0].Name != "Zürich" {
		t.Fatalf("first result = %+v, want name Zürich", got)
	}
}

func TestTimezoneHandler(t *testing.T) {
	var err error
	finder, err = tzf.NewDefaultFinder()
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/timezone?lat=47.37&lon=8.54", nil)
	w := httptest.NewRecorder()
	timezoneHandler(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", w.Code, w.Body.String())
	}
	var got map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["timezone"] != "Europe/Zurich" {
		t.Fatalf("timezone = %q, want Europe/Zurich", got["timezone"])
	}
}

func TestIndexHandler(t *testing.T) {
	w := httptest.NewRecorder()
	indexHandler(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if w.Code != http.StatusOK || w.Body.Len() == 0 {
		t.Fatalf("GET / = %d, len=%d, want 200 with body", w.Code, w.Body.Len())
	}
	w = httptest.NewRecorder()
	indexHandler(w, httptest.NewRequest(http.MethodGet, "/nope", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("GET /nope = %d, want 404", w.Code)
	}
}

func TestAllowedOrigin(t *testing.T) {
	ok := []string{
		"https://app.rsp.li", "https://rsp.li", "https://a.b.pascalspoerri.ch",
		"https://x.spoerri.dev", "http://localhost:3000", "http://localhost",
	}
	bad := []string{
		"", "null", "https://evil.com", "https://rsp.li.evil.com",
		"https://notrsp.li", "https://spoerri.dev.attacker.com",
	}
	for _, o := range ok {
		if !allowedOrigin(o) {
			t.Errorf("allowedOrigin(%q) = false, want true", o)
		}
	}
	for _, o := range bad {
		if allowedOrigin(o) {
			t.Errorf("allowedOrigin(%q) = true, want false", o)
		}
	}
}

func TestLatlonRejectsGarbage(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/timezone?lat=abc&lon=8.54", nil)
	if _, _, err := latlon(req); err == nil {
		t.Fatal("expected error for non-numeric lat")
	}
	req = httptest.NewRequest(http.MethodGet, "/timezone?lat=200&lon=8.54", nil)
	if _, _, err := latlon(req); err == nil {
		t.Fatal("expected error for out-of-range lat")
	}
	req = httptest.NewRequest(http.MethodGet, "/timezone?lat=NaN&lon=8.54", nil)
	if _, _, err := latlon(req); err == nil {
		t.Fatal("expected error for NaN lat")
	}
}

func TestSpatialParamsRejectNaN(t *testing.T) {
	if _, err := parseLonLat("NaN,47"); err == nil {
		t.Fatal("expected error for NaN center")
	}
	if _, err := parseBBox("NaN,46,9,48"); err == nil {
		t.Fatal("expected error for NaN bbox")
	}
}

func TestSearchHandlerLimitsAndEmpty(t *testing.T) {
	var err error
	if finder, err = tzf.NewDefaultFinder(); err != nil {
		t.Fatal(err)
	}
	db, err := OpenIndex(newTestIndex(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	h := gzipped(searchHandler(NewIndex(db)))
	get := func(target string, gz bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, target, nil)
		if gz {
			r.Header.Set("Accept-Encoding", "gzip")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if w := get("/search?q=a+a+a+a+a+a+a+a+a", false); w.Code != http.StatusBadRequest {
		t.Errorf("9 tokens: status %d, want 400", w.Code)
	}
	if w := get("/search?q="+strings.Repeat("x", 201), false); w.Code != http.StatusBadRequest {
		t.Errorf("201 bytes: status %d, want 400", w.Code)
	}
	for _, q := range []string{"%20%20", "nosuchplacexyz"} {
		if w := get("/search?q="+q, false); strings.TrimSpace(w.Body.String()) != "[]" {
			t.Errorf("q=%s: body %q, want []", q, w.Body.String())
		}
	}
	w := get("/search?q=zurich", true)
	if w.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("no gzip encoding: %v", w.Header())
	}
	zr, err := gzip.NewReader(w.Body)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := io.ReadAll(zr); !bytes.Contains(b, []byte("Zürich")) {
		t.Errorf("gzip body lacks Zürich: %s", b)
	}
	if get("/search?q=zurich", false).Header().Get("Content-Encoding") != "" {
		t.Error("gzip sent to a client that did not ask for it")
	}
}

func TestPresentNoCountryForContinent(t *testing.T) {
	c := Feature{Name: "Europe", Type: "continent", Lat: 51, Lon: 10}
	v := Feature{Name: "Dorf", Type: "village", Lat: 51, Lon: 10}
	c.Timezone, v.Timezone = "Europe/Berlin", "Europe/Berlin"
	tzCountry = zoneCountry()
	present(&c, "")
	present(&v, "")
	if c.Country != "" || v.Country != "DE" {
		t.Errorf("continent country %q (want none), village %q (want DE)", c.Country, v.Country)
	}
}

func TestMatchOf(t *testing.T) {
	munich := Feature{Name: "München", Type: "city", Names: map[string]string{"en": "Munich", "fr": "Munich", "it": "Monaco di Baviera"}}
	zrh := Feature{Name: "Flughafen Zürich", Type: "poi", Names: map[string]string{"iata": "ZRH", "en": "Zurich Airport"}}
	for _, c := range []struct {
		f     Feature
		q     string
		field string
		value string
		langs int
	}{
		{munich, "münch", "name", "München", 0},
		{munich, "munich", "names", "Munich", 2},
		{munich, "monaco", "names", "Monaco di Baviera", 1},
		{zrh, "zrh", "iata", "ZRH", 0},
		{munich, "munich germany", "names", "Munich", 2},
		{zrh, "zurich airport", "names", "Zurich Airport", 1},
		{Feature{Name: "8001", Type: "postcode", Locality: "Zürich"}, "8001 zürich", "postcode", "8001", 0},
		{Feature{Name: "Bahnhofstrasse 1", Type: "address", Locality: "Zürich"}, "bahnhofstrasse 1 zurich", "name", "Bahnhofstrasse 1", 0},
	} {
		m := matchOf(&c.f, c.q)
		if m == nil || m.Field != c.field || m.Value != c.value || len(m.Langs) != c.langs {
			t.Errorf("%q on %s: got %+v, want %s %q with %d langs", c.q, c.f.Name, m, c.field, c.value, c.langs)
		}
	}
	if m := matchOf(&munich, "berlin germany"); m != nil {
		t.Errorf("no value matches: got %+v", m)
	}
}

// The spec is hand-written: fail when a Feature field or a type is missing
// from it, the two places it would otherwise drift.
func TestOpenAPI(t *testing.T) {
	var spec struct {
		Paths      map[string]any
		Components struct {
			Schemas map[string]struct {
				Properties map[string]struct{ Enum []string }
			}
		}
	}
	if err := json.Unmarshal(openAPI, &spec); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/search", "/reverse", "/nearby", "/timezone", "/boundary", "/version", "/openapi.json", "/docs"} {
		if spec.Paths[p] == nil {
			t.Errorf("path %s missing", p)
		}
	}
	b, _ := json.Marshal(Feature{Name: "x", NameEn: "x", Names: map[string]string{"a": "b"}, Country: "x", CountryName: "x",
		Locality: "x", Matched: &Match{}, Postcode: "x", Boundary: "x", Admin: []AdminArea{{}}, PlaceName: "x", Wikidata: "x", OSM: "x",
		Timezone: "x", DistanceM: 1, Zoom: 1, BBox: &[4]float64{}})
	var fields map[string]any
	json.Unmarshal(b, &fields)
	props := spec.Components.Schemas["Feature"].Properties
	for k := range fields {
		if _, ok := props[k]; !ok {
			t.Errorf("Feature.%s missing from the spec", k)
		}
	}
	enum := map[string]bool{}
	for _, v := range props["type"].Enum {
		enum[v] = true
	}
	for typ := range typeZoom {
		if !enum[typ] {
			t.Errorf("type %s missing from the spec", typ)
		}
	}
}
