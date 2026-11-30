package main

import (
	"bufio"
	"database/sql"
	_ "embed"
	"log"
	"strings"

	"github.com/ringsaturn/tzf"
)

// zone.tab is IANA's timezone→country table (public domain), vendored so the
// mapping doesn't depend on the host OS. tzf's polygons are per-country zone
// names (Europe/Vaduz, Europe/Busingen, ...), so this mapping is 1:1.
//
//go:embed zone.tab
var zoneTab string

// zoneCountry parses zone.tab into a timezone-name → ISO-3166 alpha-2 map.
// A zone listed under several countries (none today) is dropped as ambiguous.
func zoneCountry() map[string]string {
	m := map[string]string{}
	ambiguous := map[string]bool{}
	sc := bufio.NewScanner(strings.NewReader(zoneTab))
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) < 3 {
			continue
		}
		cc, tz := f[0], f[2]
		if prev, ok := m[tz]; ok && prev != cc {
			delete(m, tz)
			ambiguous[tz] = true
		}
		if !ambiguous[tz] {
			m[tz] = cc
		}
	}
	return m
}

// fillCountry gives features without an addr:country tag a country code. OSM
// tags addr:country on fewer than 1 in 5 features, so most places/POIs would
// otherwise show no country.
//
// Primary source: the point's IANA timezone (tzf, already a dependency for
// serving). tzf's polygons are built from OSM admin boundaries and its zone
// names are per-country, so timezone → zone.tab country is an exact border
// oracle — a summit 2 km inside Switzerland gets CH even when every tagged
// neighbour is an Italian mountain hut.
//
// Fallback (Etc/* ocean zones, zones missing from zone.tab): the previous
// scheme — majority country per ~11 km grid cell of already-tagged features,
// else the nearest populated cell.
func fillCountry(db *sql.DB) error {
	if err := fillCountryTZ(db); err != nil {
		return err
	}
	return fillCountryNeighbors(db)
}

