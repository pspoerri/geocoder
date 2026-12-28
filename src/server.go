package main

import (
	"compress/gzip"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ringsaturn/tzf"
)

// finder is set once at startup; lookups are concurrency-safe reads.
var finder tzf.F

// tzCountry (timezone → ISO country) and countryNames (ISO country →
// localized names, loaded from the index's own place=country features) are
// set once at startup; read-only afterwards.
var (
	tzCountry    map[string]string
	countryNames map[string]map[string]string
)

//go:embed index.html
var indexHTML []byte

// openAPI describes the HTTP API; hand-written, checked against the routes
// and the Feature fields by TestOpenAPI.
//
//go:embed openapi.json
var openAPI []byte

// docsHTML renders openAPI in the browser; no third-party viewer to load.
//
//go:embed docs.html
var docsHTML []byte

func serve(args []string) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	addr := fs.String("addr", ":8080", "listen address")
	indexPath := fs.String("index", "geocoder.sqlite", "index file")
	boundsPath := fs.String("boundaries", "", "boundaries file (optional); adds the admin chain to results")
	metricsAddr := fs.String("metrics-addr", "", "listen address for Prometheus /metrics (optional), apart from the public API")
	fs.Parse(args)

	var err error
	finder, err = tzf.NewDefaultFinder()
	if err != nil {
		log.Fatalf("load timezone data: %v", err)
	}

	db, err := OpenReadOnlyIndex(*indexPath)
	if err != nil {
		log.Fatalf("open index %s: %v", *indexPath, err)
	}
	boundsFile := *indexPath
	switch {
	case hasBoundaries(db.DB):
		// Embedded boundaries were built against this very index; a
		// separate file may belong to an older one.
		bounds = &boundaries{db: db.DB, base: db}
	case *boundsPath != "":
		// Optional on purpose: a missing file serves without the chain
		// instead of crash-looping the rollout.
		boundsFile = *boundsPath
		if bounds, err = openBoundaries(*boundsPath, db); err != nil {
			log.Printf("boundaries unavailable (%v); serving without the admin chain", err)
			bounds = nil
		}
	}
	if bounds != nil {
		log.Printf("boundaries from %s", boundsFile)
	}
	tzCountry = zoneCountry()
	if countryNames, err = LoadCountryNames(db); err != nil {
		log.Printf("country names unavailable (%v); labels keep ISO codes", err)
	}
	countryByName = indexCountryNames(countryNames)

	http.HandleFunc("/", indexHandler)
	version := map[string]map[string]string{"server": {"version": version}, "index": fileMeta(db.DB, *indexPath)}
	if bounds != nil {
		version["boundaries"] = fileMeta(bounds.db, boundsFile)
	}
	http.HandleFunc("/version", versionHandler(version))
	http.HandleFunc("/timezone", timezoneHandler)
	http.HandleFunc("/boundary", boundaryHandler)
	http.HandleFunc("/docs", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(docsHTML)
	})
	http.HandleFunc("/openapi.json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Write(openAPI)
	})
	http.HandleFunc("/search", searchHandler(db))
	http.HandleFunc("/reverse", reverseHandler(db))
	http.HandleFunc("/nearby", nearbyHandler(db))

	if *metricsAddr != "" {
		// Its own listener: the ingress routes only -addr, so the
		// numbers stay internal.
		go func() {
			log.Printf("metrics on %s/metrics", *metricsAddr)
			log.Fatal(http.ListenAndServe(*metricsAddr, http.HandlerFunc(metricsHandler)))
		}()
	}
	log.Printf("listening on %s", *addr)
	log.Fatal(http.ListenAndServe(*addr, instrumented(cors(gzipped(http.DefaultServeMux)))))
}

// indexHandler serves the debug page at "/" (the catch-all pattern), 404 for
// any other unmatched path.
func indexHandler(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(indexHTML)
}

// corsHosts are the apex domains whose subdomains (and apex) may call the API;
// localhost is allowed on any port for local dev.
var corsHosts = []string{"rsp.li", "pascalspoerri.ch", "spoerri.dev"}

