# Operations

## Build an index

`scripts/build-planet.sh` runs the whole pipeline for the planet and resumes
where it stopped. It writes `data/geocoder.sqlite` unless `INDEX=` names another
file. [osmium-tool](https://osmcode.org/osmium-tool/) is needed at build time
only.

To build from a regional extract, run the steps by hand:

```bash
# 1. Keep named places, POIs, streets and addresses.
#    Take the full filter list from scripts/build-planet.sh.
osmium tags-filter region.osm.pbf nwr/place nwr/amenity ... -o filtered.osm.pbf

# 2. Put node coordinates onto ways (needed for street and POI centroids).
osmium add-locations-to-ways filtered.osm.pbf -o located.osm.pbf

# 3. Optional: Wikidata prominence, so the real Eiffel Tower outranks replicas.
curl -L -A geocoder-build -o wikimedia-importance.csv.gz \
  https://nominatim.org/data/wikimedia-importance.csv.gz

# 4. Build the index. Omit -importance to use flat heuristics.
go build -o geocoder ./src
./geocoder build -in located.osm.pbf -out geocoder.sqlite \
  -importance wikimedia-importance.csv.gz

# 5. Optional: administrative boundaries, embedded in the index.
./geocoder boundaries -in located.osm.pbf -index geocoder.sqlite \
  -out boundaries.sqlite -embed
```

The filter list is tunable: widen the `nw/...` tags to index more POI
categories, or drop `w/highway` to shed street-level rows.

### Boundaries

The boundaries file holds the full-resolution outlines of the administrative
areas (OSM `admin_level` 2–8). Areas whose outline does not close up are left
out.

- `-index` links areas to index rows, so rebuild the boundaries after rebuilding
  the index.
- `-embed` also copies them into the index: one upload carries both and they
  cannot drift apart. The price is that a boundaries-only fix means re-uploading
  the whole index.
- Without `-embed`, pass the file to `serve -boundaries`. Embedded boundaries win
  over a separate file. With neither, the server runs without the `admin` chain.

### Older indexes

Builds store features in importance order with `prefix='1 2 3'` FTS indexes, so
broad prefix queries ("par", even "a") are ranked from a capped candidate set in
milliseconds. The server detects this at startup (`PRAGMA user_version` ≥ 2, not
the `-vN` file version below). On older files broad queries degrade to
exact-token matching, or 422 when still too broad.

`./scripts/upgrade-index.sh geocoder.sqlite` adds the spatial indexes for typed
`/reverse` and filtered `/nearby` to an existing file. It takes minutes, and the
server uses them on the next start. Files that only have the older
`features_prominent` index still work, but `/nearby` is slower with
`min_importance` between 0.2 and 0.3.

## Serve

```bash
./geocoder serve -index geocoder.sqlite -addr :8080
```

`-metrics-addr :9090` serves Prometheus metrics at `/metrics` on a separate port,
which the ingress does not route:

- `geocoder_requests_total{path,code,client}`: `client` is the calling site's
  host when it is one of the CORS domains, `none` without an `Origin` header,
  `other` otherwise.
- `geocoder_request_duration_seconds{path}`
- `geocoder_search_empty_total`

Preflights and the readiness probe are not counted. Responses are cacheable for
an hour, so a browser repeating a query is counted once.

## Deploy (Kubernetes + Flux)

Flux applies `deploy/k8s` from `main` into the namespace `serve-geocoder`. Don't
`kubectl apply` by hand: Flux reverts it.

### Release

Push a tag `v*`, or publish a GitHub release, which creates one. The `image`
workflow builds `ghcr.io/pspoerri/geocoder:<tag>` and commits `newTag: <tag>` to
`deploy/k8s/kustomization.yaml` on `main`, which Flux rolls out. Pushes to `main`
only build `:latest` and deploy nothing.

The pod restarts on every release (`Recreate`). The first queries afterwards run
against a cold page cache and can take seconds.

### Index versions

The index is not in the image. It lives on the `geocoder-data` volume claim as
`/data/geocoder-vN.sqlite`, where `N` is the compatibility version the image
expects (the `-index` path in the `Containerfile`). Bump it when a release needs
a rebuilt index, and leave it alone otherwise.

| Version | File | Built by | Planet dump |
|---|---|---|---|
| v1 | `geocoder.sqlite` | up to v0.6.0 | before 2026-07-02 |
| v2 | `geocoder-v2.sqlite` | v0.7.0 | 2026-11-23 |
| v3 | `geocoder-v3.sqlite` | v0.8.0 | 2026-11-23 |
| v4 | `geocoder-v4.sqlite` (boundaries embedded) | v0.9.0 | 2026-11-23 |
| v5 | `geocoder-v5.sqlite` (categories, alt names, node localities) | v0.10.0 | 2026-11-23 |

### Upload a new index

1. Upload the new file next to the live one. Prod keeps serving the old file.
2. Tag the release. The rollout switches binary and index together. If the
   expected file is missing, the `geocoder` container crash-loops.
3. To roll back, deploy the previous tag; its file is still there.
4. Delete the old file once the release has settled. The 200 Gi volume holds two
   indexes, not three.

The image is `FROM scratch` (no shell), so the copy goes through the `loader`
container (busybox) in the same pod:

```bash
F=geocoder-v5.sqlite
SIZE=$(stat -f %z data/$F)   # Linux: stat -c %s
kubectl -n serve-geocoder exec -i deploy/geocoder -c loader -- sh -c "
  cat > /data/$F.part &&
  [ \"\$(stat -c %s /data/$F.part)\" = $SIZE ] &&
  mv /data/$F.part /data/$F && echo OK" < data/$F
```

It prints `OK` only if every byte arrived and the file was renamed; without `OK`,
rerun it.

### Public downloads

The files linked in the [README](../README.md#downloads) live in OVH Object
Storage under `s3://wolke7/geocoder/`, served at
`https://wolke7.s3.eu-south-mil.io.cloud.ovh.net/geocoder/`. Copy new indexes
there under their versioned filename and update the README table. The pod reads
from its volume, not from the bucket.
