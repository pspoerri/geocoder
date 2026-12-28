# Simple Geocoder

Forward geocoding (`/search`) + timezone (`/timezone`) over a compact
SQLite/FTS5 index built from OpenStreetMap. One static Go binary, three Go
deps, no cgo.

- `GET /search?q=&limit=&center=&bbox=&type=&lang=` → ranked `[{name,type,lat,lon,importance,country,locality,place_name,timezone,zoom,bbox,osm_id,wikidata,...}]`
- `GET /reverse?lat=&lon=&type=&lang=` → nearest named feature `{name,type,lat,lon,...,place_name,timezone,zoom,bbox}`
- `GET /nearby?lat=&lon=&radius=&min_importance=&type=&limit=&lang=&exclude=` → prominent features around a point `[{...,distance_m}]`
- `GET /timezone?lat=&lon=` → `{timezone}`

`/search` accepts up to 8 words / 200 bytes in `q` (400 beyond that) and
`limit` up to 50 on `/search` and `/nearby` (default 10). An exact match on
any of a feature's names counts — the local one or any `name:<lang>` — so
`munich`, `München` and `muenchen` all lead with the Bavarian capital. A
trailing country name in any language is read as a filter (`paris france`,
`bahnhofstrasse 1 zürich schweiz`); states and regions are not (`springfield
illinois`).
Responses are gzip-compressed on request and cacheable for an hour.

`?lang=xx` localizes: `name` becomes the `name:xx` value when OSM has one
(native otherwise; the full `names` map and `name_en` always travel in the row
so clients can pick their own), and `country_name` renders the ISO `country`
code in that language ("Suisse", "Schweiz" — English without `lang`), sourced
from the indexed `place=country` features themselves. Rows carry two stable,
rebuild-proof identifiers: `osm_id` ("n"/"w"/"r" + OSM id; indexes built before
the column simply omit it) and `wikidata` (QID) where OSM has one — use them
for exact matching instead of name heuristics. `/search` collapses duplicate
rows (same Wikidata entity, or same folded name within ~5 km and not in
different localities) so a place mapped as node + boundary + station appears
once. `/nearby?exclude=n123,w456` drops rows by `osm_id` — typically the
feature the query point came from.

`place_name` is the formatted `"Name, Locality, Country"` label. Every result
carries a `zoom` hint (suggested map zoom for the feature's type: country 5 …
village 13 … address 17) and a `bbox` (`[minLon,minLat,maxLon,maxLat]`) sized
to it, so a client can `fitBounds` directly. On `/reverse`, `type=` restricts
candidates to a comma-separated list of feature types — e.g.
`type=city,town,village,hamlet` answers "what settlement am I in"
(Obermeilen), not the nearest bench. The same comma list works on `/search`
and `/nearby`. Types: `country state region province city town village hamlet
suburb neighbourhood locality island peak pass ridge glacier water waterfall
street poi address`, and from index v3 also `continent sea bay river range
valley desert cape beach park county municipality postcode`. The v3 types
are areas indexed as one point (a river sits at the mean of its course, a
district on its seat, a postcode at the mean of its addresses), so untyped
`/reverse` never answers with one, and untyped `/nearby` leaves out `county`
and `municipality`; name them in `type=` to get them. An airport's IATA code
is searchable (`q=ZRH`) and returned as `names.iata`. On `/search`,
`center=lon,lat` proximity-biases the ranking toward a point and
`bbox=minLon,minLat,maxLon,maxLat` restricts results to a box (both GeoJSON
lon,lat order). An exact (diacritic-folded) name match is always surfaced over
prefix matches that merely score higher — so `?q=säntis` returns the peak and
`?q=paris` returns Paris, France, not a small US town named Paris.