// fillCountryTZ resolves country-less features via timezone point-in-polygon.
// Best-effort: if the finder can't initialise we just leave everything to the
// neighbour fallback.
func fillCountryTZ(db *sql.DB) error {
	finder, err := tzf.NewDefaultFinder()
	if err != nil {
		log.Printf("fill country: no timezone finder (%v), using neighbour fallback only", err)
		return nil
	}
	zc := zoneCountry()

	if _, err := db.Exec(`CREATE TABLE country_fix(id INTEGER PRIMARY KEY, country TEXT)`); err != nil {
		return err
	}
	// Chunked keyset scan so no read cursor is open while we write.
	const chunk = 200000
	type idCode struct {
		id   int64
		code string
	}
	lastID := int64(-1)
	for {
		rows, err := db.Query(`SELECT id, lat, lon FROM features
			WHERE country = '' AND id > ? ORDER BY id LIMIT ?`, lastID, chunk)
		if err != nil {
			return err
		}
		var resolved []idCode
		n := 0
		for rows.Next() {
			var id int64
			var lat, lon float64
			if err := rows.Scan(&id, &lat, &lon); err != nil {
				rows.Close()
				return err
			}
			lastID, n = id, n+1
			if c := zc[finder.GetTimezoneName(lon, lat)]; c != "" {
				resolved = append(resolved, idCode{id, c})
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(resolved) > 0 {
			tx, err := db.Begin()
			if err != nil {
				return err
			}
			ins, err := tx.Prepare(`INSERT INTO country_fix(id, country) VALUES(?, ?)`)
			if err != nil {
				tx.Rollback()
				return err
			}
			for _, r := range resolved {
				if _, err := ins.Exec(r.id, r.code); err != nil {
					ins.Close()
					tx.Rollback()
					return err
				}
			}
			ins.Close()
			if err := tx.Commit(); err != nil {
				return err
			}
		}
		if n < chunk {
			break
		}
	}

	if _, err := db.Exec(`UPDATE features SET country = cf.country
		FROM country_fix cf WHERE features.id = cf.id`); err != nil {
		return err
	}
	_, err = db.Exec(`DROP TABLE country_fix`)
	return err
}

// fillCountryNeighbors is the pre-timezone scheme, now only mopping up what
// the timezone pass couldn't place (ocean features, unmapped zones). We bucket
// tagged features into a coarse grid (the majority country per ~11 km cell)
// and assign every remaining country-less feature the country of its cell, or
// of the nearest populated cell.
func fillCountryNeighbors(db *sql.DB) error {
	const cell = 0.1

	// 1. Majority country per cell, from features that already carry one.
	rows, err := db.Query(`SELECT cast(floor(lat/?) AS int), cast(floor(lon/?) AS int), country, count(*)
		FROM features WHERE country <> '' GROUP BY 1, 2, 3`, cell, cell)
	if err != nil {
		return err
	}
	raster := map[[2]int]string{}
	bestN := map[[2]int]int{}
	for rows.Next() {
		var x, y, n int
		var c string
		if err := rows.Scan(&x, &y, &c, &n); err != nil {
			rows.Close()
			return err
		}
		if k := [2]int{x, y}; n > bestN[k] {
			bestN[k], raster[k] = n, c
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if len(raster) == 0 {
		return nil // nothing tagged → nothing to propagate
	}

	// 2. Resolve a country for every cell holding a country-less feature: its
	//    own cell's country, else the nearest populated cell. Collect first so
	//    no read cursor is open while we write.
	er, err := db.Query(`SELECT DISTINCT cast(floor(lat/?) AS int), cast(floor(lon/?) AS int)
		FROM features WHERE country = ''`, cell, cell)
	if err != nil {
		return err
	}
	type cellCode struct {
		x, y int
		code string
	}
	var resolved []cellCode
	for er.Next() {
		var x, y int
		if err := er.Scan(&x, &y); err != nil {
			er.Close()
			return err
		}
		c, ok := raster[[2]int{x, y}]
		if !ok {
			c = nearestCountry(raster, x, y)
		}
		if c != "" {
			resolved = append(resolved, cellCode{x, y, c})
		}
	}
	er.Close()
	if err := er.Err(); err != nil {
		return err
	}

	// 3. Stage the cell→country map, then fill in one set-based UPDATE.
	if _, err := db.Exec(`CREATE TABLE cell_country(cx INT, cy INT, country TEXT, PRIMARY KEY(cx, cy))`); err != nil {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	ins, err := tx.Prepare(`INSERT INTO cell_country(cx, cy, country) VALUES(?, ?, ?)`)
	if err != nil {
		return err
	}
	for _, r := range resolved {
		if _, err := ins.Exec(r.x, r.y, r.code); err != nil {
			ins.Close()
			return err
		}
	}
	ins.Close()
	if err := tx.Commit(); err != nil {
		return err
	}

	if _, err := db.Exec(`UPDATE features
		SET country = (SELECT country FROM cell_country
		               WHERE cx = cast(floor(features.lat/?) AS int)
		                 AND cy = cast(floor(features.lon/?) AS int))
		WHERE country = ''
		  AND EXISTS (SELECT 1 FROM cell_country
		              WHERE cx = cast(floor(features.lat/?) AS int)
		                AND cy = cast(floor(features.lon/?) AS int))`,
		cell, cell, cell, cell); err != nil {
		return err
	}
	_, err = db.Exec(`DROP TABLE cell_country`)
	return err
}

// nearestCountry returns the country of the nearest populated cell to (cx, cy)
// by Chebyshev rings, or "" if none within ~50 cells (~550 km).
func nearestCountry(raster map[[2]int]string, cx, cy int) string {
	for r := 1; r <= 50; r++ {
		for dx := -r; dx <= r; dx++ {
			for dy := -r; dy <= r; dy++ {
				if max(absi(dx), absi(dy)) != r {
					continue // ring shell only
				}
				if c, ok := raster[[2]int{cx + dx, cy + dy}]; ok {
					return c
				}
			}
		}
	}
	return ""
}
