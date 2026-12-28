package main

// The boundaries file is a small SQLite sidecar to the index: the outlines of
// the administrative areas (OSM admin_level 2–8) at full resolution, so a
// point can be answered with the chain of areas that contain it — Horgen,
// Bezirk Horgen, Zürich, Schweiz — instead of the nearest label.
//
// Ways are stored once and shared: a national border is also a canton's and a
// commune's. An area is just its set of ways. Point-in-area is even-odd ray
// casting over those ways' edges, which needs neither ring assembly nor
// inner/outer roles: an enclave's ring toggles the count back.

import (
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/paulmach/osm"
	"github.com/paulmach/osm/osmpbf"
)

const boundarySchema = `
CREATE TABLE ways(id INTEGER PRIMARY KEY, pts BLOB NOT NULL);
CREATE TABLE areas(
  id INTEGER PRIMARY KEY, -- OSM relation id
  level INTEGER NOT NULL, name TEXT NOT NULL, names TEXT, wikidata TEXT,
  iso TEXT,               -- ISO 3166-1 alpha-2, countries only
  btype TEXT, blat REAL, blon REAL -- the index row for this area, when one exists
);
CREATE TABLE area_ways(area INTEGER, way INTEGER, minlat INTEGER, maxlat INTEGER,
  PRIMARY KEY(area, way)) WITHOUT ROWID;
CREATE VIRTUAL TABLE area_box USING rtree(id, minlat, maxlat, minlon, maxlon);
`

// Coordinates are fixed-point 1e-7 degrees (OSM's own resolution).
const (
	fixHalf = 180e7
	fixFull = 360e7
)

func fix(deg float64) int64 {
	if deg < 0 {
		return int64(deg*1e7 - 0.5)
	}
	return int64(deg*1e7 + 0.5)
}

// encodePts packs lon,lat pairs as zigzag varint deltas: ~3 bytes a point.
func encodePts(pts [][2]int64) []byte {
	b := make([]byte, 0, len(pts)*4)
	var px, py int64
	for _, p := range pts {
		b = binary.AppendVarint(b, p[0]-px)
		b = binary.AppendVarint(b, p[1]-py)
		px, py = p[0], p[1]
	}
	return b
}

// crossings counts the edges of one encoded way crossed by a ray going east
// from (x, y). Longitudes are taken relative to the point, and an edge longer
// than half the globe is the antimeridian seam, not a real edge — so Chukotka
// and Fiji work as long as an area is narrower than 180°.
func crossings(pts []byte, x, y int64) (n int) {
	var cx, cy, px, py int64
	for i := 0; len(pts) > 0; i++ {
		dx, k := binary.Varint(pts)
		if k <= 0 {
			break
		}
		dy, k2 := binary.Varint(pts[k:])
		if k2 <= 0 {
			break
		}
		pts = pts[k+k2:]
		cx, cy = cx+dx, cy+dy
		ux := x + ((cx-x)%fixFull+fixFull+fixHalf)%fixFull - fixHalf
		// Half-open in y, so a ray through a shared vertex counts once.
		if d := ux - px; i > 0 && (py > y) != (cy > y) && d <= fixHalf && d >= -fixHalf {
			if float64(x) < float64(px)+float64(y-py)*float64(d)/float64(cy-py) {
				n++
			}
		}
		px, py = ux, cy
	}
	return n
}

// levelType names an admin_level the way classifyRelation types its rows,
// except that level 5 is told apart from 6.
func levelType(level int) string {
	switch {
	case level <= 2:
		return "country"
	case level <= 4:
		return "state"
	case level == 5:
		return "region" // Verwaltungsregion, Regierungsbezirk: between state and county
	case level <= 6:
		return "county"
	}
	return "municipality"
}

// --- build ---

type bArea struct {
	id                         int64
	level                      int
	name, names, wikidata, iso string
	ways                       []osm.WayID
}

