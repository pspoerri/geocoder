# geocoder

Forward geocoding (`/search`) + timezone (`/timezone`) over a compact
SQLite/FTS5 index built from OpenStreetMap. One static Go binary, three Go
deps, no cgo.

- `GET /search?q=&limit=&center=&bbox=&type=&lang=` → ranked `[{name,type,lat,lon,importance,country,locality,place_name,timezone,zoom,bbox,osm_id,wikidata,...}]`
- `GET /reverse?lat=&lon=&type=&lang=` → nearest named feature `{name,type,lat,lon,...,place_name,timezone,zoom,bbox}`
- `GET /nearby?lat=&lon=&radius=&min_importance=&type=&limit=&lang=&exclude=` → prominent features around a point `[{...,distance_m}]`
- `GET /timezone?lat=&lon=` → `{timezone}`

`?lang=xx` localizes: `name` becomes the `name:xx` value when OSM has one
(native otherwise; the full `names` map and `name_en` always travel in the row
so clients can pick their own), and `country_name` renders the ISO `country`
code in that language ("Suisse", "Schweiz" — English without `lang`), sourced
from the indexed `place=country` features themselves. Rows carry two stable,
rebuild-proof identifiers: `osm_id` ("n"/"w" + OSM id; indexes built before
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
street poi address` — natural features carry their own types on indexes built
after Aug 2026; older files serve them as `poi`. On `/search`,
`center=lon,lat` proximity-biases the ranking toward a point and
`bbox=minLon,minLat,maxLon,maxLat` restricts results to a box (both GeoJSON
lon,lat order). An exact (diacritic-folded) name match is always surfaced over
prefix matches that merely score higher — so `?q=säntis` returns the peak and
`?q=paris` returns Paris, France, not a small US town named Paris.

`/nearby` answers "what's around here that's worth showing": features within
`radius` km (default 10, max 50), ranked by importance with a distance
penalty, each with `distance_m`. Around Zermatt that's the neighbouring
villages and the Matterhorn — not every bench and street, because
`min_importance` (default 0.3) keeps villages, islands and every
Wikipedia-listed place (peaks, passes, lakes, hamlets) and drops the rest.
Lower it (`min_importance=0.2` includes plain hamlets, neighbourhoods and
article-less peaks, `0` includes everything) or filter with
`type=village,peak` as needed.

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
# 1. Prefilter the planet to named places, POIs, named streets, and addresses.
osmium tags-filter planet.osm.pbf \
  n/place w/highway nw/name \
  nw/amenity nw/shop nw/tourism nw/leisure nw/historic \
  nw/natural=peak,volcano,ridge,arete,saddle,glacier,water nw/railway nw/aeroway \
  nw/addr:housenumber \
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

New builds produce a **v2 index**: features are stored in importance order
and the FTS table carries `prefix='1 2 3'` indexes, which lets the server
rank broad prefix queries ("par", even "a") from a capped candidate set in
milliseconds instead of scoring millions of rows. The server detects the
index generation at startup, so v1 files keep working — broad queries there
are guarded (degraded to exact-token matching, or 422 when still too broad).

An existing v1 index can pick up the **spatial fast paths** (typed
`/reverse`, filtered `/nearby`) without a rebuild — adds ~11GB, takes
minutes, and the server uses the indexes automatically on next start:

```bash
sqlite3 geocoder.sqlite \
  "CREATE INDEX IF NOT EXISTS features_type_loc ON features(type, lat, lon, importance);
   CREATE INDEX IF NOT EXISTS features_prominent ON features(lat, lon, importance) WHERE importance >= 0.3;"
```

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

## Deploy (Kubernetes + Flux)

Flux applies `deploy/k8s` from `main` into the namespace `serve-geocoder`;
the service is public at <https://geocoder.rsp.li>. Don't `kubectl apply` by
hand — Flux reverts it.

**Release:** push to `main` — the `image` workflow pushes
`ghcr.io/pspoerri/geocoder:latest` (a `v1.2.3` tag also pushes `:1.2.3`). The
cluster runs `:latest`, which does not roll out by itself; once the workflow
is green:
`kubectl -n serve-geocoder delete pod -l app=geocoder`.

**Index upload** (once, and for each new index). The index is not in the
image; it lives on the `geocoder-data` volume claim. Until
`/data/geocoder.sqlite` exists the geocoder pod crash-loops — expected. The
image is `FROM scratch` (no shell), so the copy goes through a throwaway
loader pod on the same claim:

```bash
NS=serve-geocoder
kubectl -n $NS apply -f - <<'EOF'
apiVersion: v1
kind: Pod
metadata: {name: loader}
spec:
  restartPolicy: Never
  securityContext:
    runAsNonRoot: true
    runAsUser: 1000
    fsGroup: 1000
    seccompProfile: {type: RuntimeDefault}
  containers:
    - name: loader
      image: busybox
      command: [sleep, "86400"]
      securityContext:
        allowPrivilegeEscalation: false
        readOnlyRootFilesystem: true
        capabilities: {drop: ["ALL"]}
      volumeMounts:
        - {name: data, mountPath: /data}
  volumes:
    - name: data
      persistentVolumeClaim: {claimName: geocoder-data}
EOF
kubectl -n $NS wait --for=condition=Ready pod/loader

# Stream to a temp name (75 GB — takes a while), compare sizes, then rename.
kubectl -n $NS exec -i loader -- sh -c 'cat > /data/geocoder.sqlite.part' < data/geocoder.sqlite
ls -l data/geocoder.sqlite; kubectl -n $NS exec loader -- ls -l /data
kubectl -n $NS exec loader -- mv /data/geocoder.sqlite.part /data/geocoder.sqlite

kubectl -n $NS delete pod loader
kubectl -n $NS delete pod -l app=geocoder   # restart on the new index
```

## Test

```bash
go test ./...
```

`TestBuildAndSearchMonaco` is an integration test that downloads the Monaco
extract and runs the real `osmium`→build→search path; it skips when `osmium`
or the network is unavailable.
