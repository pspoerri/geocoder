package main

// GET /boundary: an area's outline as a GeoJSON MultiPolygon, so a client can
// draw it and zoom to it. The file stores an area as loose shared ways, so
// the rings are put together here: ways are joined end to end, and a ring
// lying inside an odd number of others is a hole of the one around it.

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
)

type pt = [2]float64 // lon, lat in degrees

// simplifyLine is Douglas-Peucker with both ends kept, so two areas that
// share a way still share its simplified edge. tol is in degrees of latitude.
func simplifyLine(p []pt, tol float64) []pt {
	if tol <= 0 || len(p) < 3 {
		return p
	}
	cos := math.Cos(p[0][1] * math.Pi / 180)
	keep := make([]bool, len(p))
	keep[0], keep[len(p)-1] = true, true
	stack := [][2]int{{0, len(p) - 1}}
	for len(stack) > 0 {
		s := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		ax, ay := p[s[0]][0]*cos, p[s[0]][1]
		bx, by := p[s[1]][0]*cos, p[s[1]][1]
		dx, dy := bx-ax, by-ay
		l2 := dx*dx + dy*dy
		worst, at := 0.0, -1
		for i := s[0] + 1; i < s[1]; i++ {
			px, py := p[i][0]*cos-ax, p[i][1]-ay
			t := 0.0
			if l2 > 0 {
				t = math.Max(0, math.Min(1, (px*dx+py*dy)/l2))
			}
			ex, ey := px-t*dx, py-t*dy
			if d := ex*ex + ey*ey; d > worst {
				worst, at = d, i
			}
		}
		if at >= 0 && worst > tol*tol {
			keep[at] = true
			stack = append(stack, [2]int{s[0], at}, [2]int{at, s[1]})
		}
	}
	out := make([]pt, 0, len(p))
	for i, k := range keep {
		if k {
			out = append(out, p[i])
		}
	}
	return out
}

// stitch joins ways end to end into closed rings. A way that cannot be
// continued is dropped with what was joined to it.
func stitch(ways [][]pt) (rings [][]pt) {
	ends := map[pt][]int{}
	for i, w := range ways {
		ends[w[0]] = append(ends[w[0]], i)
		ends[w[len(w)-1]] = append(ends[w[len(w)-1]], i)
	}
	used := make([]bool, len(ways))
	for i, w := range ways {
		if used[i] {
			continue
		}
		used[i] = true
		ring := append([]pt(nil), w...)
		for ring[0] != ring[len(ring)-1] {
			next := -1
			for _, j := range ends[ring[len(ring)-1]] {
				if !used[j] {
					next = j
					break
				}
			}
			if next < 0 {
				ring = nil
				break
			}
			used[next] = true
			n := ways[next]
			if n[0] != ring[len(ring)-1] {
				n = reversed(n)
			}
			ring = append(ring, n[1:]...)
		}
		if len(ring) >= 4 && signedArea(ring) != 0 {
			rings = append(rings, ring)
		}
	}
	return rings
}

func reversed(p []pt) []pt {
	out := make([]pt, len(p))
	for i, v := range p {
		out[len(p)-1-i] = v
	}
	return out
}

func inRing(p pt, ring []pt) bool {
	in := false
	for i, j := 0, len(ring)-1; i < len(ring); j, i = i, i+1 {
		a, b := ring[i], ring[j]
		if (a[1] > p[1]) != (b[1] > p[1]) && p[0] < a[0]+(p[1]-a[1])*(b[0]-a[0])/(b[1]-a[1]) {
			in = !in
		}
	}
	return in
}

func signedArea(ring []pt) (a float64) {
	for i, j := 0, len(ring)-1; i < len(ring); j, i = i, i+1 {
		a += (ring[j][0] - ring[i][0]) * (ring[j][1] + ring[i][1])
	}
	return a / 2 // > 0: counter-clockwise
}

// polygons groups rings into GeoJSON polygons: exterior first and
// counter-clockwise, holes clockwise (RFC 7946). A ring inside an even number
// of others is an exterior (an island in a lake in the area is one again).
func polygons(rings [][]pt) [][][]pt {
	type box struct{ x0, y0, x1, y1 float64 }
	boxes := make([]box, len(rings))
	for i, r := range rings {
		b := box{r[0][0], r[0][1], r[0][0], r[0][1]}
		for _, p := range r {
			b.x0, b.y0, b.x1, b.y1 = math.Min(b.x0, p[0]), math.Min(b.y0, p[1]), math.Max(b.x1, p[0]), math.Max(b.y1, p[1])
		}
		boxes[i] = b
	}
	// Largest box first: a ring can only lie inside one with a larger box,
	// so each ring is tested against the few that could hold it.
	order := make([]int, len(rings))
	for i := range order {
		order[i] = i
	}
	size := func(i int) float64 { return (boxes[i].x1 - boxes[i].x0) * (boxes[i].y1 - boxes[i].y0) }
	sort.Slice(order, func(a, b int) bool { return size(order[a]) > size(order[b]) })
	depth := make([]int, len(rings))
	parent := make([]int, len(rings))
	for k, i := range order {
		parent[i] = -1
		// ponytail: one probe point per ring; a ring that only touches
		// another at that very vertex could be misfiled.
		probe := pt{(rings[i][0][0] + rings[i][1][0]) / 2, (rings[i][0][1] + rings[i][1][1]) / 2}
		for _, j := range order[:k] {
			b := boxes[j]
			if b.x0 <= boxes[i].x0 && b.y0 <= boxes[i].y0 && b.x1 >= boxes[i].x1 && b.y1 >= boxes[i].y1 && inRing(probe, rings[j]) {
				depth[i]++
				if parent[i] < 0 || size(j) < size(parent[i]) {
					parent[i] = j // the tightest ring around it
				}
			}
		}
	}
	at := map[int]int{}
	var out [][][]pt
	for _, i := range order {
		if depth[i]%2 == 0 {
			if signedArea(rings[i]) < 0 {
				rings[i] = reversed(rings[i])
			}
			at[i] = len(out)
			out = append(out, [][]pt{rings[i]})
		}
	}
	for _, i := range order {
		if depth[i]%2 == 1 {
			if signedArea(rings[i]) > 0 {
				rings[i] = reversed(rings[i])
			}
			if k, ok := at[parent[i]]; ok {
				out[k] = append(out[k], rings[i])
			}
		}
	}
	return out
}