func allowedOrigin(origin string) bool {
	u, err := url.Parse(origin)
	if err != nil || u.Hostname() == "" {
		return false
	}
	host := u.Hostname()
	if host == "localhost" {
		return true
	}
	for _, d := range corsHosts {
		if host == d || strings.HasSuffix(host, "."+d) {
			return true
		}
	}
	return false
}

// cors reflects an allowed Origin and answers preflight. The API is GET-only.
func cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Always, not just for allowed origins: responses are cacheable, and a
		// copy cached without CORS headers must not be replayed to a
		// cross-origin fetch.
		w.Header().Set("Vary", "Origin")
		if o := r.Header.Get("Origin"); allowedOrigin(o) {
			w.Header().Set("Access-Control-Allow-Origin", o)
			w.Header().Set("Access-Control-Allow-Methods", "GET, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "*")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// gzipped compresses responses for clients that accept it: result rows carry
// every name:<lang> translation, so a 50-row page is ~23 KB of JSON.
func gzipped(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Add("Vary", "Accept-Encoding")
		gz := gzip.NewWriter(w)
		defer gz.Close()
		next.ServeHTTP(gzipWriter{w, gz}, r)
	})
}

type gzipWriter struct {
	http.ResponseWriter
	gz io.Writer
}

func (g gzipWriter) Write(b []byte) (int, error) { return g.gz.Write(b) }

// maxQueryBytes and maxQueryTokens bound /search input. Every extra prefix
// token is another doclist to intersect — measured ~1.3s per one-letter token
// on the planet, so 20 of them held a pool connection for 28s. Real queries
// (a full street address with city and country) fit comfortably.
const (
	maxQueryBytes  = 200
	maxQueryTokens = 8
)

// queryTimeout bounds any single request's hold on a pool connection —
// without it a few slow-but-allowed queries can occupy the whole
// 4-connection pool. ponytail: one global knob; per-endpoint budgets when a
// real workload demands them.
const queryTimeout = 30 * time.Second

// writeQueryError maps a query-layer error: nothing when the client already
// went away (cancellation doing its job, not an error worth logging), 504 on
// our own timeout, 500 + log otherwise.
func writeQueryError(w http.ResponseWriter, r *http.Request, what string, err error) {
	if r.Context().Err() != nil {
		return
	}
	if errors.Is(err, context.DeadlineExceeded) {
		http.Error(w, what+" timed out", http.StatusGatewayTimeout)
		return
	}
	http.Error(w, what+" failed", http.StatusInternalServerError)
	log.Printf("%s ?%s: %v", what, r.URL.RawQuery, err)
}

func searchHandler(db *Index) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		q := query.Get("q")
		if q == "" {
			http.Error(w, "missing q", http.StatusBadRequest)
			return
		}
		if len(q) > maxQueryBytes || len(queryTokens(q)) > maxQueryTokens {
			http.Error(w, "query too long (max 200 bytes, 8 words)", http.StatusBadRequest)
			return
		}
		limit, _ := strconv.Atoi(query.Get("limit"))
		center, err := parseLonLat(query.Get("center"))
		if err != nil {
			http.Error(w, "invalid center (want lon,lat)", http.StatusBadRequest)
			return
		}
		bbox, err := parseBBox(query.Get("bbox"))
		if err != nil {
			http.Error(w, "invalid bbox (want west,south,east,north)", http.StatusBadRequest)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), queryTimeout)
		defer cancel()
		res, err := Search(ctx, db, SearchQuery{Text: q, Limit: limit, Center: center, BBox: bbox,
			Types: splitTypes(query.Get("type"))})
		if err != nil {
			if errors.Is(err, ErrQueryTooBroad) {
				http.Error(w, err.Error(), http.StatusUnprocessableEntity)
				return
			}
			writeQueryError(w, r, "search", err)
			return
		}
		lang := query.Get("lang")
		for i := range res {
			res[i].Matched = matchOf(&res[i], q)
			if err := present(ctx, &res[i], lang); err != nil {
				writeQueryError(w, r, "search", err)
				return
			}
			showMatchedName(&res[i], q, lang)
		}
		if res == nil {
			res = []Feature{} // no match → [], not null
		}
		if len(res) == 0 {
			countEmptySearch()
		}
		writeJSON(w, res)
	}
}

