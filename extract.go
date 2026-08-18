package main

import (
	"context"
	"math"
	"os"
	"regexp"
	"runtime"
	"strconv"
	"strings"

	"github.com/paulmach/osm"
	"github.com/paulmach/osm/osmpbf"
)

// classify returns the feature type for a tag set, or "" to skip.
func classify(tags map[string]string) string {
	switch tags["place"] {
	case "country", "state", "region", "province", "city", "town",
		"village", "hamlet", "suburb", "neighbourhood", "locality":
		return tags["place"]
	case "island", "islet":
		return "island"
	case "square":
		return "poi" // named, but neither settlement nor natural feature
	}
	switch tags["highway"] {
	case "motorway", "trunk", "primary", "secondary", "tertiary",
		"residential", "unclassified", "living_street", "pedestrian", "road":
		return "street"
	}
	// Named natural features get their own types so clients can filter them
	// (?type=peak) and tell the Matterhorn from a kiosk without heuristics.
	// ponytail: water/glacier as ways only — the biggest lakes (Geneva,
	// Constance) are OSM multipolygon relations the node/way extractor skips;
	// relation assembly is the upgrade if those need to appear.
	switch tags["natural"] {
	case "peak", "volcano":
		return "peak"
	case "ridge", "arete":
		return "ridge" // named ranges/chains (the Albis, the Säntis arete)
	case "saddle":
		return "pass"
	case "glacier":
		return "glacier"
	case "water":
		return "water" // named lakes, reservoirs
	}
	if tags["mountain_pass"] == "yes" {
		return "pass" // Furka, Gotthard
	}
	if tags["waterway"] == "waterfall" {
		return "waterfall"
	}
	for _, k := range []string{"amenity", "shop", "tourism", "leisure", "historic", "office", "railway", "aeroway"} {
		if tags[k] != "" {
			return "poi"
		}
	}
	return ""
}

// importance is a heuristic rank in roughly [0, 1.3]. It's the floor: when a
// feature's Wikidata QID appears in the `-importance` table at build,
// ApplyImportance lifts this to the real Wikipedia prominence (plus a small
// bump for being listed at all). A bare wikidata tag earns nothing here:
// bot imports gave a QID to nearly every village on earth, and that noise
// once ranked a random Indonesian village above the Rigi.
func importance(typ string, population int) float64 {
	base := map[string]float64{
		"country": 1.0, "state": 0.9, "region": 0.85, "province": 0.85,
		"city": 0.8, "town": 0.6, "village": 0.45, "suburb": 0.4,
		"locality": 0.12,
		// Named natural landmarks rank above minor settlement subdivisions
		// (a named peak or lake beats a random hamlet or neighbourhood) and
		// above generic POIs; the famous ones are lifted further by their
		// Wikipedia prominence.
		"island": 0.3, "peak": 0.25, "pass": 0.25, "water": 0.25,
		"glacier": 0.25, "neighbourhood": 0.24, "ridge": 0.22,
		"waterfall": 0.22, "hamlet": 0.21,
		"poi": 0.2, "street": 0.18,
	}
	s := base[typ]
	if population > 0 {
		s += math.Min(0.3, math.Log10(float64(population))/25)
	}
	return s
}

func atoi(s string) int { n, _ := strconv.Atoi(s); return n }

// langKey matches name:<lang> language tags (name:en, name:de, name:zh-Hant,
// name:ja_kana) while rejecting OSM's non-language name:* subkeys (name:left,
// name:right, name:prefix, name:etymology, name:etymology:wikidata). ponytail:
// a shape heuristic, not the BCP-47 registry — a 2-3 letter head optionally
// followed by script/region segments; tighten only if junk codes show up.
var langKey = regexp.MustCompile(`^name:[a-z]{2,3}([_-][A-Za-z]+)*$`)

