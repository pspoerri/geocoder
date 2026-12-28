package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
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
	if got["attribution"] == "" {
		t.Error("no attribution")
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
	for _, f := range []*Feature{&c, &v} {
		if err := present(t.Context(), f, ""); err != nil {
			t.Fatal(err)
		}
	}
	if c.Attribution == "" || v.Attribution == "" {
		t.Error("no attribution")
	}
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
		{Feature{Name: "北京市", Names: map[string]string{"fr": "Pékin", "es": "Pekín", "pl": "Pekin"}}, "pekin", "names", "Pekin", 1}, // fold tie: smallest, not map order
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
		Timezone: "x", DistanceM: new(float64), Zoom: 1, BBox: &[4]float64{}, Attribution: attribution})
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
	adminTypes := spec.Components.Schemas["AdminArea"].Properties["type"].Enum
	for level := 2; level <= 8; level++ {
		if typ := levelType(level); !slices.Contains(adminTypes, typ) {
			t.Errorf("admin type %s missing from the spec", typ)
		}
	}
}

// alt_name/official_name are searchable and count as exact (Lac Léman is
// only an alt_name of "Le Léman"), and a search shows the name it was asked
// for unless ?lang= picks one.
func TestAltNamesAndMatchedName(t *testing.T) {
	var err error
	if finder, err = tzf.NewDefaultFinder(); err != nil {
		t.Fatal(err)
	}
	leman, ok := namedFeature(map[string]string{
		"name": "Le Léman", "name:en": "Lake Geneva", "name:de": "Genfersee", "name:fr": "Le Léman",
		"alt_name": "Lac Léman;Lac de Genève", "alt_name:fr": "Lac Léman;Lac de Genève",
		"alt_name:en": "Lake Leman", "official_name": "Le Léman", // == name: dropped
	}, "water", 46.45, 6.55, "r332617")
	if !ok {
		t.Fatal("no feature")
	}
	if want := []string{"Lac Léman", "Lac de Genève", "Lake Leman"}; !slices.Equal(leman.AltNames, want) {
		t.Fatalf("AltNames = %q, want %q", leman.AltNames, want)
	}
	leman.Importance = 0.68
	db := indexOf(t, []Feature{
		{Name: "Lac Leman", Type: "water", Lat: 47.0, Lon: -73.0, Importance: 0.25, OSM: "n1"},
		{Name: "Lake Geneva", Type: "town", Lat: 42.59, Lon: -88.43, Importance: 0.86, OSM: "n2"},
		leman,
	})
	get := func(q string) []Feature {
		w := httptest.NewRecorder()
		searchHandler(NewIndex(db))(w, httptest.NewRequest(http.MethodGet, "/search?"+q, nil))
		var got []Feature
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := get("q=lac+l%C3%A9man"); len(got) == 0 || got[0].OSM != "r332617" || got[0].Name != "Lac Léman" || got[0].Matched.Field != "alt_name" {
		t.Errorf("lac léman: top = %+v, want r332617 shown as Lac Léman", got)
	}
	got := get("q=lake+geneva")
	i := slices.IndexFunc(got, func(f Feature) bool { return f.OSM == "r332617" })
	if i < 0 || got[i].Name != "Lake Geneva" || !strings.HasPrefix(got[i].PlaceName, "Lake Geneva") {
		t.Errorf("lake geneva: lake = %+v, want shown as Lake Geneva", got)
	}
	if got := get("q=lake+geneva&lang=de"); !slices.ContainsFunc(got, func(f Feature) bool { return f.Name == "Genfersee" }) {
		t.Errorf("lang=de must win over the matched name: %+v", got)
	}
	if got := get("q=lake+gen"); slices.ContainsFunc(got, func(f Feature) bool { return f.Name == "Lake Geneva" && f.OSM == "r332617" }) {
		t.Errorf("a prefix hit must keep the local name: %+v", got)
	}
	// The stored key is not a language, so it never surfaces in names.
	if got := get("q=lac+l%C3%A9man"); got[0].Names[altNamesKey] != "" {
		t.Errorf("names leaked %q", altNamesKey)
	}
}

func TestMetrics(t *testing.T) {
	metrics.requests, metrics.latency, metrics.clients = map[[3]string]uint64{}, map[string]*latency{}, map[string]bool{}
	h := instrumented(cors(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/search" {
			http.NotFound(w, r)
		}
	})))
	for _, c := range []struct{ path, origin, ua string }{
		{"/search?q=x", "https://map.pascalspoerri.ch", ""},
		{"/search?q=y", "", ""},
		{"/wp-login.php", "https://evil.example", ""},
		{"/", "", "kube-probe/1.31"}, // readiness, not usage
	} {
		r := httptest.NewRequest(http.MethodGet, c.path, nil)
		if c.origin != "" {
			r.Header.Set("Origin", c.origin)
		}
		r.Header.Set("User-Agent", c.ua)
		h.ServeHTTP(httptest.NewRecorder(), r)
	}
	for i := range maxClients + 5 { // made-up subdomains must not grow the series without bound
		r := httptest.NewRequest(http.MethodGet, "/search?q=z", nil)
		r.Header.Set("Origin", fmt.Sprintf("https://a%d.rsp.li", i))
		h.ServeHTTP(httptest.NewRecorder(), r)
	}
	if n := len(metrics.clients); n != maxClients {
		t.Errorf("%d client labels, want the cap %d", n, maxClients)
	}
	w := httptest.NewRecorder()
	metricsHandler(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := w.Body.String()
	for _, want := range []string{
		`geocoder_requests_total{path="/search",code="200",client="map.pascalspoerri.ch"} 1`,
		`geocoder_requests_total{path="/search",code="200",client="none"} 1`,
		`geocoder_requests_total{path="other",code="404",client="other"} 1`,
		`geocoder_request_duration_seconds_count{path="/search"} 27`,
		`geocoder_requests_total{path="/search",code="200",client="other"} 6`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics lack %s\n%s", want, body)
		}
	}
	if strings.Contains(body, `path="/",`) {
		t.Errorf("readiness probe counted:\n%s", body)
	}
}
