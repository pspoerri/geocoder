package main

import (
	"math"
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
	PlaceName   string            `json:"place_name,omitempty"` // "Name, Locality, Country"; built at query time
	Alt         string            `json:"-"`                    // localized names + int_name, joined; searched, not shown
	Wikidata    string            `json:"wikidata,omitempty"`   // Wikidata QID (e.g. Q243); a stable cross-rebuild key
	OSM         string            `json:"osm_id,omitempty"`     // OSM id, "n"/"w" + numeric id; stable cross-rebuild key
	Timezone    string            `json:"timezone,omitempty"`
	DistanceM   float64           `json:"distance_m,omitempty"` // metres from the query point; /nearby only
	Zoom        int               `json:"zoom,omitempty"`       // suggested map zoom for this feature; filled at query time
	BBox        *[4]float64       `json:"bbox,omitempty"`       // minLon,minLat,maxLon,maxLat sized to Zoom; filled at query time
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