// localizedNames gathers every name:<lang> tag into a map (lang -> value) and
// also returns those values plus int_name joined for FTS, so a query like
// "tokyo" or "tokio" finds a feature whose primary name is "東京都".
func localizedNames(tags map[string]string, primary string) (map[string]string, string) {
	var names map[string]string
	var alts []string
	for k, v := range tags {
		if v == "" || !langKey.MatchString(k) {
			continue
		}
		if names == nil {
			names = make(map[string]string)
		}
		names[k[len("name:"):]] = v
		if v != primary {
			alts = append(alts, v)
		}
	}
	if v := tags["int_name"]; v != "" && v != primary {
		alts = append(alts, v)
	}
	return names, strings.Join(alts, " ")
}

func nodeFeature(n *osm.Node) (Feature, bool) {
	tags := n.TagMap()
	name := tags["name"]
	if name == "" {
		return Feature{}, false
	}
	typ := classify(tags)
	if typ == "" {
		return Feature{}, false
	}
	names, alt := localizedNames(tags, name)
	return Feature{
		Name: name, NameEn: names["en"], Names: names, Type: typ, Lat: n.Lat, Lon: n.Lon,
		Importance: importance(typ, atoi(tags["population"])),
		Country:    tags["addr:country"], Locality: tags["addr:city"],
		Alt: alt, Wikidata: tags["wikidata"], OSM: osmID("n", int64(n.ID)),
	}, true
}

// osmID renders a stable OSM identifier ("n240109189", "w38240000") clients
// can match exactly across rebuilds — unlike rowids, which OrderByImportance
// reassigns every build.
func osmID(kind string, id int64) string {
	return kind + strconv.FormatInt(id, 10)
}

func wayFeature(w *osm.Way) (Feature, bool) {
	tags := w.TagMap()
	name := tags["name"]
	if name == "" {
		return Feature{}, false
	}
	typ := classify(tags)
	if typ == "" {
		return Feature{}, false
	}
	lat, lon, ok := centroid(w)
	if !ok {
		return Feature{}, false
	}
	names, alt := localizedNames(tags, name)
	return Feature{
		Name: name, NameEn: names["en"], Names: names, Type: typ, Lat: lat, Lon: lon,
		Importance: importance(typ, atoi(tags["population"])),
		Country:    tags["addr:country"], Locality: tags["addr:city"],
		Alt: alt, Wikidata: tags["wikidata"], OSM: osmID("w", int64(w.ID)),
	}, true
}

// addressFeature emits an explicit OSM address point (addr:housenumber +
// addr:street) as a searchable "address" row, e.g. "Bahnhofstrasse 12". The
// postcode goes in Alt so it matches too. ponytail: explicit points only — no
// addr:interpolation expansion, which is a separate, fiddlier job.
func addressFeature(tags map[string]string, lat, lon float64) (Feature, bool) {
	num := tags["addr:housenumber"]
	street := tags["addr:street"]
	if num == "" || street == "" {
		return Feature{}, false
	}
	return Feature{
		Name: street + " " + num,
		Type: "address",
		Lat:  lat, Lon: lon,
		Importance: 0.1, // below street (0.18); exact matches still win via token AND
		Country:    tags["addr:country"],
		Locality:   tags["addr:city"],
		Alt:        tags["addr:postcode"],
	}, true
}

// centroid averages the way's node coords. Requires the PBF to carry node
// locations on ways (produced by `osmium add-locations-to-ways`).
// ponytail: mean of node coords, good enough for a point geocoder; a true
// geometric centroid is the upgrade if a name lands far from its street.
func centroid(w *osm.Way) (lat, lon float64, ok bool) {
	var slat, slon float64
	var n int
	for _, wn := range w.Nodes {
		if wn.Lat == 0 && wn.Lon == 0 {
			continue
		}
		slat += wn.Lat
		slon += wn.Lon
		n++
	}
	if n == 0 {
		return 0, 0, false
	}
	return slat / float64(n), slon / float64(n), true
}

func isSettlement(typ string) bool {
	switch typ {
	case "city", "town", "village", "hamlet", "suburb", "neighbourhood", "locality":
		return true
	}
	return false
}

type placePoint struct {
	name     string
	lat, lon float64
	city     bool // place=city|town — the label a user is likely to type
}

func isCity(typ string) bool { return typ == "city" || typ == "town" }

// placeGrid is a coarse spatial bucket of settlement names, used to label a
// street with its nearest town when the street itself has no addr:city.
type placeGrid struct {
	cell float64
	m    map[[2]int][]placePoint
}