type bWay struct {
	first, last    osm.NodeID
	minLat, maxLat int64
	// Longitude extent twice: as is, and with the western hemisphere moved
	// east of 180, so an area across the antimeridian gets a narrow box.
	minLon, maxLon, minLonE, maxLonE int64
	ok                               bool
}

func boundaryArea(r *osm.Relation) (bArea, bool) {
	tags := r.TagMap()
	level := atoi(tags["admin_level"])
	if tags["boundary"] != "administrative" || level < 2 || level > 8 || tags["name"] == "" {
		return bArea{}, false
	}
	a := bArea{id: int64(r.ID), level: level, name: tags["name"], wikidata: tags["wikidata"]}
	if level == 2 {
		a.iso = tags["ISO3166-1"]
		if a.iso == "" {
			a.iso = tags["ISO3166-1:alpha2"]
		}
	}
	if names, _ := localizedNames(tags, a.name); names != nil {
		j, _ := json.Marshal(names)
		a.names = string(j)
	}
	seen := map[osm.WayID]bool{}
	for _, m := range r.Members {
		// Every way member, inner rings included. ponytail: outlines built
		// from sub-relations are not followed; they fail the closed check.
		if id := osm.WayID(m.Ref); m.Type == osm.TypeWay && !seen[id] {
			seen[id] = true
			a.ways = append(a.ways, id)
		}
	}
	return a, len(a.ways) > 0
}

func scanPBF(path string, nodes, ways, relations bool, fn func(osm.Object)) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	s := osmpbf.New(context.Background(), f, runtime.GOMAXPROCS(-1))
	defer s.Close()
	s.SkipNodes, s.SkipWays, s.SkipRelations = !nodes, !ways, !relations
	for s.Scan() {
		fn(s.Object())
	}
	return s.Err()
}

