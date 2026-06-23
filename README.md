# geocoder

Forward geocoding (`/search`) + timezone (`/timezone`) over a compact
SQLite/FTS5 index built from OpenStreetMap. One static Go binary, three Go
deps, no cgo.

- `GET /search?q=&limit=` → ranked `[{name,type,lat,lon,importance,country,locality,timezone}]`
- `GET /reverse?lat=&lon=` → nearest named feature `{name,type,lat,lon,...,timezone}`
- `GET /timezone?lat=&lon=` → `{timezone}`

Place + POI + street + **address** granularity. Addresses are explicit OSM
points (`addr:housenumber` + `addr:street`); house numbers and postcodes match
exactly, e.g. `?q=bahnhofstrasse 1 zürich`. Reverse returns the nearest feature
(via an R*Tree), preferring places/streets/addresses over micro-POIs.
Out of scope: address interpolation (implied number ranges), admin-polygon
containment ("which city contains this point"), and PMTiles/map rendering —
see `docs/superpowers/specs/`.

## Build the index

Requires [osmium-tool](https://osmcode.org/osmium-tool/) at **build time**
(not at serve time).

```bash
# 1. Prefilter the planet to named places, POIs, and named streets.
osmium tags-filter planet.osm.pbf \
  n/place w/highway nw/name \
  nw/amenity nw/shop nw/tourism nw/leisure nw/historic \
  n/natural=peak nw/railway nw/aeroway \
  -o filtered.osm.pbf

# 2. Put node coordinates onto ways (needed for street/POI-way centroids).
osmium add-locations-to-ways filtered.osm.pbf -o located.osm.pbf

# 3. (optional) Wikidata prominence, so the real Eiffel Tower outranks replicas.
curl -L -o wikimedia-importance.csv.gz \
  https://nominatim.org/data/wikimedia-importance.csv.gz

# 4. Build the SQLite index.
go build -o geocoder .
./geocoder build -in located.osm.pbf -out geocoder.sqlite \
  -importance wikimedia-importance.csv.gz   # omit to use flat heuristics
```

`build-planet.sh` does steps 1–4 (download included) resumably for the whole
planet.

The osmium filter list is tunable — widen the `nw/...` tags to index more POI
categories, or drop `w/highway` to shed street-level rows if the index trends
over budget.

## Serve

```bash
./geocoder serve -index geocoder.sqlite -addr :8080

curl 'localhost:8080/search?q=bahnhofstrasse+1+zürich&limit=5'
curl 'localhost:8080/reverse?lat=47.37&lon=8.54'
curl 'localhost:8080/timezone?lat=47.37&lon=8.54'
```

## Test

```bash
go test ./...
```

`TestBuildAndSearchMonaco` is an integration test that downloads the Monaco
extract and runs the real `osmium`→build→search path; it skips when `osmium`
or the network is unavailable.