A word naming a kind of place finds places of that kind, whatever they are
called (index v5 on): `bibliothek meilen` finds the
"Gemeindebibliothek Meilen" through its OSM `amenity=library`, `schule`
with a bbox lists the schools in it, and such a place ranks above one that
only has the word in its name (Bibliothekstrasse). The words are German,
French, Italian and English (`src/category.go`; whole words only, so
autocomplete reaches the category once the word is typed out), and the index
stores the OSM `amenity`/`shop`/`tourism`/`leisure`/`historic`/`office`/
`railway`/`aeroway` values. Other words never search the category: `place`
does not find every place of worship. A bbox small enough (up to ~300k
indexed rows, a city) is searched from its own rows, so even `restaurant`
in central Zürich answers in well under a second; bigger boxes keep the
broad-query guard (422 when a query matches too much).

`/nearby` answers "what's around here that's worth showing": features within
`radius` km (default 10, max 50), ranked by importance with a distance
penalty, each with `distance_m`. Around Zermatt that's the neighbouring
villages and the Matterhorn — not every bench and street, because
`min_importance` (default 0.3) keeps villages, islands and every
Wikipedia-listed place (peaks, passes, lakes, hamlets) and drops the rest.
Lower it (`min_importance=0.21` includes plain hamlets, neighbourhoods and
article-less peaks and is still index-backed; `0.2` and below add every plain
POI and street and scan the whole radius — about a second at `radius=50`) or
filter with `type=village,peak` as needed.

Place + POI + street + **address** granularity. Addresses are explicit OSM
points (`addr:housenumber` + `addr:street`); house numbers and postcodes match
exactly, e.g. `?q=bahnhofstrasse 1 zürich`. Reverse returns the nearest feature
(via an R*Tree), preferring places/streets/addresses over micro-POIs.
Lakes, glaciers and islands mapped as multipolygon relations (Zürichsee, Lac
Léman) are indexed at the mean of their outline; rivers are not.
Out of scope: address interpolation (implied number ranges), admin-polygon
containment ("which city contains this point"), and PMTiles/map rendering —
see `docs/superpowers/specs/`.

## Build the index

