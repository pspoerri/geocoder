package main

import (
	"context"
	"math"
	"os"
	"runtime"
	"strconv"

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
		"neighbourhood": 0.35, "hamlet": 0.3, "locality": 0.3,
		"poi": 0.2, "street": 0.15,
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

func extract(path string, emit func(Feature)) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()

	scanner := osmpbf.New(context.Background(), f, runtime.GOMAXPROCS(-1))
	defer scanner.Close()

	for scanner.Scan() {
		switch o := scanner.Object().(type) {
		case *osm.Node:
			if feat, ok := nodeFeature(o); ok {
				emit(feat)
			}
		case *osm.Way:
			if feat, ok := wayFeature(o); ok {
				emit(feat)
			}
		}
	}
	return scanner.Err()
}
