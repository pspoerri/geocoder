package main

import (
	"math"
	"sort"
	"strings"
)

// Feature is one geocodable place/POI/street. Timezone and PlaceName are filled
// at query time (search/reverse), not by the indexer.
type Feature struct {
	Name        string            `json:"name"`
	NameEn      string            `json:"name_en,omitempty"` // == Names["en"]; derived at query time
	Names       map[string]string `json:"names,omitempty"`   // every name:<lang> tag, lang -> value
	Type        string            `json:"type"`
	Lat         float64           `json:"lat"`
	Lon         float64           `json:"lon"`
	Importance  float64           `json:"importance"`
	Country     string            `json:"country,omitempty"`      // ISO-3166 alpha-2 code
	CountryName string            `json:"country_name,omitempty"` // country in ?lang= (or English); query time
	Locality    string            `json:"locality,omitempty"`
	Matched     *Match            `json:"matched,omitempty"`    // /search only: which value the query hit
	Postcode    string            `json:"postcode,omitempty"`   // postcode rows only; their name is the place
	Boundary    string            `json:"boundary,omitempty"`   // set when the result is itself an admin area: id for GET /boundary
	Admin       []AdminArea       `json:"admin,omitempty"`      // containing areas, finest first, then the continent; needs a boundaries file
	PlaceName   string            `json:"place_name,omitempty"` // "Name, Locality, Country"; built at query time
	Alt         string            `json:"-"`                    // localized names + int_name + AltNames, joined; searched, not shown
	AltNames    []string          `json:"-"`                    // alt_name/official_name values; stored in names under altNamesKey
	Cat         string            `json:"-"`                    // OSM category values, space-joined ("library"); FTS column cat
	Wikidata    string            `json:"wikidata,omitempty"`   // Wikidata QID (e.g. Q243); a stable cross-rebuild key
	OSM         string            `json:"osm_id,omitempty"`     // OSM id, "n"/"w" + numeric id; stable cross-rebuild key
	Timezone    string            `json:"timezone,omitempty"`
	DistanceM   *float64          `json:"distance_m,omitempty"`  // nil outside /nearby; zero at the query point
	Zoom        int               `json:"zoom,omitempty"`        // suggested map zoom for this feature; filled at query time
	BBox        *[4]float64       `json:"bbox,omitempty"`        // minLon,minLat,maxLon,maxLat sized to Zoom; filled at query time
	Attribution string            `json:"attribution,omitempty"` // set at query time
}

// attribution travels in every data response: the ODbL asks for it wherever
// OSM data is shown. Per result, because /search and /nearby answer bare arrays.
const attribution = "© OpenStreetMap contributors, ODbL, https://www.openstreetmap.org/copyright"

// Match says which value of a /search result the query hit, so a client can
// decide what to show ("Munich" for München, the code for a postcode).
type Match struct {
	Field string   `json:"field"`           // name | names | alt_name | iata | postcode
	Value string   `json:"value"`           // the matched value as stored
	Langs []string `json:"langs,omitempty"` // field "names": the languages carrying that value
}

// matchOf works on the stored row, before present() localizes or renames it.
// A word matches by prefix, as in search; the locality may supply words the
// name lacks ("bahnhofstrasse 1 zürich"). ponytail: recomputed from the row,
// not reported by FTS, so it is nil for hits on int_name or an ae/oe/ue
// spelling.
func matchOf(f *Feature, q string) *Match {
	toks := strings.Fields(foldKey(q))
	// Up to two trailing words may be a country filter ("paris france",
	// "new york united states"), which no stored value contains.
	for n := len(toks); n > 0 && n >= len(toks)-2; n-- {
		if m := matchToks(f, toks[:n]); m != nil {
			return m
		}
	}
	return nil
}