Requires [osmium-tool](https://osmcode.org/osmium-tool/) at **build time**
(not at serve time).

```bash
# 1. Prefilter the planet to named places, POIs, named streets, and addresses.
# (scripts/build-planet.sh has the exact list.)
osmium tags-filter planet.osm.pbf \
  nwr/place w/highway=residential,... \
  nwr/amenity nwr/shop nwr/tourism nwr/leisure nwr/historic nwr/office nwr/railway nwr/aeroway \
  nw/natural=peak,volcano,ridge,arete,saddle,glacier,water \
  nwr/natural=bay,strait,cape,beach,valley,mountain_range,peninsula,desert \
  r/natural=water,glacier r/waterway=river \
  r/boundary=administrative,national_park,protected_area \
  nw/addr:housenumber \
  -o filtered.osm.pbf

# 2. Put node coordinates onto ways (needed for street/POI-way centroids).
osmium add-locations-to-ways filtered.osm.pbf -o located.osm.pbf

# 3. (optional) Wikidata prominence, so the real Eiffel Tower outranks replicas.
curl -L -o wikimedia-importance.csv.gz \
  https://nominatim.org/data/wikimedia-importance.csv.gz

# 4. Build the SQLite index.
go build -o geocoder ./src
./geocoder build -in located.osm.pbf -out geocoder.sqlite \
  -importance wikimedia-importance.csv.gz   # omit to use flat heuristics
```

`scripts/build-planet.sh` does steps 1–4 (download included) resumably for the whole
planet.

New builds produce a **v2 index**: features are stored in importance order
and the FTS table carries `prefix='1 2 3'` indexes, which lets the server
rank broad prefix queries ("par", even "a") from a capped candidate set in
milliseconds instead of scoring millions of rows. The server detects the
index generation at startup, so v1 files keep working — broad queries there
are guarded (degraded to exact-token matching, or 422 when still too broad).

An existing index can pick up the **spatial fast paths** (typed `/reverse`,
filtered `/nearby`) without a rebuild — `./scripts/upgrade-index.sh geocoder.sqlite`,
or by hand; it takes minutes, and the server uses the indexes automatically on
next start:

```bash
sqlite3 geocoder.sqlite \
  "CREATE INDEX IF NOT EXISTS features_type_loc ON features(type, lat, lon, importance);
   CREATE INDEX IF NOT EXISTS features_notable ON features(lat, lon, importance) WHERE importance > 0.2;"
```

`features_notable` is what keeps `/nearby` fast below the default floor
(`min_importance` between 0.2 and 0.3); files built before it carry
`features_prominent` (`importance >= 0.3`), which the server still uses.

The osmium filter list is tunable — widen the `nw/...` tags to index more POI
categories, or drop `w/highway` to shed street-level rows if the index trends
over budget.

### Boundaries file (optional)

```bash
./geocoder boundaries -in located.osm.pbf -index geocoder.sqlite -out boundaries.sqlite
```

A small sidecar with the full-resolution outlines of the administrative
areas (OSM `admin_level` 2–8). Served with `-boundaries`, every result gains
an `admin` array: the areas that contain its point, finest first, then the
continent — for Horgen: Bezirk Horgen, Zürich, Schweiz, Europe. Each entry
has `name`, `name_en`, `type` (`municipality`, `county`, `state`, `country`,
`continent`), `admin_level`, and, where the index has a row for that area,
that row's position, `osm_id` and `wikidata`; `lang=` applies. Rivers,
ranges, deserts, seas and continents get no chain: they are indexed at one
point of a much larger thing. The country
of a result then comes from the border it lies inside. `-index` is what
links areas to index rows, so rebuild the file after rebuilding the index.
Areas whose outline does not close up are left out, and the server runs
without the chain when the file is missing.

On `/search`, each result has `matched`: which stored value the query hit —
`{"field": "name" | "names" | "alt_name" | "iata" | "postcode", "value": …, "langs": […]}`
(`langs` for `names`: the languages carrying that value; `alt_name` covers
OSM's `alt_name` and `official_name`, plain and per language). It is absent
when the hit was on something else (`int_name`, an ae/oe/ue spelling).
Without `lang=`, a result whose translation or alt name the query spells out
in full is shown under that name: `lake geneva` answers "Lake Geneva" and
`lac léman` "Lac Léman" for the lake OSM names "Le Léman". A prefix hit keeps
the local name.

`alt_name` and `official_name` values (index v5 on) are searched like the
translations and count as an exact name: `lac léman` finds Lake Geneva.

`GET /openapi.json` is the OpenAPI 3.1 description of every endpoint and
response field. `GET /docs` renders it as a page.

`GET /version` returns the server's release tag (`server.version`) and the
source tag of each data file: `file`,
`data_timestamp` (when the OSM data was current), `built_at` and `source`.
Files built before the tag existed report `file_modified` only.

A result that is itself an administrative area carries `boundary` (the same
id each `admin` entry has) and its real extent in `bbox`.
`GET /boundary?id=r1691046` returns that area as a GeoJSON MultiPolygon with
its `bbox`, for drawing it and zooming to it. The outline is simplified to
suit the area's size by default (Russia: 129 kB); `tolerance=<metres>` sets
it explicitly and `tolerance=0` gives full resolution (Russia: 4.3 MB). An
area across the antimeridian has longitudes past 180.

`geocoder boundaries … -embed` also copies the boundaries into the `-index`
file, which then needs no `-boundaries` file: one upload carries both and
they cannot drift apart. Embedded boundaries win over a separate file. The
price is that a boundaries-only fix then means re-uploading the whole index.

A `postcode` result is named after its place (`name: "Zürich"`) and carries
the code in `postcode`; its `place_name` reads "8001 Zürich, Switzerland".

## Serve

```bash
./geocoder serve -index geocoder.sqlite -addr :8080   # add -boundaries boundaries.sqlite for the admin chain

curl 'localhost:8080/search?q=bahnhofstrasse+1+zürich&limit=5'
curl 'localhost:8080/reverse?lat=47.37&lon=8.54'
curl 'localhost:8080/timezone?lat=47.37&lon=8.54'
```

`-metrics-addr :9090` serves Prometheus metrics at `/metrics` on a separate
port (the ingress only routes the API port): `geocoder_requests_total{path,
code,client}` (`client` is the calling site's host when it is one of the CORS
domains, `none` without an `Origin` header, `other` otherwise),
`geocoder_request_duration_seconds{path}` and `geocoder_search_empty_total`.
Preflights and the readiness probe are not counted. Responses are cacheable
for an hour, so a browser repeating a query is counted once.

## Deploy (Kubernetes + Flux)

Flux applies `deploy/k8s` from `main` into the namespace `serve-geocoder`;
the service is public at <https://geocoder.rsp.li>. Don't `kubectl apply` by
hand — Flux reverts it.

**Release:** push a tag `v*` (or publish a GitHub release, which creates
one). The `image` workflow builds `ghcr.io/pspoerri/geocoder:<tag>` and
commits `newTag: <tag>` to `deploy/k8s/kustomization.yaml` on `main`, which
Flux rolls out. Pushes to `main` only build `:latest` and deploy nothing.
The pod restarts on every release (`Recreate`); the first queries afterwards
run against a cold page cache and can take seconds.

**Index upload** (for each new compatibility version). The index is not in
the image; it lives on the `geocoder-data` volume claim as
`/data/geocoder-vN.sqlite`. `N` is the index compatibility version the image
expects (the `-index` path in the `Containerfile`, currently `v5`): bump it
when a release needs a rebuilt index, and leave it alone otherwise.

| version | file | built by | planet dump |
|---|---|---|---|
| v1 | `geocoder.sqlite` | up to v0.6.0 | before 2026-07-02 |
| v2 | `geocoder-v2.sqlite` | v0.7.0 | 2026-11-23 |
| v3 | `geocoder-v3.sqlite` | v0.8.0 | 2026-11-23 |
| v4 | `geocoder-v4.sqlite` (boundaries embedded) | v0.9.0 | 2026-11-23 |
| v5 | `geocoder-v5.sqlite` (categories, alt names, node localities) | v0.10.0 | 2026-11-23 |

**OVH Object Storage** holds a copy of the SQLite index under
`https://wolke7.s3.eu-south-mil.io.cloud.ovh.net/geocoder/`
(`s3://wolke7/geocoder/`). Keep the versioned filename when copying the
index there, e.g. `s3://wolke7/geocoder/geocoder-v5.sqlite`. The pod reads
from the `geocoder-data` volume, so deploying a new index still requires
the volume upload below.

Upgrade order: upload the new file next to the live one, then tag the
release. Prod keeps serving the old file during the upload, the rollout
switches binary and index together, and rolling back is the previous tag
(its file is still there). Delete the old file once the new release has
settled; the 200 Gi volume holds two indexes, not three. If the file an image
expects is missing, the `geocoder` container crash-loops. The image is
`FROM scratch` (no shell), so the copy goes through the `loader` container
(busybox) in the same pod:

```bash
F=geocoder-v5.sqlite
SIZE=$(stat -f %z data/$F)   # Linux: stat -c %s
kubectl -n serve-geocoder exec -i deploy/geocoder -c loader -- sh -c "
  cat > /data/$F.part &&
  [ \"\$(stat -c %s /data/$F.part)\" = $SIZE ] &&
  mv /data/$F.part /data/$F && echo OK" < data/$F
```

From v4 on the boundaries are embedded in the index (`build-planet.sh` does
it), so there is one file to upload. A separate boundaries file passed with
`-boundaries` is only read when the index has none.

The upload takes a while (75 GB) and prints `OK` only if every byte arrived
and the file was renamed; without `OK`, rerun it.

## Test

```bash
go test ./...
```

`TestBuildAndSearchMonaco` is an integration test that downloads the Monaco
extract and runs the real `osmium`→build→search path; it skips when `osmium`
or the network is unavailable.
