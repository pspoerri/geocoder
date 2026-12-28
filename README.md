# Simple & Compact Geocoder

Forward and reverse geocoding, area outlines and timezones over a compact
SQLite/FTS5 index built from OpenStreetMap. One static Go binary, three Go
deps, no cgo. Runs at <https://geocoder.rsp.li>.

## Quick start

Download the prebuilt planet index (77 GiB) and serve it:

```bash
curl -C - --create-dirs -o data/geocoder-v5.sqlite \
  https://wolke7.s3.eu-south-mil.io.cloud.ovh.net/geocoder/geocoder-v5.sqlite

make run INDEX=data/geocoder-v5.sqlite   # http://localhost:8080
# or in a container:
make compose-up                          # http://localhost:9008
```

```bash
curl 'localhost:8080/search?q=bahnhofstrasse+1+zürich&limit=5'
curl 'localhost:8080/reverse?lat=47.37&lon=8.54'
```

If the download breaks off, run the same `curl` again to resume it.

## Downloads

Planet data as of 2026-11-23, for server v0.10.0 and later:

| File | Size | Contents |
|---|---|---|
| [`geocoder-v5.sqlite`](https://wolke7.s3.eu-south-mil.io.cloud.ovh.net/geocoder/geocoder-v5.sqlite) | 77 GiB | Complete index, boundaries included. The only file you need. |
| [`geocoder-v5-boundaries.sqlite`](https://wolke7.s3.eu-south-mil.io.cloud.ovh.net/geocoder/geocoder-v5-boundaries.sqlite) | 731 MiB | Administrative boundaries only, for an index built without them (`serve -boundaries`). |

Data © OpenStreetMap contributors, [ODbL](https://www.openstreetmap.org/copyright).

## API

| Endpoint | Returns |
|---|---|
| `/search?q=` | Places, streets, addresses and POIs by name, best match first |
| `/reverse?lat=&lon=` | The nearest named feature |
| `/nearby?lat=&lon=` | Prominent features around a point |
| `/boundary?id=` | An administrative area as a GeoJSON MultiPolygon |
| `/timezone?lat=&lon=` | The IANA timezone |
| `/version` | Server release and data timestamps |
| `/docs`, `/openapi.json` | Every parameter and response field |

[docs/api.md](docs/api.md) explains how matching, ranking and localization
behave.

## Build your own index

Needs Go and [osmium-tool](https://osmcode.org/osmium-tool/):

```bash
INDEX=data/geocoder-v5.sqlite ./scripts/build-planet.sh
```

This downloads the planet (~80 GB), filters it and builds the index, and
resumes where it stopped when run again. For regional extracts, tuning and
deployment see [docs/operations.md](docs/operations.md).

## Test

```bash
go test ./...
```

The Monaco integration test skips when `osmium` or the network is unavailable.

## License

The code is [MIT](LICENSE). The index files are derived from OpenStreetMap and
stay under the ODbL.