// geoFeature is the /boundary response.
type geoFeature struct {
	Type       string         `json:"type"`
	ID         string         `json:"id"`
	BBox       [4]float64     `json:"bbox"`
	Properties map[string]any `json:"properties"`
	Geometry   struct {
		Type        string   `json:"type"`
		Coordinates [][][]pt `json:"coordinates"`
	} `json:"geometry"`
}

// polygon builds an area's outline. tol < 0 picks a tolerance from the
// area's size (about 1/2000 of its extent: nothing visible is lost when the
// whole area is on screen); 0 is full resolution; > 0 is metres.
// Longitudes continue past 180 for an area across the antimeridian, in the
// geometry and the bbox alike.
func (b *boundaries) polygon(ctx context.Context, id int64, tol float64) (*geoFeature, error) {
	f := &geoFeature{Type: "Feature", ID: osmID("r", id)}
	var level int
	var name, wikidata string
	err := b.db.QueryRowContext(ctx, `SELECT a.level, a.name, a.wikidata, r.minlon, r.minlat, r.maxlon, r.maxlat
		FROM areas a JOIN area_box r ON r.id = a.id WHERE a.id = ?`, id).
		Scan(&level, &name, &wikidata, &f.BBox[0], &f.BBox[1], &f.BBox[2], &f.BBox[3])
	if err != nil {
		return nil, err
	}
	switch {
	case tol < 0:
		tol = math.Max(f.BBox[2]-f.BBox[0], f.BBox[3]-f.BBox[1]) / 2000
	case tol > 0:
		tol /= 111320 // metres per degree of latitude
	}
	rows, err := b.db.QueryContext(ctx, `SELECT w.pts FROM area_ways a JOIN ways w ON w.id = a.way WHERE a.area = ?`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	west := fix(f.BBox[0]) - 10 // the box is rounded outward; a hair more for safety
	var ways [][]pt
	for rows.Next() {
		var raw sql.RawBytes
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var line []pt
		var x, y int64
		for len(raw) > 0 {
			dx, k := binary.Varint(raw)
			if k <= 0 {
				break
			}
			dy, k2 := binary.Varint(raw[k:])
			if k2 <= 0 {
				break
			}
			raw = raw[k+k2:]
			x, y = x+dx, y+dy
			ux := west + ((x-west)%fixFull+fixFull)%fixFull // east of the box's west edge
			line = append(line, pt{float64(ux) / 1e7, float64(y) / 1e7})
		}
		if len(line) >= 2 {
			ways = append(ways, simplifyLine(line, tol))
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	f.Properties = map[string]any{"name": name, "admin_level": level, "type": levelType(level), "attribution": attribution}
	if wikidata != "" {
		f.Properties["wikidata"] = wikidata
	}
	f.Geometry.Type = "MultiPolygon"
	f.Geometry.Coordinates = polygons(stitch(ways))
	if len(f.Geometry.Coordinates) == 0 {
		// Simplifying a closed way can reduce it to its two identical
		// endpoints. Retry once, after the exhausted rows release the
		// connection, so a coarse tolerance still yields a drawable area.
		if tol > 0 {
			return b.polygon(ctx, id, 0)
		}
		return nil, errors.New("boundary has no valid rings")
	}
	return f, nil
}

func boundaryHandler(w http.ResponseWriter, r *http.Request) {
	if bounds == nil {
		http.Error(w, "no boundaries served", http.StatusNotFound)
		return
	}
	q := r.URL.Query()
	id, err := strconv.ParseInt(strings.TrimPrefix(q.Get("id"), "r"), 10, 64)
	if err != nil {
		http.Error(w, "invalid id (want a result's `boundary`, e.g. r1691046)", http.StatusBadRequest)
		return
	}
	tol := -1.0
	if s := q.Get("tolerance"); s != "" {
		if tol, err = strconv.ParseFloat(s, 64); err != nil || !isFinite(tol) || tol < 0 {
			http.Error(w, "invalid tolerance (metres, >= 0; 0 = full resolution)", http.StatusBadRequest)
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), queryTimeout)
	defer cancel()
	f, err := bounds.polygon(ctx, id, tol)
	if err == sql.ErrNoRows {
		http.Error(w, "no such boundary", http.StatusNotFound)
		return
	}
	if err != nil {
		writeQueryError(w, r, "boundary", err)
		return
	}
	writeJSON(w, f)
}
