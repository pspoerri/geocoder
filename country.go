package main

import "database/sql"

// fillCountry gives features without an addr:country tag a best-effort country
// code from nearby features that do have one. OSM tags addr:country on fewer
// than 1 in 5 features, so most places/POIs would otherwise show no country.
// We bucket the tagged features into a coarse grid (the majority country per
// ~11 km cell) and assign every country-less feature the country of its cell,
// or of the nearest populated cell.
// ponytail: nearest-cell, not polygon containment — wrong only for features far
// from any tagged neighbour (remote, or right on a border); admin-boundary
// point-in-polygon is the exact upgrade.
func fillCountry(db *sql.DB) error {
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
