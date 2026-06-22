# Geocoder + Timezone — Design

Date: 2026-06-22
Status: approved (brainstorm), pending spec review

## Goal

A single Go binary that serves **forward geocoding** (text → coordinates) and
**timezone** lookups over a compact, planet-scale index built offline from
OpenStreetMap. Reverse geocoding is a deferred phase-2 add-on.

## Locked decisions

| Question | Decision |
|----------|----------|
| Primary direction | Forward (text → coords). Reverse deferred to phase 2. |
| Granularity | Place + POI + **street**. No house numbers. |
| Coverage | Whole planet. |
| Matching | Typo-tolerant, importance-ranked. |
| Index engine | SQLite **FTS5**, pure-Go `modernc.org/sqlite`. |
| Timezone | `github.com/ringsaturn/tzf`. |
| Build pipeline | `osmium` prefilter → Go indexer (`paulmach/osm`) → SQLite. |
| Deployment | One static binary, read-only index file, stateless. |
| Size budget | 20–80 GB. Streets are the bulk and the first thing shed if over. |

## Served system (Go)

One static binary. Opens the index file read-only, loads `tzf` into memory.
Stateless → scale by copying the index file to N boxes. Relies on OS page
cache; first queries warm.

### API

- `GET /search?q=&limit=&lang=` → ranked array of
  `{name, type, lat, lon, country, locality, importance, timezone}`.
- `GET /timezone?lat=&lon=` → `{timezone}`. Ships in phase 1, standalone.
- `GET /reverse?lat=&lon=` → **phase 2** (nearest named feature + timezone).

## Index engine — SQLite FTS5

`modernc.org/sqlite` (pure Go → no cgo, trivial static binary + cross-compile).
FTS5 provides the inverted index + BM25 ranking; we don't own a search engine.

- **One FTS5 index** to start: `unicode61` tokenizer with diacritics folding
  (`remove_diacritics 2`, so "Zürich" ≈ "Zurich"), prefix matching enabled.
  `// ponytail:` one index — validate typo recall against a small query-test
  set; add a `trigram` fallback index **only if** recall is measurably bad.
- **Rank** = blend of FTS5 `bm25()` relevance and the precomputed `importance`
  score. Exact weighting is a tuning knob, not a design commitment.
- **Upgrade paths:** cgo `mattn/go-sqlite3` if `modernc` reads too slow;
  edit-distance rerank over FTS candidates if trigram fuzzy is still too weak.

### Schema (sketch)

```
features(
  id        INTEGER PRIMARY KEY,
  name      TEXT,
  type      TEXT,      -- city|town|village|suburb|poi|street|...
  lat       REAL,
  lon       REAL,
  importance REAL,
  country   TEXT,      -- best-effort context
  locality  TEXT       -- nearest settlement, best-effort context
)
features_fts  -- FTS5 over (name, locality, country), external-content on features
```

## Timezone — `tzf`

Maintained Go lib, ships compressed `timezone-boundary-builder` polygons
(~tens of MB), sub-µs point lookups. Look up tz for each result's lat/lon.
Rung-4 of the ladder: a dependency does exactly this — no hand-rolled
point-in-polygon.

## Build pipeline (offline, run rarely)

```
planet.osm.pbf
  └─ osmium tags-filter   (keep named places, POIs, named highways)
  └─ osmium add-locations-to-ways
       └─ filtered extract (small, with geometries)
            └─ Go indexer (paulmach/osm)  → SQLite + FTS5
```

`osmium` (standard OSM CLI, **build-time only**) does the genuinely hard part:
resolving ~9B node coordinates at planet scale. Nothing non-Go ships in the
running service.

### Feature selection (high level; exact tag lists live in code)

- **Places:** nodes/relations with `place=country|state|region|city|town|
  village|hamlet|suburb|neighbourhood|locality` + `name`.
- **POIs:** nodes/ways with `name` + a primary tag (`amenity`, `shop`,
  `tourism`, `leisure`, `historic`, `natural=peak`, `railway=station`,
  `aeroway`, …).
- **Streets:** ways with `highway=*` + `name`, **deduped to one row per
  (name, nearest settlement)** to control size.

### Importance score (for ranking)

Heuristic = f(place type, `population`, Wikidata presence).
`// ponytail:` good enough; Nominatim-grade Wikipedia importance is the
upgrade path.

### Admin context (country / locality)

Best-effort, cheap: use `addr:city` / `addr:country` tags when present;
otherwise assign the **nearest populated place** as locality.
`// ponytail:` nearest-place heuristic; proper admin-boundary point-in-polygon
containment is the upgrade, deferred with reverse geocoding.

## Phase 2 — reverse geocoding (cheap, deferred)

Add a SQLite R*Tree over feature coords → nearest named feature + timezone.
Polygon-accurate "which admin area contains this point" needs boundary
polygons and is deferred further. R*Tree is **not** built in phase 1 (YAGNI).

## PMTiles / Protomaps — where it fits

Not in the forward path (tiles drop/simplify names). Re-enters only if you
later want to **render** results on a map or do polygon-accurate reverse:
a PMTiles basemap + `pmtiles serve` (or a tiny Go handler). Parked.

## Scope cuts (say the word to restore any)

No house numbers · no autocomplete · no map rendering · no admin-polygon
reverse · no live OSM diff updates (rebuild from planet on a cron instead).

## Risks

1. **Planet build needs a beefy box** (disk + `osmium`, a few hours).
   Acceptable: offline, run rarely.
2. **Holding place+POI+street under 80 GB** is the tight constraint. Streets
   are the bulk → first to shed (drop street-level) if it trends over.

## Dependencies (3 Go + 1 CLI)

- `modernc.org/sqlite` — index engine (runtime + build).
- `github.com/ringsaturn/tzf` — timezone lookup (runtime).
- `github.com/paulmach/osm` — PBF reading (build only).
- `osmium` CLI — planet prefilter (build only, not a Go dep).
