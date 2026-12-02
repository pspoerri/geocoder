package main

import (
	"context"
	"log"
	"math"
	"os"
	"regexp"
	"runtime"
	"slices"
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
	case "sea", "ocean":
		return "sea"
	case "continent":
		return "continent" // not "country": LoadCountryNames reads that type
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
	// The biggest lakes (Geneva, Constance) are multipolygon relations; those
	// come in through classifyRelation.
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
	case "bay", "strait":
		return "bay"
	case "cape", "peninsula":
		return "cape"
	case "beach", "valley", "desert":
		return tags["natural"]
	case "mountain_range":
		return "range" // the Alps; "ridge" stays the single chain
	}
	switch tags["boundary"] {
	case "national_park":
		return "park" // before the POI keys: many also carry tourism=*
	case "protected_area":
		// Heritage listings put this tag on hotels, churches and ruins
		// (Old Faithful Inn, Petra); those stay POIs. Reserves carry at
		// most leisure=nature_reserve|park or tourism=attraction.
		if tags["historic"]+tags["amenity"]+tags["shop"]+tags["office"] == "" &&
			(tags["tourism"] == "" || tags["tourism"] == "attraction") {
			return "park"
		}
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
// ApplyImportance lifts this to the real Wikipedia prominence when that is
// higher, plus a small bump for being listed at all. A bare wikidata tag earns nothing here:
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
		// Areas indexed as one point. Kept at or below /nearby's default
		// floor (0.3) unless Wikipedia lifts them: "around Horgen" should
		// list towns, not the district, the canton and the postcode.
		"continent": 0.5, "sea": 0.3, "river": 0.3, "range": 0.3, "desert": 0.3,
		"county": 0.28, "municipality": 0.26, "park": 0.25,
		"bay": 0.22, "cape": 0.22, "valley": 0.22, "beach": 0.21,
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

// altNameKey matches the other names a feature goes by: alt_name and
// official_name, plain or per language (alt_name:fr = "Lac Léman;Lac de Genève").
var altNameKey = regexp.MustCompile(`^(alt|official)_name(:[a-z]{2,3}([_-][A-Za-z]+)*)?$`)

// altNames gathers alt_name/official_name values (";"-separated in OSM),
// minus the primary and the name:<lang> values already searchable, deduped
// by folded spelling and sorted so the stored row is deterministic.
func altNames(tags map[string]string, primary string, names map[string]string) []string {
	seen := map[string]bool{foldKey(primary): true}
	for _, v := range names {
		seen[foldKey(v)] = true
	}
	var out []string
	for k, v := range tags {
		if !altNameKey.MatchString(k) {
			continue
		}
		for _, a := range strings.Split(v, ";") {
			if a = strings.TrimSpace(a); a != "" && !seen[foldKey(a)] {
				seen[foldKey(a)] = true
				out = append(out, a)
			}
		}
	}
	slices.Sort(out)
	return out
}

// categoryKeys are the tags whose value says what a POI is.
var categoryKeys = []string{"amenity", "shop", "tourism", "leisure", "historic", "office", "railway", "aeroway"}

// category is what the feature is, as OSM's English values made one token
// each ("library", "placeofworship"), so "library meilen" finds
// "Gemeindebibliothek Meilen". Other languages map onto these at query time
// (catWords).
func category(tags map[string]string) string {
	var out []string
	for _, k := range categoryKeys {
		for _, v := range strings.Split(tags[k], ";") {
			if v = catToken(v); v != "" && v != "yes" && v != "no" && !slices.Contains(out, v) {
				out = append(out, v)
			}
		}
	}
	return strings.Join(out, " ")
}

// catToken makes a category value one search token: "fitness_station" →
// "fitnessstation", so cat:"station" cannot hit it.
func catToken(v string) string {
	return strings.NewReplacer("_", "", " ", "").Replace(strings.ToLower(strings.TrimSpace(v)))
}

// namedFeature builds the row for a named, classified OSM object of type typ
// at a point; nodes, ways and relations differ only in where the point and the
// id come from.
func namedFeature(tags map[string]string, typ string, lat, lon float64, id string) (Feature, bool) {
	name := tags["name"]
	if name == "" {
		name = tags["name:en"] // the oceans carry only name:<lang> tags
	}
	if name == "" || typ == "" {
		return Feature{}, false
	}
	names, alt := localizedNames(tags, name)
	// Airport codes ("ZRH") ride in the names map so the exact-name probe,
	// which compares against name and names only, puts the airport first.
	if code := tags["iata"]; code != "" && tags["aeroway"] != "" {
		if names == nil {
			names = map[string]string{}
		}
		names["iata"] = code
		alt = strings.TrimSpace(alt + " " + code)
	}
	alts := altNames(tags, name, names)
	if len(alts) > 0 {
		alt = strings.TrimSpace(alt + " " + strings.Join(alts, " "))
	}
	return Feature{
		Name: name, NameEn: names["en"], Names: names, Type: typ, Lat: lat, Lon: lon,
		Importance: importance(typ, atoi(tags["population"])),
		Country:    tags["addr:country"], Locality: tags["addr:city"],
		Alt: alt, AltNames: alts, Wikidata: ownWikidata(tags), OSM: id, Cat: category(tags),
	}, true
}

// ownWikidata is the feature's Wikidata id, unless it is a company office
// tagged with the company's id (mappers use wikidata where brand:wikidata is
// meant): the HSBC, Visa and Cathay Pacific branch offices in Sydney then
// ranked like the companies' Wikipedia articles, ahead of towns. Government
// and diplomatic offices are the entity itself (a ministry, an embassy), and
// so is anything that is also a sight or an amenity.
func ownWikidata(tags map[string]string) string {
	switch tags["office"] {
	case "", "government", "diplomatic":
		return tags["wikidata"]
	}
	if tags["tourism"]+tags["historic"]+tags["amenity"] != "" {
		return tags["wikidata"]
	}
	return ""
}

func nodeFeature(n *osm.Node) (Feature, bool) {
	tags := n.TagMap()
	return namedFeature(tags, classify(tags), n.Lat, n.Lon, osmID("n", int64(n.ID)))
}

// osmID renders a stable OSM identifier ("n240109189", "w38240000", "r332617") clients
// can match exactly across rebuilds — unlike rowids, which OrderByImportance
// reassigns every build.
func osmID(kind string, id int64) string {
	return kind + strconv.FormatInt(id, 10)
}

func wayFeature(w *osm.Way) (Feature, bool) {
	tags := w.TagMap()
	lat, lon, ok := centroid(w)
	if !ok {
		return Feature{}, false
	}
	return namedFeature(tags, classify(tags), lat, lon, osmID("w", int64(w.ID)))
}

// classifyRelation returns the feature type for a relation, or "" to skip.
// Relations carry what is too big or too scattered for one way: lakes,
// glaciers, islands, rivers (type=waterway: one row for the Rhine instead of
// its hundreds of segments), administrative areas, national parks, and POIs
// mapped as multipolygons (airports, campuses, stadiums).
func classifyRelation(tags map[string]string) string {
	if tags["name"] == "" && tags["name:en"] == "" {
		return ""
	}
	switch tags["type"] {
	case "waterway":
		if tags["waterway"] == "river" {
			return "river"
		}
	case "boundary", "multipolygon":
		if tags["boundary"] == "administrative" {
			// Level 2 (countries) always has a place node; 9+ are wards and
			// quarters, which the suburb/neighbourhood nodes cover.
			switch lvl := atoi(tags["admin_level"]); {
			case lvl == 3 || lvl == 4:
				return "state"
			case lvl == 5 || lvl == 6:
				return "county"
			case lvl == 7 || lvl == 8:
				return "municipality"
			}
			return ""
		}
		// Everything else by its tags, whichever relation type the mapper
		// chose: the Alps are type=boundary + natural=mountain_range, the
		// North Sea type=boundary + place=sea.
		switch typ := classify(tags); typ {
		case "water":
			// Riverbank polygons: dozens share the river's name, none is it.
			switch tags["water"] {
			case "river", "stream", "canal", "ditch", "drain":
				return ""
			}
			return typ
		case "street", "country", "state", "region", "province":
			return "" // settlements and states come from their place nodes
		default:
			if isSettlement(typ) {
				return ""
			}
			return typ
		}
	}
	return ""
}

func isAdmin(typ string) bool { return typ == "state" || typ == "county" || typ == "municipality" }

// waySum accumulates a way's node coordinates so several ways can be averaged
// into one relation centroid, each node weighing the same.
type waySum struct {
	lat, lon float64
	n        int
}

func sumWay(w *osm.Way) (s waySum) {
	for _, wn := range w.Nodes {
		if wn.Lat == 0 && wn.Lon == 0 {
			continue
		}
		s.lat += wn.Lat
		s.lon += wn.Lon
		s.n++
	}
	return s
}

// relNode is a relation's label or admin_centre member node. name is set only
// when the node is itself indexed as a feature.
type relNode struct {
	lat, lon float64
	name     string
	seen     bool
}

// relGeom holds what the main pass must remember for relations, which come
// last in a PBF: their member ways' coordinates and their label nodes.
type relGeom struct {
	ways  map[osm.WayID]waySum
	nodes map[osm.NodeID]relNode
}

// outerWays lists the member ways that outline a relation (islands in a lake
// are "inner" and would only pull the centroid around).
func outerWays(r *osm.Relation) []osm.WayID {
	var ids []osm.WayID
	for _, m := range r.Members {
		if m.Type == osm.TypeWay && m.Role != "inner" {
			ids = append(ids, osm.WayID(m.Ref))
		}
	}
	return ids
}

func isLabel(m osm.Member) bool {
	return m.Type == osm.TypeNode && (m.Role == "label" || m.Role == "admin_centre")
}

// relationFeature places a relation at its label node, else its admin centre
// (a district sits on its seat), else the mean of its outline nodes. why is ""
// on success, otherwise the reason it was skipped, for the build log.
// A relation is dropped as a duplicate when its place node is already
// indexed: the label node (the North Sea, the canton of Zürich), and for
// administrative areas also an admin centre of the same name or (via
// sameName) a same-named place where it would land — the commune of Horgen
// adds nothing to the town of Horgen, the district does. A state is never put
// on its admin centre: "Bayern" on top of München would win reverse lookups
// in the middle of the city.
// ponytail: a node mean, like centroid() — for a crescent (Lac Léman) or a
// long river the point can land off the feature; a true polygon centroid /
// point-on-line is the upgrade. Relations made of sub-relations have no member
// ways here and are skipped ("no geometry").
func relationFeature(r *osm.Relation, g relGeom, sameName func(typ, name string, lat, lon float64) bool) (f Feature, why string) {
	tags := r.TagMap()
	typ := classifyRelation(tags)
	if typ == "" {
		return f, "unclassified"
	}
	var lat, lon float64
	placed := false
	for _, m := range r.Members {
		n := g.nodes[osm.NodeID(m.Ref)]
		if !isLabel(m) || !n.seen {
			continue
		}
		if n.name != "" && (m.Role == "label" || isAdmin(typ) && foldKey(n.name) == foldKey(tags["name"])) {
			return f, "duplicate"
		}
		if m.Role == "label" || !placed && typ != "state" {
			lat, lon, placed = n.lat, n.lon, true
		}
	}
	if !placed {
		var s waySum
		for _, id := range outerWays(r) {
			w := g.ways[id]
			s.lat, s.lon, s.n = s.lat+w.lat, s.lon+w.lon, s.n+w.n
		}
		if s.n == 0 {
			return f, "no geometry"
		}
		lat, lon = s.lat/float64(s.n), s.lon/float64(s.n)
	}
	if isAdmin(typ) && sameName != nil && sameName(typ, tags["name"], lat, lon) {
		return f, "duplicate"
	}
	f, ok := namedFeature(tags, typ, lat, lon, osmID("r", int64(r.ID)))
	if !ok {
		return f, "unclassified"
	}
	return f, ""
}

// relationMembers pre-scans the file's relations (they come last in a PBF,
// after the nodes and ways the main pass needs to have measured) and returns
// the members whose coordinates the main pass must keep.
// relationMembers is the pre-pass: the relation members to collect on the
// main pass, and the settlement grid, complete before the main pass labels
// its first POI node with the nearest settlement (a shop tagged only
// shop=supermarket in Meilen must still answer "prima meilen").
func relationMembers(path string) (relGeom, *placeGrid, error) {
	g := relGeom{ways: map[osm.WayID]waySum{}, nodes: map[osm.NodeID]relNode{}}
	grid := newPlaceGrid(0.1)
	f, err := os.Open(path)
	if err != nil {
		return g, grid, err
	}
	defer f.Close()
	scanner := osmpbf.New(context.Background(), f, runtime.GOMAXPROCS(-1))
	defer scanner.Close()
	scanner.SkipWays = true
	for scanner.Scan() {
		if n, ok := scanner.Object().(*osm.Node); ok {
			if n.Tags.Find("place") != "" {
				if feat, ok := nodeFeature(n); ok && isSettlement(feat.Type) {
					grid.add(feat.Name, feat.Lat, feat.Lon, isCity(feat.Type))
				}
			}
			continue
		}
		r, ok := scanner.Object().(*osm.Relation)
		if !ok || classifyRelation(r.TagMap()) == "" {
			continue
		}
		for _, id := range outerWays(r) {
			g.ways[id] = waySum{}
		}
		for _, m := range r.Members {
			if isLabel(m) {
				g.nodes[osm.NodeID(m.Ref)] = relNode{}
			}
		}
	}
	return g, grid, scanner.Err()
}

// spansLocalities reports types too large for "nearest settlement" to mean
// anything: "Rhein, Koblenz" or "Europe, Biržai" would be noise.
func spansLocalities(typ string) bool {
	switch typ {
	case "river", "sea", "continent", "range", "desert", "park", "state", "county", "municipality":
		return true
	}
	return false
}

// postcodes averages the address points sharing a postcode into one
// searchable "postcode" row, so "SW1A 1AA" or "8001 zürich" lands on the area
// even when no address row carries exactly that code.
// ponytail: grouped by code + 1° cell, since codes repeat across countries and
// the country is not known yet during extract; merged() rejoins an area that
// straddles a degree line. Postcode boundary relations are the upgrade.
type postcodeKey struct {
	code string
	x, y int16
}

type postcodes map[postcodeKey]waySum

func (p postcodes) add(tags map[string]string, lat, lon float64) {
	code := strings.ToUpper(strings.TrimSpace(tags["addr:postcode"]))
	if code == "" || len(code) > 10 || strings.ContainsAny(code, ";,") {
		return
	}
	k := postcodeKey{code, int16(math.Floor(lon)), int16(math.Floor(lat))}
	s := p[k]
	p[k] = waySum{s.lat + lat, s.lon + lon, s.n + 1}
}

// merged folds each cell into a same-code cell to its west/south (including
// diagonals), so one postcode area cut by a degree line is one row again.
// ponytail: one hop — an area spanning three cells in a row keeps two rows.
func (p postcodes) merged() postcodes {
	out := postcodes{}
	for k, s := range p {
		to := k
		for _, d := range [][2]int16{{-1, 0}, {0, -1}, {-1, -1}, {-1, 1}} {
			if n := (postcodeKey{k.code, k.x + d[0], k.y + d[1]}); p[n].n > 0 {
				to = n
				break
			}
		}
		o := out[to]
		out[to] = waySum{o.lat + s.lat, o.lon + s.lon, o.n + s.n}
	}
	return out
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

// isRegion reports the area types above a settlement, indexed from nodes.
func isRegion(typ string) bool {
	switch typ {
	case "country", "state", "region", "province", "continent", "sea":
		return true
	}
	return false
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

// has reports whether a settlement with this name (folded) sits within three
// cells of the point (~25-40 km): a commune's outline mean can be a valley
// away from its village (Chamonix-Mont-Blanc).
func (g *placeGrid) has(name string, lat, lon float64) bool {
	cx, cy := int(math.Floor(lon/g.cell)), int(math.Floor(lat/g.cell))
	want := foldKey(name)
	for dx := -3; dx <= 3; dx++ {
		for dy := -3; dy <= 3; dy++ {
			for _, p := range g.m[[2]int{cx + dx, cy + dy}] {
				if foldKey(p.name) == want {
					return true
				}
			}
		}
	}
	return false
}

func absi(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

func extract(path string, emit func(Feature)) error {
	rel, grid, err := relationMembers(path)
	if err != nil {
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()

	scanner := osmpbf.New(context.Background(), f, runtime.GOMAXPROCS(-1))
	defer scanner.Close()

	// States already indexed from a place node, by folded name: their
	// boundary relation is the same thing, wherever its outline mean falls.
	states := map[string]bool{}
	sameName := func(typ, name string, lat, lon float64) bool {
		if typ == "state" {
			return states[foldKey(name)]
		}
		return grid.has(name, lat, lon)
	}
	// Wikidata ids of indexed place nodes. A relation sharing one is the
	// same entity under a longer name ("Daerah Khusus Ibukota Jakarta" for
	// Jakarta); Search collapses rows by entity and the relation would win.
	placeQIDs := map[string]bool{}
	pcs := postcodes{}
	skipped := map[string]int{} // "<type> <reason>" -> relations not indexed
	for scanner.Scan() {
		switch o := scanner.Object().(type) {
		case *osm.Node:
			tags := o.TagMap()
			feat, ok := nodeFeature(o)
			if ok {
				// A POI, peak or island node gets its nearest settlement as
				// locality, as ways do; settlements and regions keep none.
				if feat.Locality == "" && !isSettlement(feat.Type) && !spansLocalities(feat.Type) && !isRegion(feat.Type) {
					loc, city := grid.nearest(feat.Lat, feat.Lon)
					feat.Locality = loc
					feat.Alt = addCity(feat.Alt, city, loc)
				}
				switch feat.Type {
				case "country", "state", "region", "province":
					states[foldKey(feat.Name)] = true
				}
				if feat.Wikidata != "" && (isSettlement(feat.Type) || states[foldKey(feat.Name)]) {
					placeQIDs[feat.Wikidata] = true
				}
				emit(feat)
			}
			if _, want := rel.nodes[o.ID]; want {
				rel.nodes[o.ID] = relNode{lat: o.Lat, lon: o.Lon, name: feat.Name, seen: true}
			}
			pcs.add(tags, o.Lat, o.Lon)
			if a, ok := addressFeature(tags, o.Lat, o.Lon); ok {
				a.OSM = osmID("n", int64(o.ID))
				if a.Locality == "" {
					loc, city := grid.nearest(o.Lat, o.Lon)
					a.Locality = loc
					a.Alt = addCity(a.Alt, city, loc)
				}
				emit(a)
			}
		case *osm.Relation:
			feat, why := relationFeature(o, rel, sameName)
			if why == "" && placeQIDs[feat.Wikidata] {
				why = "duplicate"
			}
			if why != "" {
				if typ := classifyRelation(o.TagMap()); typ != "" {
					skipped[typ+" "+why]++
				}
				continue
			}
			if feat.Locality == "" && !spansLocalities(feat.Type) {
				loc, city := grid.nearest(feat.Lat, feat.Lon)
				feat.Locality = loc
				feat.Alt = addCity(feat.Alt, city, loc)
			}
			emit(feat)
		case *osm.Way:
			if _, ok := rel.ways[o.ID]; ok {
				rel.ways[o.ID] = sumWay(o)
			}
			tags := o.TagMap()
			lat, lon, hasGeom := centroid(o)
			if feat, ok := wayFeature(o); ok {
				if feat.Locality == "" && !spansLocalities(feat.Type) {
					loc, city := grid.nearest(feat.Lat, feat.Lon)
					feat.Locality = loc
					feat.Alt = addCity(feat.Alt, city, loc)
				}
				emit(feat)
			}
			if hasGeom {
				pcs.add(tags, lat, lon)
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
	if err := scanner.Err(); err != nil {
		return err
	}
	pcs = pcs.merged()
	for k, s := range pcs {
		lat, lon := s.lat/float64(s.n), s.lon/float64(s.n)
		// A postcode is labelled with its town where there is one ("8810,
		// Horgen"), not with the hamlet nearest to its centroid.
		loc, city := grid.nearest(lat, lon)
		if city != "" {
			loc = city
		}
		emit(Feature{Name: k.code, Type: "postcode", Lat: lat, Lon: lon, Locality: loc,
			// More addresses first, so a bare "8001" leads with Zürich's
			// rather than a one-address namesake; capped below "street".
			Importance: 0.15 + math.Min(0.029, math.Log10(float64(s.n))/200)})
	}
	log.Printf("postcodes: %d; relations not indexed: %v", len(pcs), skipped)
	return nil
}