// showMatchedName shows the name the caller searched for: "lake geneva"
// answers "Lake Geneva", not the local "Le Léman". Only when that name is
// the whole query (a trailing country aside) and no ?lang= asked for another;
// a prefix hit could be any of a dozen translations. ponytail: exact only.
func showMatchedName(f *Feature, q, lang string) {
	m := f.Matched
	if lang != "" || m == nil || (m.Field != "names" && m.Field != "alt_name") {
		return
	}
	if v, k := foldKey(m.Value), foldKey(q); k == v || strings.HasPrefix(k, v+" ") {
		f.Name = m.Value
		f.setPlaceName()
	}
}

func reverseHandler(db *Index) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		lat, lon, err := latlon(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), queryTimeout)
		defer cancel()
		f, err := Reverse(ctx, db, lat, lon, splitTypes(r.URL.Query().Get("type")))
		if err != nil {
			if strings.Contains(err.Error(), "features_rtree") {
				http.Error(w, "reverse index unavailable; rebuild the index", http.StatusServiceUnavailable)
			} else {
				writeQueryError(w, r, "reverse", err)
			}
			return
		}
		if f == nil {
			http.Error(w, "no feature found near point", http.StatusNotFound)
			return
		}
		f.Timezone = finder.GetTimezoneName(lon, lat) // timezone of the queried point
		if err := present(ctx, f, r.URL.Query().Get("lang")); err != nil {
			writeQueryError(w, r, "reverse", err)
			return
		}
		writeJSON(w, f)
	}
}

// nearbyHandler lists prominent features around a point, nearest-prominent
// first: /nearby?lat=&lon=&radius=10&min_importance=0.3&type=&limit=&lang=&exclude=.
// radius is km. The default min_importance keeps hamlets, villages and
// Wikidata-backed POIs (peaks, passes) and drops plain streets/benches;
// pass min_importance=0 for everything.
func nearbyHandler(db *Index) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		lat, lon, err := latlon(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		q := r.URL.Query()
		radius := 10.0
		if s := q.Get("radius"); s != "" {
			radius, err = strconv.ParseFloat(s, 64)
			if err != nil || !isFinite(radius) || radius <= 0 || radius > 50 {
				http.Error(w, "invalid radius (km, 0 < r <= 50)", http.StatusBadRequest)
				return
			}
		}
		minImp := prominentFloor
		if s := q.Get("min_importance"); s != "" {
			minImp, err = strconv.ParseFloat(s, 64)
			if err != nil || !isFinite(minImp) || minImp < 0 {
				http.Error(w, "invalid min_importance", http.StatusBadRequest)
				return
			}
		}
		limit, _ := strconv.Atoi(q.Get("limit"))
		ctx, cancel := context.WithTimeout(r.Context(), queryTimeout)
		defer cancel()
		// ?exclude=n123,w456 drops rows by osm_id — typically the feature the
		// query point came from, so "around X" doesn't lead with X itself.
		res, err := Nearby(ctx, db, lat, lon, radius, minImp, splitTypes(q.Get("type")), limit,
			splitTypes(q.Get("exclude"))...)
		if err != nil {
			writeQueryError(w, r, "nearby", err)
			return
		}
		lang := q.Get("lang")
		for i := range res {
			if err := present(ctx, &res[i], lang); err != nil {
				writeQueryError(w, r, "nearby", err)
				return
			}
		}
		if res == nil {
			res = []Feature{} // empty area → [], not null
		}
		writeJSON(w, res)
	}
}