func matchToks(f *Feature, toks []string) *Match {
	if f.Type == "postcode" {
		return &Match{Field: "postcode", Value: f.Name}
	}
	hit := func(s string) bool {
		words := strings.Fields(foldKey(s))
		for _, t := range toks {
			ok := false
			for _, w := range words {
				ok = ok || strings.HasPrefix(w, t)
			}
			if !ok {
				return false
			}
		}
		return true
	}
	if hit(f.Name + " " + f.Locality) {
		return &Match{Field: "name", Value: f.Name}
	}
	if code := f.Names["iata"]; code != "" && hit(code) {
		return &Match{Field: "iata", Value: code}
	}
	q := strings.Join(toks, " ")
	// The exact one if there is one, else the alphabetically first, so the
	// answer (now also the displayed name) does not depend on map order —
	// also when several spellings fold to the query (Pékin, Pekín, Pekin).
	better := func(v, best string) bool {
		if ve, be := foldKey(v) == q, foldKey(best) == q; ve != be {
			return ve
		}
		return v < best
	}
	var best string
	for _, v := range f.Names {
		if hit(v+" "+f.Locality) && (best == "" || better(v, best)) {
			best = v
		}
	}
	if best == "" || foldKey(best) != q {
		// An alt_name/official_name ("Lac Léman") when it fits better: it
		// is the exact one, or no language name was hit at all.
		var alt string
		for _, v := range f.AltNames {
			if hit(v+" "+f.Locality) && (alt == "" || better(v, alt)) {
				alt = v
			}
		}
		if alt != "" && (best == "" || foldKey(alt) == q) {
			return &Match{Field: "alt_name", Value: alt}
		}
	}
	if best == "" {
		return nil
	}
	m := &Match{Field: "names", Value: best}
	for l, v := range f.Names {
		if v == best {
			m.Langs = append(m.Langs, l)
		}
	}
	sort.Strings(m.Langs)
	return m
}

// typeZoom is the map zoom a client should jump to when centering on a feature
// of this type: a country fills the screen at 5, a village at 13, a house at 17.
var typeZoom = map[string]int{
	"country": 5, "state": 6, "region": 7, "province": 7,
	"city": 11, "town": 12, "village": 13, "suburb": 13,
	"neighbourhood": 14, "hamlet": 14, "locality": 14,
	"island": 12, "water": 12, "glacier": 12, "ridge": 12,
	"peak": 13, "pass": 14, "waterfall": 15,
	"street": 16, "poi": 16, "address": 17,
	"continent": 3, "sea": 5, "desert": 6, "range": 7, "river": 8,
	"county": 9, "park": 10, "bay": 10, "municipality": 11, "valley": 11,
	"cape": 12, "postcode": 14, "beach": 15,
}

// setZoomBBox fills the zoom hint and a bbox sized to it (roughly one map tile
// at that zoom, square in metres) so clients can fitBounds directly. Features
// are indexed as points, so the box is synthetic. ponytail: derived from type,
// not real geometry — storing way extents at build time is the upgrade if
// lakes/long streets need true boxes; antimeridian/pole overflow ignored.
func (f *Feature) setZoomBBox() {
	z, ok := typeZoom[f.Type]
	if !ok {
		z = 15
	}
	f.Zoom = z
	lonHalf := 180 / math.Exp2(float64(z))
	latHalf := lonHalf * math.Cos(f.Lat*math.Pi/180)
	f.BBox = &[4]float64{f.Lon - lonHalf, f.Lat - latHalf, f.Lon + lonHalf, f.Lat + latHalf}
}

// setPlaceName builds the human-readable "Name, Locality, Country" label shown
// to callers, dropping a locality that just repeats the name. Uses the localized
// country name when localize resolved one, else the 2-letter code. Call after
// localize. ponytail: comma-join, not a locale-aware address formatter.
func (f *Feature) setPlaceName() {
	parts := []string{f.Name}
	if f.Locality != "" && f.Locality != f.Name {
		parts = append(parts, f.Locality)
	}
	switch {
	case f.CountryName != "":
		parts = append(parts, f.CountryName)
	case f.Country != "":
		parts = append(parts, f.Country)
	}
	f.PlaceName = strings.Join(parts, ", ")
}
