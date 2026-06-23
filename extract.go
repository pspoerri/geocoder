package main

import (
	"context"
	"math"
	"os"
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
	}
	switch tags["highway"] {
	case "motorway", "trunk", "primary", "secondary", "tertiary",
		"residential", "unclassified", "living_street", "pedestrian", "road":
		return "street"
	}
	if tags["natural"] == "peak" {
		return "poi"
	}
	for _, k := range []string{"amenity", "shop", "tourism", "leisure", "historic", "office", "railway", "aeroway"} {
		if tags[k] != "" {
			return "poi"
		}
	}
	return ""
}

// importance is a heuristic rank in roughly [0, 1.4].
// ponytail: heuristic; Nominatim-grade Wikipedia importance is the upgrade.
func importance(typ string, population int, hasWikidata bool) float64 {
	base := map[string]float64{
		"country": 1.0, "state": 0.9, "region": 0.85, "province": 0.85,
		"city": 0.8, "town": 0.6, "village": 0.45, "suburb": 0.4,
		"neighbourhood": 0.35, "hamlet": 0.3, "locality": 0.12,
		"poi": 0.2, "street": 0.18,
	}
	s := base[typ]
	if population > 0 {
		s += math.Min(0.3, math.Log10(float64(population))/25)
	}
	if hasWikidata {
		s += 0.1
	}
	return s
}

func atoi(s string) int { n, _ := strconv.Atoi(s); return n }

// altNames gathers searchable alternate names (English + international) so a
// query like "tokyo" can find a feature whose primary name is "東京都".
func altNames(tags map[string]string, primary string) string {
	var alts []string
	for _, k := range []string{"name:en", "int_name"} {
		if v := tags[k]; v != "" && v != primary {
			alts = append(alts, v)
		}
	}
	return strings.Join(alts, " ")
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
	return Feature{
		Name: name, Type: typ, Lat: n.Lat, Lon: n.Lon,
		Importance: importance(typ, atoi(tags["population"]), tags["wikidata"] != ""),
		Country:    tags["addr:country"], Locality: tags["addr:city"],
		Alt: altNames(tags, name),
	}, true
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
	return Feature{
		Name: name, Type: typ, Lat: lat, Lon: lon,
		Importance: importance(typ, atoi(tags["population"]), tags["wikidata"] != ""),
		Country:    tags["addr:country"], Locality: tags["addr:city"],
		Alt: altNames(tags, name),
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
}

// placeGrid is a coarse spatial bucket of settlement names, used to label a
// street with its nearest town when the street itself has no addr:city.
type placeGrid struct {
	cell float64
	m    map[[2]int][]placePoint
}

func newPlaceGrid(cell float64) *placeGrid {
	return &placeGrid{cell: cell, m: make(map[[2]int][]placePoint)}
}

func (g *placeGrid) add(name string, lat, lon float64) {
	k := [2]int{int(math.Floor(lon / g.cell)), int(math.Floor(lat / g.cell))}
	g.m[k] = append(g.m[k], placePoint{name, lat, lon})
}

// nearest scans grid rings outward, returning the closest settlement name
// (one ring past the first hit, for accuracy). Empty if none within ~30 cells.
// ponytail: ~one-cell slop is fine for a locality label; exact NN if it shows.
func (g *placeGrid) nearest(lat, lon float64) string {
	cx := int(math.Floor(lon / g.cell))
	cy := int(math.Floor(lat / g.cell))
	cosLat := math.Cos(lat * math.Pi / 180)
	best := ""
	bestD := math.MaxFloat64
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
					if d := dLat*dLat + dLon*dLon; d < bestD {
						bestD, best = d, p.name
					}
				}
			}
		}
		if best != "" {
			if firstHit < 0 {
				firstHit = r
			}
			if r >= firstHit+1 {
				break
			}
		}
	}
	return best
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
					grid.add(feat.Name, feat.Lat, feat.Lon)
				}
				emit(feat)
			}
			// Node addresses keep addr:city only (the grid isn't complete yet
			// while nodes are still streaming).
			if a, ok := addressFeature(tags, o.Lat, o.Lon); ok {
				emit(a)
			}
		case *osm.Way:
			tags := o.TagMap()
			lat, lon, hasGeom := centroid(o)
			if feat, ok := wayFeature(o); ok {
				if feat.Locality == "" {
					feat.Locality = grid.nearest(feat.Lat, feat.Lon)
				}
				emit(feat)
			}
			if hasGeom {
				if a, ok := addressFeature(tags, lat, lon); ok {
					if a.Locality == "" {
						a.Locality = grid.nearest(lat, lon)
					}
					emit(a)
				}
			}
		}
	}
	return scanner.Err()
}