func timezoneHandler(w http.ResponseWriter, r *http.Request) {
	lat, lon, err := latlon(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	tz := finder.GetTimezoneName(lon, lat) // tzf takes (lng, lat)
	if tz == "" {
		http.Error(w, "no timezone for point", http.StatusNotFound)
		return
	}
	writeJSON(w, map[string]string{"timezone": tz, "attribution": attribution})
}

func latlon(r *http.Request) (lat, lon float64, err error) {
	q := r.URL.Query()
	lat, err = strconv.ParseFloat(q.Get("lat"), 64)
	if err != nil {
		return 0, 0, fmt.Errorf("invalid lat")
	}
	lon, err = strconv.ParseFloat(q.Get("lon"), 64)
	if err != nil {
		return 0, 0, fmt.Errorf("invalid lon")
	}
	if !isFinite(lat) || !isFinite(lon) || lat < -90 || lat > 90 || lon < -180 || lon > 180 {
		return 0, 0, fmt.Errorf("lat/lon out of range")
	}
	return lat, lon, nil
}

// parseLonLat parses a "lon,lat" pair (GeoJSON order, as used by ?center=) into
// [lon,lat]. Empty string → (nil, nil): the param was simply not supplied.
func parseLonLat(s string) (*[2]float64, error) {
	if s == "" {
		return nil, nil
	}
	p := strings.Split(s, ",")
	if len(p) != 2 {
		return nil, fmt.Errorf("want lon,lat")
	}
	lon, e1 := strconv.ParseFloat(strings.TrimSpace(p[0]), 64)
	lat, e2 := strconv.ParseFloat(strings.TrimSpace(p[1]), 64)
	if e1 != nil || e2 != nil || !isFinite(lon) || !isFinite(lat) || lon < -180 || lon > 180 || lat < -90 || lat > 90 {
		return nil, fmt.Errorf("invalid lon,lat")
	}
	return &[2]float64{lon, lat}, nil
}

// parseBBox parses "west,south,east,north" in GeoJSON order. A box
// crossing the antimeridian has west > east.
func parseBBox(s string) (*[4]float64, error) {
	if s == "" {
		return nil, nil
	}
	p := strings.Split(s, ",")
	if len(p) != 4 {
		return nil, fmt.Errorf("want minLon,minLat,maxLon,maxLat")
	}
	var b [4]float64
	for i, v := range p {
		f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil || !isFinite(f) {
			return nil, fmt.Errorf("invalid bbox coordinate")
		}
		b[i] = f
	}
	if math.Abs(b[0]) > 180 || math.Abs(b[2]) > 180 || b[1] < -90 || b[3] > 90 || b[1] > b[3] {
		return nil, fmt.Errorf("bbox out of range or inverted")
	}
	return &b, nil
}

func isFinite(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

// splitTypes parses the ?type= comma list ("village,hamlet") into a slice,
// dropping empties. Unknown types simply match nothing — no validation table.
func splitTypes(s string) []string {
	var out []string
	for _, t := range strings.Split(s, ",") {
		if t = strings.TrimSpace(t); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// localize swaps the displayed name to the caller's language (?lang=xx) when
// that name:<lang> exists, leaving the local name otherwise. names/name_en
// still travel in the response, so a client can override the choice. The
// country code is resolved to a display name in the same language when the
// index carries one (English, then the OSM primary name, as fallbacks).
func localize(f *Feature, lang string) {
	if lang != "" && f.Names[lang] != "" {
		f.Name = f.Names[lang]
	}
	if cn := countryNames[f.Country]; cn != nil {
		switch {
		case lang != "" && cn[lang] != "":
			f.CountryName = cn[lang]
		case cn["en"] != "":
			f.CountryName = cn["en"]
		default:
			f.CountryName = cn[""]
		}
	}
}

// sovereign maps territories with their own ISO code to the country whose
// OSM border contains them.
var sovereign = map[string]string{
	"HK": "CN", "MO": "CN", "EH": "MA",
	"GF": "FR", "GP": "FR", "MQ": "FR", "RE": "FR", "YT": "FR", "PM": "FR", "BL": "FR", "MF": "FR", "NC": "FR", "PF": "FR", "WF": "FR", "TF": "FR",
	"PR": "US", "GU": "US", "VI": "US", "AS": "US", "MP": "US", "UM": "US",
	"AW": "NL", "CW": "NL", "SX": "NL", "BQ": "NL",
	"AX": "FI", "SJ": "NO", "BV": "NO", "CX": "AU", "CC": "AU", "NF": "AU", "HM": "AU",
}

// present finalizes a row for the response: timezone (kept if the handler set
// one), a timezone→country fallback for rows the build left countryless,
// localized name/country, the display label, and the zoom/bbox hints.
func present(ctx context.Context, f *Feature, lang string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.Attribution = attribution
	if f.Timezone == "" {
		f.Timezone = finder.GetTimezoneName(f.Lon, f.Lat)
	}
	// Not for continents and seas: "Europe, Germany" is just where the
	// label node sits.
	point := f.Type != "continent" && f.Type != "sea"
	var extent *[4]float64
	// A river or a range is indexed at the mean of its course; the commune
	// under that point says nothing about it.
	local := point && f.Type != "river" && f.Type != "range" && f.Type != "desert"
	if f.Country == "" && point {
		f.Country = tzCountry[f.Timezone]
	}
	if bounds != nil && local {
		chain, isos, err := bounds.chain(ctx, f.Lat, f.Lon, lang, f.Country)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			log.Printf("boundaries: %v", err)
		}
		for _, a := range chain {
			if a.OSM == f.OSM {
				// The feature is this area: it is not inside itself, nor
				// inside the commune its label happens to stand in. The
				// finest such area (Paris the commune, not the department)
				// lends its outline and real extent.
				f.Admin = nil
				if f.Boundary == "" {
					f.Boundary, extent = a.Boundary, &a.box
				}
				continue
			}
			if n := len(f.Admin); n > 0 && f.Admin[n-1].OSM == a.OSM {
				continue // two levels linked to the same row (Paris the commune and the department)
			}
			f.Admin = append(f.Admin, a)
		}
		// The border corrects a country the build guessed from neighbours
		// or the timezone (Hà Nội as TH). The stored code stays when it is
		// one of the countries claiming the point, or a territory with its
		// own code inside its sovereign's border.
		if len(isos) > 0 && !slices.Contains(isos, f.Country) && !slices.Contains(isos, sovereign[f.Country]) {
			f.Country = isos[0]
		}
		if c := continent(f.Timezone, tzCountry[f.Timezone]); c != "" {
			f.Admin = append(f.Admin, AdminArea{Name: c, Type: "continent"})
		}
	}
	// A postcode's stored locality is the nearest town, which for a village
	// postcode is the wrong place (8864 Reichenburg came out as Wald ZH). The
	// commune its point lies in is right; the stored one is the fallback.
	if f.Type == "postcode" {
		for _, a := range f.Admin {
			if a.AdminLevel >= 7 {
				f.Locality = a.Name
				break
			}
		}
	}
	localize(f, lang)
	// A postcode row answers with the place it belongs to; the code moves
	// to its own field. Done here, after ranking matched the code as name.
	if f.Type == "postcode" && f.Locality != "" {
		f.Postcode, f.Name = f.Name, f.Locality
	} else if f.Type == "postcode" {
		f.Postcode = f.Name
	}
	f.setPlaceName()
	if f.Postcode != "" && f.Postcode != f.Name {
		// ponytail: "8001 Zürich", not each country's own order ("London SW1A 1AA").
		f.PlaceName = f.Postcode + " " + f.PlaceName
	}
	f.setZoomBBox()
	if extent != nil {
		box := *extent
		f.BBox = &box // the area's real extent instead of the box guessed from its type
	}
	return nil
}

func writeJSON(w http.ResponseWriter, v any) {
	// charset=utf-8 so clients don't default to Latin-1 and render UTF-8 names
	// (e.g. "Zürich") as mojibake ("ZÃ¼rich"). The bytes are already UTF-8.
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	// The index only changes when the pod restarts on a new file.
	w.Header().Set("Cache-Control", "public, max-age=3600")
	json.NewEncoder(w).Encode(v)
}