func buildBoundaries(args []string) {
	fs := flag.NewFlagSet("boundaries", flag.ExitOnError)
	in := fs.String("in", "", "located .osm.pbf (same input as build)")
	out := fs.String("out", "boundaries.sqlite", "boundaries file to write")
	indexPath := fs.String("index", "", "index file; links each area to its row there")
	embed := fs.Bool("embed", false, "also copy the boundaries into the -index file, which then needs no separate file")
	fs.Parse(args)
	if *in == "" {
		log.Fatal("boundaries: -in is required")
	}
	if *embed && *indexPath == "" {
		log.Fatal("boundaries: -embed needs -index")
	}
	var base *Index
	if *indexPath != "" {
		var err error
		if base, err = OpenReadOnlyIndex(*indexPath); err != nil {
			log.Fatalf("open index: %v", err)
		}
	}
	os.Remove(*out)
	db, err := sql.Open("sqlite", *out)
	if err != nil {
		log.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`PRAGMA journal_mode=OFF; PRAGMA synchronous=OFF;` + boundarySchema); err != nil {
		log.Fatal(err)
	}

	var areas []bArea
	meta := map[osm.WayID]*bWay{}
	if err := scanPBF(*in, false, false, true, func(o osm.Object) {
		if a, ok := boundaryArea(o.(*osm.Relation)); ok {
			areas = append(areas, a)
			for _, w := range a.ways {
				meta[w] = &bWay{}
			}
		}
	}); err != nil {
		log.Fatal(err)
	}
	log.Printf("boundaries: %d areas, %d ways; reading ways ...", len(areas), len(meta))

	tx, err := db.Begin()
	if err != nil {
		log.Fatal(err)
	}
	insWay, _ := tx.Prepare(`INSERT INTO ways(id, pts) VALUES(?, ?)`)
	if err := scanPBF(*in, false, true, false, func(o osm.Object) {
		w := o.(*osm.Way)
		m := meta[w.ID]
		if m == nil || len(w.Nodes) < 2 {
			return
		}
		pts := make([][2]int64, 0, len(w.Nodes))
		for _, n := range w.Nodes {
			if n.Lat == 0 && n.Lon == 0 {
				return // node outside the extract: the way stays !ok
			}
			pts = append(pts, [2]int64{fix(n.Lon), fix(n.Lat)})
		}
		*m = bWay{first: w.Nodes[0].ID, last: w.Nodes[len(w.Nodes)-1].ID, ok: true,
			minLat: pts[0][1], maxLat: pts[0][1],
			minLon: fixFull, maxLon: -fixFull, minLonE: fixFull, maxLonE: -fixFull}
		for _, p := range pts {
			e := p[0]
			if e < 0 {
				e += fixFull
			}
			m.minLat, m.maxLat = min(m.minLat, p[1]), max(m.maxLat, p[1])
			m.minLon, m.maxLon = min(m.minLon, p[0]), max(m.maxLon, p[0])
			m.minLonE, m.maxLonE = min(m.minLonE, e), max(m.maxLonE, e)
		}
		if _, err := insWay.Exec(int64(w.ID), encodePts(pts)); err != nil {
			log.Fatal(err)
		}
	}); err != nil {
		log.Fatal(err)
	}

	insArea, _ := tx.Prepare(`INSERT INTO areas VALUES(?,?,?,?,?,?,?,?,?)`)
	insBox, _ := tx.Prepare(`INSERT INTO area_box VALUES(?,?,?,?,?)`)
	insAW, _ := tx.Prepare(`INSERT INTO area_ways VALUES(?,?,?,?)`)
	open, linked := 0, 0
	for _, a := range areas {
		box, ok := areaBox(a, meta)
		if !ok {
			open++ // would answer wrongly; no answer is better
			if a.level <= 4 {
				log.Printf("boundaries: open outline, skipped: level %d %s (r%d)", a.level, a.name, a.id)
			}
			continue
		}
		var btype any
		var blat, blon any
		if base != nil {
			if t, lat, lon, ok := baseRow(base, a, box); ok {
				btype, blat, blon = t, lat, lon
				linked++
			}
		}
		if _, err := insArea.Exec(a.id, a.level, a.name, a.names, a.wikidata, a.iso, btype, blat, blon); err != nil {
			log.Fatal(err)
		}
		// The R*Tree stores 32-bit floats and rounds outward on its own.
		if _, err := insBox.Exec(a.id, float64(box[0])/1e7, float64(box[1])/1e7, float64(box[2])/1e7, float64(box[3])/1e7); err != nil {
			log.Fatal(err)
		}
		for _, w := range a.ways {
			if _, err := insAW.Exec(a.id, int64(w), meta[w].minLat, meta[w].maxLat); err != nil {
				log.Fatal(err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		log.Fatal(err)
	}
	if err := writeMeta(db, *in); err != nil {
		log.Fatal(err)
	}
	// Ways only referenced by skipped areas stay in the file; they are few.
	log.Printf("boundaries: wrote %d areas (%d linked to an index row), skipped %d with an open outline -> %s",
		len(areas)-open, linked, open, *out)
	if err := db.Close(); err != nil {
		log.Fatal(err)
	}
	if base != nil {
		base.Close()
	}
	if *embed {
		if err := embedBoundaries(*indexPath, *out); err != nil {
			log.Fatalf("boundaries: embed: %v", err)
		}
		log.Printf("boundaries: embedded into %s", *indexPath)
	}
}

// embedBoundaries copies a boundaries file's tables into the index file, so
// one upload carries both and they cannot drift apart. The index keeps its
// own meta table. Not while the index is being served.
func embedBoundaries(indexPath, side string) error {
	db, err := sql.Open("sqlite", indexPath)
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1) // ATTACH is per connection
	for _, q := range []string{
		`ATTACH DATABASE '` + strings.ReplaceAll(side, "'", "''") + `' AS b`,
		// "main.": an unqualified name would fall through to the attached
		// file and drop the tables we are about to copy.
		`DROP TABLE IF EXISTS main.ways; DROP TABLE IF EXISTS main.areas; DROP TABLE IF EXISTS main.area_ways; DROP TABLE IF EXISTS main.area_box`,
		boundarySchema,
		`INSERT INTO ways SELECT * FROM b.ways`,
		`INSERT INTO areas SELECT * FROM b.areas`,
		`INSERT INTO area_ways SELECT * FROM b.area_ways`,
		`INSERT INTO area_box SELECT * FROM b.area_box`,
		`DETACH DATABASE b`,
	} {
		if _, err := db.Exec(q); err != nil {
			return err
		}
	}
	return nil
}

// areaBox returns minlat, maxlat, minlon, maxlon (fixed-point; maxlon may
// exceed 180° for an area across the antimeridian), and false when the ways
// do not close up into rings: every end node must be shared by an even number
// of way ends.
func areaBox(a bArea, meta map[osm.WayID]*bWay) (box [4]int64, ok bool) {
	ends := map[osm.NodeID]int{}
	b := bWay{minLat: fixFull, maxLat: -fixFull, minLon: fixFull, maxLon: -fixFull, minLonE: fixFull, maxLonE: -fixFull}
	for _, id := range a.ways {
		m := meta[id]
		if !m.ok {
			return box, false
		}
		ends[m.first]++
		ends[m.last]++
		b.minLat, b.maxLat = min(b.minLat, m.minLat), max(b.maxLat, m.maxLat)
		b.minLon, b.maxLon = min(b.minLon, m.minLon), max(b.maxLon, m.maxLon)
		b.minLonE, b.maxLonE = min(b.minLonE, m.minLonE), max(b.maxLonE, m.maxLonE)
	}
	for _, n := range ends {
		if n%2 != 0 {
			return box, false
		}
	}
	if b.maxLonE-b.minLonE < b.maxLon-b.minLon {
		b.minLon, b.maxLon = b.minLonE, b.maxLonE
	}
	return [4]int64{b.minLat, b.maxLat, b.minLon, b.maxLon}, true
}

// levelTypes lists, per admin level, the index types an area's own row can
// have, best first: its boundary relation, or the place node that made the
// relation a duplicate at build (the town of Horgen for the commune).
var levelTypes = map[string][]string{
	"country":      {"country"},
	"state":        {"state", "region", "province", "city", "county"},
	"county":       {"county", "city", "town", "state", "province"},
	"region":       {"county", "city", "town", "state", "province"},
	"municipality": {"municipality", "city", "town", "village", "suburb", "hamlet"},
}

// baseRow finds the index row that is this area: same relation, else same
// Wikidata entity, else same name, among rows inside the area's box. The row
// is remembered by (type, lat, lon), which features_type_loc serves and which,
// unlike a rowid, survives an index rebuild from the same data.
func baseRow(base *Index, a bArea, box [4]int64) (typ string, lat, lon float64, ok bool) {
	types := levelTypes[levelType(a.level)]
	args := make([]any, 0, 10)
	for i := 0; i < 6; i++ {
		args = append(args, types[min(i, len(types)-1)])
	}
	minLon, maxLon := float64(box[2])/1e7, float64(box[3])/1e7
	if maxLon > 180 {
		minLon, maxLon = -180, 180
	}
	args = append(args, float64(box[0])/1e7, float64(box[1])/1e7, minLon, maxLon)
	rows, err := base.Query(`SELECT type, lat, lon, name, wikidata, osm FROM features INDEXED BY features_type_loc
		WHERE type IN (?,?,?,?,?,?) AND lat BETWEEN ? AND ? AND lon BETWEEN ? AND ?`, args...)
	if err != nil {
		log.Fatalf("boundaries: index lookup: %v", err)
	}
	defer rows.Close()
	best, key, rel := 0, foldKey(a.name), osmID("r", a.id)
	for rows.Next() {
		var t, name, wd, osmid string
		var la, lo float64
		if err := rows.Scan(&t, &la, &lo, &name, &wd, &osmid); err != nil {
			log.Fatal(err)
		}
		score := 0
		switch {
		case osmid == rel:
			score = 300
		case wd != "" && wd == a.wikidata:
			score = 200
		case foldKey(name) == key:
			score = 100
		default:
			continue
		}
		for i, want := range types {
			if t == want {
				score -= i
			}
		}
		if score > best {
			best, typ, lat, lon, ok = score, t, la, lo, true
		}
	}
	return
}

// --- lookup ---

// AdminArea is one link of a feature's admin chain.
type AdminArea struct {
	Name       string  `json:"name"`
	NameEn     string  `json:"name_en,omitempty"`
	Type       string  `json:"type"`
	AdminLevel int     `json:"admin_level,omitempty"`
	Lat        float64 `json:"lat,omitempty"`
	Lon        float64 `json:"lon,omitempty"`
	Wikidata   string  `json:"wikidata,omitempty"`
	OSM        string  `json:"osm_id,omitempty"`
	Boundary   string  `json:"boundary,omitempty"` // id for GET /boundary: the OSM relation, "r" + id

	box [4]float64 // minLon, minLat, maxLon, maxLat: the area's real extent
}

type boundaries struct {
	db   *sql.DB
	base *Index // optional: resolves an area to its row in the index
}

// bounds is set once at startup; nil when no boundaries file is served.
var bounds *boundaries

func openBoundaries(path string, base *Index) (*boundaries, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(abs); err != nil {
		return nil, err
	}
	u := url.URL{Scheme: "file", Path: abs, RawQuery: "mode=ro&immutable=1"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	if !hasBoundaries(db) {
		db.Close()
		return nil, errors.New("no boundary tables in " + path)
	}
	return &boundaries{db: db, base: base}, nil
}

// hasBoundaries reports whether a database carries the boundary tables: a
// boundaries file, or an index they were embedded into.
func hasBoundaries(db *sql.DB) bool {
	var n int
	return db.QueryRow(`SELECT count(*) FROM areas`).Scan(&n) == nil && n > 0
}

// inside reports whether the point (fixed-point) lies in the area.
func (b *boundaries) inside(ctx context.Context, area, x, y int64) (bool, error) {
	rows, err := b.db.QueryContext(ctx, `SELECT w.pts FROM area_ways a JOIN ways w ON w.id = a.way
		WHERE a.area = ? AND a.minlat <= ? AND a.maxlat >= ?`, area, y, y)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var pts sql.RawBytes
		if err := rows.Scan(&pts); err != nil {
			return false, err
		}
		n += crossings(pts, x, y)
	}
	return n%2 == 1, rows.Err()
}

// chain returns the areas containing the point, finest first, and the ISO
// codes of the countries claiming it (one, or two for Crimea; the chain lists
// only one: `country` if it is among them, else the lowest relation id). Each area is the index row for it
// when the file links one (so it carries that row's names and position), else
// the boundary relation's own name.
func (b *boundaries) chain(ctx context.Context, lat, lon float64, lang, country string) (out []AdminArea, isos []string, err error) {
	rows, err := b.db.QueryContext(ctx, `SELECT a.id, a.level, a.name, a.names, a.wikidata, a.iso, a.btype, a.blat, a.blon,
			r.minlon, r.minlat, r.maxlon, r.maxlat
		FROM area_box r JOIN areas a ON a.id = r.id
		WHERE r.minlat <= ?1 AND r.maxlat >= ?1
		  AND ((r.minlon <= ?2 AND r.maxlon >= ?2) OR (r.minlon <= ?2 + 360 AND r.maxlon >= ?2 + 360))`, lat, lon)
	if err != nil {
		return nil, nil, err
	}
	type cand struct {
		id         int64
		level      int
		names, iso sql.NullString
		btype      sql.NullString
		blat, blon sql.NullFloat64
		a          AdminArea
	}
	var cands []cand
	for rows.Next() {
		var c cand
		if err := rows.Scan(&c.id, &c.level, &c.a.Name, &c.names, &c.a.Wikidata, &c.iso, &c.btype, &c.blat, &c.blon,
			&c.a.box[0], &c.a.box[1], &c.a.box[2], &c.a.box[3]); err != nil {
			rows.Close()
			return nil, nil, err
		}
		cands = append(cands, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	// Finest first; the relation id makes overlapping claims (Crimea)
	// deterministic.
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].level != cands[j].level {
			return cands[i].level > cands[j].level
		}
		if pi, pj := strings.EqualFold(cands[i].iso.String, country), strings.EqualFold(cands[j].iso.String, country); pi != pj && country != "" {
			return pi
		}
		return cands[i].id < cands[j].id
	})
	x, y := fix(lon), fix(lat)
	countries := 0
	for _, c := range cands {
		in, err := b.inside(ctx, c.id, x, y)
		if err != nil {
			return nil, nil, err
		}
		if !in {
			continue
		}
		a := c.a
		a.Type, a.AdminLevel, a.OSM = levelType(c.level), c.level, osmID("r", c.id)
		a.Boundary = a.OSM
		var names map[string]string
		if c.names.String != "" {
			json.Unmarshal([]byte(c.names.String), &names)
		}
		if b.base != nil && c.btype.Valid {
			f, err := scanFeature(b.base.QueryRowContext(ctx, `SELECT `+b.base.cols()+` FROM features f
				WHERE f.type = ? AND f.lat = ? AND f.lon = ? LIMIT 1`, c.btype.String, c.blat.Float64, c.blon.Float64))
			if err == nil {
				// The type stays the area's: the district of Visp is a
				// county even where its row is the town of Visp.
				a.Name, a.Lat, a.Lon, a.Wikidata, a.OSM = f.Name, f.Lat, f.Lon, f.Wikidata, f.OSM
				names = f.Names
			} else if err != sql.ErrNoRows { // no row: file built against another index; keep the relation's name
				return nil, nil, err
			}
		}
		a.NameEn = names["en"]
		if lang != "" && names[lang] != "" {
			a.Name = names[lang]
		}
		if c.level == 2 {
			countries++
			if c.iso.String != "" {
				isos = append(isos, strings.ToUpper(c.iso.String))
			}
			if countries > 1 {
				continue // one country per chain
			}
		}
		out = append(out, a)
	}
	return out, isos, nil
}

// continent names the continent of a point from its timezone (country: the
// zone's own, so French Guiana is GF, not FR), which follows
// geography where a country table cannot: Vladivostok is Asia, Cayenne South
// America. ponytail: English names only; Hawaii lands in Oceania and all of
// Istanbul in Europe, as the tz database files them.
func continent(tz, country string) string {
	area, _, _ := strings.Cut(tz, "/")
	switch area {
	case "Europe", "Asia", "Africa", "Antarctica":
		return area
	case "Arctic":
		return "Europe" // Longyearbyen
	case "Australia", "Pacific":
		return "Oceania"
	case "America":
		if strings.Contains("AR BO BR CL CO EC FK GF GY PY PE SR UY VE", country) && country != "" {
			return "South America"
		}
		return "North America"
	case "Atlantic":
		switch tz {
		case "Atlantic/Bermuda":
			return "North America"
		case "Atlantic/Stanley", "Atlantic/South_Georgia":
			return "South America"
		case "Atlantic/Cape_Verde", "Atlantic/St_Helena":
			return "Africa"
		}
		return "Europe" // Iceland, Faroe, Azores, Madeira, Canaries
	case "Indian":
		switch tz {
		case "Indian/Maldives", "Indian/Chagos", "Indian/Christmas", "Indian/Cocos":
			return "Asia"
		case "Indian/Kerguelen":
			return "Antarctica"
		}
		return "Africa" // Madagascar, Mauritius, Réunion, Seychelles, Comoros
	}
	return ""
}
