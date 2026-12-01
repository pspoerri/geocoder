#!/usr/bin/env bash
# Resumable planet -> geocoder index pipeline.
# Re-run any time: finished stages are skipped, a partial download resumes.
set -euo pipefail
cd "$(dirname "$0")/.."

DATA="${DATA:-./data}"
mkdir -p "$DATA"
PLANET="$DATA/planet-latest.osm.pbf"
FILTERED="$DATA/filtered.osm.pbf"
LOCATED="$DATA/located.osm.pbf"
INDEX="${INDEX:-$DATA/geocoder.sqlite}"
URL="${URL:-https://planet.openstreetmap.org/pbf/planet-latest.osm.pbf}"
IMPORTANCE="$DATA/wikimedia-importance.csv.gz"
IMPORTANCE_URL="${IMPORTANCE_URL:-https://nominatim.org/data/wikimedia-importance.csv.gz}"

log() { echo "[$(date '+%Y-%m-%d %H:%M:%S')] $*"; }

# --- Stage 1: download planet (no osmium needed; resumable) ---
# A later-stage file makes the planet unnecessary: after "reclaim space"
# removed it, a re-run (e.g. to rebuild the index) must not re-download 87GB.
if [ -f "$LOCATED" ] || [ -f "$FILTERED" ]; then
	log "filtered/located present, skipping planet download"
elif [ -f "$PLANET" ]; then
	log "planet present ($(du -h "$PLANET" | cut -f1)), skipping download"
else
	log "downloading planet from $URL (~80GB, resumable)..."
	touch "$PLANET.part"
	curl -L --fail --retry 5 --retry-delay 10 -C - -o "$PLANET.part" "$URL"
	mv "$PLANET.part" "$PLANET"
	log "download complete ($(du -h "$PLANET" | cut -f1))"
fi

# --- osmium gate ---
if ! command -v osmium >/dev/null; then
	log "osmium not installed -- cannot filter/build yet."
	log "Install it, then re-run this script (the download will be skipped):"
	log "    sudo chown -R \$(whoami) /opt/homebrew && brew install osmium-tool"
	exit 0
fi

# --- Stage 2: filter to named places, POIs, named streets ---
if [ -f "$FILTERED" ] || [ -f "$LOCATED" ]; then
	log "filtered/located present, skipping filter"
else
	log "tags-filter -> $FILTERED"
	osmium tags-filter -f pbf --overwrite -o "$FILTERED.part" "$PLANET" \
		nwr/place \
		w/highway=motorway,trunk,primary,secondary,tertiary,residential,unclassified,living_street,pedestrian,road \
		nwr/amenity nwr/shop nwr/tourism nwr/leisure nwr/historic nwr/office nwr/railway nwr/aeroway \
		nw/natural=peak,water,volcano,glacier,saddle,ridge,arete \
		nwr/natural=bay,strait,cape,beach,valley,mountain_range,peninsula,desert \
		r/natural=water,glacier \
		r/waterway=river \
		r/boundary=administrative,national_park,protected_area \
		nw/mountain_pass=yes nw/waterway=waterfall \
		nw/addr:housenumber
	mv "$FILTERED.part" "$FILTERED"
	log "filtered done ($(du -h "$FILTERED" | cut -f1))"
fi

# --- Stage 3: add node locations to ways (street/POI-way centroids) ---
if [ -f "$LOCATED" ]; then
	log "located present, skipping"
else
	log "add-locations-to-ways -> $LOCATED"
	# ponytail: default flex_mem index; the filtered node set fits 64GB RAM.
	# If it ever OOMs, add: -i sparse_file_array,"$DATA/loc.idx"
	osmium add-locations-to-ways -f pbf --overwrite -o "$LOCATED.part" "$FILTERED"
	mv "$LOCATED.part" "$LOCATED"
	log "located done ($(du -h "$LOCATED" | cut -f1))"
fi

# --- Stage 3b: prominence table (Wikidata importance, ~320MB, resumable) ---
# A build without it ranks by flat per-type heuristics (the real Eiffel Tower
# ties its replicas), which is not worth a day of planet build: fail instead,
# unless ALLOW_NO_IMPORTANCE=1 says that is what you want.
if [ -f "$IMPORTANCE" ]; then
	log "importance present, skipping"
else
	log "downloading Wikidata importance from $IMPORTANCE_URL ..."
	# -A: nominatim.org answers curl's default User-Agent with 403.
	if curl -L --fail --retry 5 --retry-delay 10 -C - -A geocoder-build -o "$IMPORTANCE.part" "$IMPORTANCE_URL"; then
		mv "$IMPORTANCE.part" "$IMPORTANCE"
		log "importance done ($(du -h "$IMPORTANCE" | cut -f1))"
	elif [ "${ALLOW_NO_IMPORTANCE:-}" = 1 ]; then
		log "importance download failed -- building without prominence ranking"
		rm -f "$IMPORTANCE.part"
	else
		log "importance download failed. Re-run to retry, or set ALLOW_NO_IMPORTANCE=1 to build without it."
		exit 1
	fi
fi

# --- Stage 4: build the SQLite/FTS5 index ---
log "building index -> $INDEX"
go build -o geocoder ./src
IMP_FLAG=()
[ -f "$IMPORTANCE" ] && IMP_FLAG=(-importance "$IMPORTANCE")
# ${IMP_FLAG[@]+...} guard: bash 3.2 (macOS default) treats an empty array as
# unbound under `set -u`, so the bare "${IMP_FLAG[@]}" aborts when there's no
# importance file. The +-expansion yields nothing when unset, the args when set.
./geocoder build -in "$LOCATED" -out "$INDEX.part" ${IMP_FLAG[@]+"${IMP_FLAG[@]}"}

# --- Stage 5: admin boundaries, linked to the index just built and embedded
# in it, so one file carries both. The separate file is kept as well: it is
# what a boundaries-only fix would rebuild and upload (serve -boundaries).
BOUNDARIES="${BOUNDARIES:-${INDEX%.sqlite}-boundaries.sqlite}"
log "building boundaries -> $BOUNDARIES (and into the index)"
./geocoder boundaries -in "$LOCATED" -index "$INDEX.part" -out "$BOUNDARIES.part" -embed
mv "$BOUNDARIES.part" "$BOUNDARIES"
mv "$INDEX.part" "$INDEX"
log "DONE -> $INDEX ($(du -h "$INDEX" | cut -f1)), $BOUNDARIES ($(du -h "$BOUNDARIES" | cut -f1))"
log "you can now reclaim space: rm $PLANET $FILTERED $LOCATED"