func newPlaceGrid(cell float64) *placeGrid {
	return &placeGrid{cell: cell, m: make(map[[2]int][]placePoint)}
}

func (g *placeGrid) add(name string, lat, lon float64, city bool) {
	k := [2]int{int(math.Floor(lon / g.cell)), int(math.Floor(lat / g.cell))}
	g.m[k] = append(g.m[k], placePoint{name, lat, lon, city})
}

// nearest scans grid rings outward, returning the closest settlement name
// (one ring past the first hit, for accuracy) plus the closest city/town seen
// within those same rings. The city is for search context: a dense address
// (e.g. 10 Downing Street) whose nearest place is a borough still matches a
// "london" query. Names empty if none within ~30 cells.
// ponytail: city is best-effort from rings already scanned (no extra rings, so
// no build-cost hit); a sprawl address far from any city node just gets none.
func (g *placeGrid) nearest(lat, lon float64) (name, city string) {
	cx := int(math.Floor(lon / g.cell))
	cy := int(math.Floor(lat / g.cell))
	cosLat := math.Cos(lat * math.Pi / 180)
	bestD, bestCityD := math.MaxFloat64, math.MaxFloat64
	firstHit := -1
	for r := 0; r <= 30; r++ {
		for dx := -r; dx <= r; dx++ {
			for dy := -r; dy <= r; dy++ {
				if max(absi(dx), absi(dy)) != r {
					continue // ring shell only
				}
				for _, p := range g.m[[2]int{cx + dx, cy + dy}] {
					dLat := p.lat - lat
					dLon := (p.lon - lon) * cosLat
					d := dLat*dLat + dLon*dLon
					if d < bestD {
						bestD, name = d, p.name
					}
					if p.city && d < bestCityD {
						bestCityD, city = d, p.name
					}
				}
			}
		}
		if name != "" {
			if firstHit < 0 {
				firstHit = r
			}
			if r >= firstHit+1 {
				break
			}
		}
	}
	return name, city
}

// addCity appends a city label to alt (the searchable-but-unshown column) when
// it differs from the displayed locality, so a big-city query token matches.
func addCity(alt, city, loc string) string {
	if city == "" || city == loc {
		return alt
	}
	if alt == "" {
		return city
	}
	return alt + " " + city
}

func absi(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

func extract(path string, emit func(Feature)) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()

	scanner := osmpbf.New(context.Background(), f, runtime.GOMAXPROCS(-1))
	defer scanner.Close()

	// PBF streams all nodes before any way (osmium output is sorted), so the
	// settlement grid is complete by the time we reach streets and can label
	// each with its nearest town.
	grid := newPlaceGrid(0.1)
	for scanner.Scan() {
		switch o := scanner.Object().(type) {
		case *osm.Node:
			tags := o.TagMap()
			if feat, ok := nodeFeature(o); ok {
				if isSettlement(feat.Type) {
					grid.add(feat.Name, feat.Lat, feat.Lon, isCity(feat.Type))
				}
				emit(feat)
			}
			// Node addresses keep addr:city only (the grid isn't complete yet
			// while nodes are still streaming).
			if a, ok := addressFeature(tags, o.Lat, o.Lon); ok {
				a.OSM = osmID("n", int64(o.ID))
				emit(a)
			}
		case *osm.Way:
			tags := o.TagMap()
			lat, lon, hasGeom := centroid(o)
			if feat, ok := wayFeature(o); ok {
				if feat.Locality == "" {
					loc, city := grid.nearest(feat.Lat, feat.Lon)
					feat.Locality = loc
					feat.Alt = addCity(feat.Alt, city, loc)
				}
				emit(feat)
			}
			if hasGeom {
				if a, ok := addressFeature(tags, lat, lon); ok {
					a.OSM = osmID("w", int64(o.ID))
					if a.Locality == "" {
						loc, city := grid.nearest(lat, lon)
						a.Locality = loc
						a.Alt = addCity(a.Alt, city, loc)
					}
					emit(a)
				}
			}
		}
	}
	return scanner.Err()
}
