# API behaviour

How the endpoints behave. For the full list of parameters and response fields
see `/docs` or `/openapi.json` on a running server.

Responses are gzip-compressed on request and cacheable for an hour.

Every result carries `attribution`, the OpenStreetMap credit to show with the
data. `/timezone` has it next to `timezone`, `/boundary` in the feature's
`properties`.

## Search

`/search` accepts up to 8 words / 200 bytes in `q` (400 beyond that).
`limit` goes up to 50 (default 10), also on `/nearby`.

- **Any name counts.** An exact match on the local name, a `name:<lang>` or,
  from index v5 on, an `alt_name`/`official_name` ranks as exact: `munich`,
  `München` and `muenchen` all lead with the Bavarian capital.
- **Exact beats popular.** A diacritic-folded exact match always surfaces over
  prefix matches that merely score higher: `säntis` returns the peak, `paris`
  returns Paris, France.
- **Trailing country** names, in any language, filter: `paris france`,
  `bahnhofstrasse 1 zürich schweiz`. States and regions do not
  (`springfield illinois`).
- **House numbers and postcodes** match exactly. Addresses are explicit OSM
  points; implied number ranges are not interpolated.
- **Airports** are found by IATA code (`ZRH`), returned as `names.iata`.
- **`center=lon,lat`** biases the ranking toward a point;
  **`bbox=minLon,minLat,maxLon,maxLat`** restricts results to a box.
- **Duplicates collapse**: rows with the same Wikidata entity, or the same
  folded name within ~5 km and not in different localities, appear once.

### Categories

From index v5 on, a word naming a kind of place finds places of that kind,
whatever they are called: `bibliothek meilen` finds the "Gemeindebibliothek
Meilen" through its OSM `amenity=library`, and `schule` with a `bbox` lists the
schools in it. Such a place ranks above one that only has the word in its name
(Bibliothekstrasse).

The words are German, French, Italian and English (`src/category.go`) and match
whole, so autocomplete reaches the category once the word is typed out. Other
words never search the category: `place` does not find every place of worship.

A city-sized `bbox` (up to ~300k indexed rows) is searched from its own rows, so
even `restaurant` in central Zürich answers in well under a second. In bigger
boxes a query that matches too much gets a 422.

### What matched

Each result has `matched`, the stored value the query hit:

```
{"field": "name" | "names" | "alt_name" | "iata" | "postcode", "value": …, "langs": […]}
```

`langs` (for `names`) lists the languages carrying that value; `alt_name` also
covers `official_name`. `matched` is absent when the hit was on something else
(`int_name`, an ae/oe/ue spelling).

## Reverse

`/reverse` returns the nearest feature, preferring places, streets and addresses
over micro-POIs. `type=city,town,village,hamlet` answers "what settlement am I
in" (Obermeilen) instead of the nearest bench.

## Nearby

`/nearby` answers "what's around here that's worth showing": features within
`radius` km (default 10, max 50), ranked by importance with a distance penalty,
each with `distance_m`.

| `min_importance` | Includes |
|---|---|
| `0.3` (default) | Villages, islands and every Wikipedia-listed place |
| `0.21` | Also plain hamlets, neighbourhoods and article-less peaks |
| `0.2` and below | Also every plain POI and street; scans the whole radius, about a second at `radius=50` |

`exclude=n123,w456` drops rows by `osm_id`, typically the feature the query
point came from.

## Types

`type=` takes a comma-separated list on `/search`, `/reverse` and `/nearby`:

- **Points and lines:** `country state region province city town village hamlet
  suburb neighbourhood locality island peak pass ridge glacier water waterfall
  street poi address`
- **Areas indexed as one point** (index v3 on): `continent sea bay river range
  valley desert cape beach park county municipality postcode`

A river sits at the mean of its course, a district on its seat, a postcode at
the mean of its addresses. Untyped `/reverse` therefore never answers with an
area type, and untyped `/nearby` leaves out `county` and `municipality`; name
them in `type=` to get them. Lakes, glaciers and islands mapped as multipolygon
relations (Zürichsee, Lac Léman) sit at the mean of their outline.

## Names and languages

- `lang=xx` turns `name` into the `name:xx` value when OSM has one, and renders
  `country_name` in that language ("Suisse", "Schweiz"; English without `lang`).
- The full `names` map and `name_en` are always included.
- Without `lang`, a `/search` result whose translation or alt name the query
  spells out in full is shown under that name: `lake geneva` answers "Lake
  Geneva" for the lake OSM names "Le Léman". A prefix hit keeps the local name.
- `place_name` is the formatted "Name, Locality, Country" label.
- A `postcode` result is named after its place (`name: "Zürich"`) and carries the
  code in `postcode`; its `place_name` reads "8001 Zürich, Switzerland".

## Identifiers and map hints

- `osm_id` ("n"/"w"/"r" + OSM id) and `wikidata` (QID) survive index rebuilds.
  Use them for exact matching instead of name heuristics. Indexes built before
  the `osm_id` column omit it.
- `zoom` is a suggested map zoom for the type (country 5 … village 13 … address
  17).
- `bbox` (`[minLon,minLat,maxLon,maxLat]`) is sized to `zoom`, ready for
  `fitBounds`. For an administrative area it is the real extent.

## Boundaries

With boundaries served, every result gains `admin`: the areas containing its
point, finest first, then the continent. For Horgen: Bezirk Horgen, Zürich,
Schweiz, Europe. Each entry has `name`, `name_en`, `type` (`municipality`,
`county`, `region`, `state`, `country`, `continent`), `admin_level` and, where
the index has a row for the area, that row's position, `osm_id` and `wikidata`.
`lang=` applies, and the result's country comes from the border it lies inside.
Rivers, ranges, deserts, seas and continents get no chain: they are indexed at
one point of a much larger thing.

A result that is itself an administrative area carries its own id in
`boundary`, as each `admin` entry does. `/boundary?id=r1691046` returns that area as a GeoJSON
MultiPolygon with its `bbox`:

- By default the outline is simplified to suit the area's size (Russia: 129 kB).
- `tolerance=<metres>` sets the simplification; `0` gives full resolution
  (Russia: 4.3 MB).
- An area across the antimeridian has longitudes past 180.

## Version

`/version` returns the release tag (`server.version`) and, for each data file,
`file`, `data_timestamp` (when the OSM data was current), `built_at` and
`source`. Files built before the tag existed report `file_modified` only.
