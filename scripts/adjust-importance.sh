#!/usr/bin/env bash
# In-place importance fix for indexes built before commit 64cb42c: those grant
# a +0.1 bump for any wikidata tag, letting bot-imported villages outrank
# famous mountains (a random "Rigi" village at 0.55 vs the Rigi at 0.477).
# The corrected formula only bumps QIDs with measured Wikipedia prominence,
# and for every other row it is exactly "stored importance - 0.1" — so this
# script reproduces the next rebuild's importances without rebuilding.
#
# Usage: ./scripts/adjust-importance.sh [geocoder.sqlite] [wikimedia-importance.csv.gz]
# Needs: sqlite3, gzip, the Nominatim importance file the index was built with
# (https://nominatim.org/data/wikimedia-importance.csv.gz), and ~25% of the
# index size in free disk for the journal. Run on the host, not in the
# container (the compose mount is read-only). Stamps PRAGMA user_version=3 so
# a re-run can't subtract twice; builds made after commit 64cb42c stamp 3
# themselves (their importance is already correct), so this script refuses
# them too. Takes tens of minutes on a planet index (full table scan).
#
# Known, bounded imperfection on v2 indexes: rowids stay ordered by the OLD
# importance, so demoted rows sit slightly too early in the capped-search
# stream. Rank keys use the corrected values; only cap-boundary candidates
# (past ~rank 1000) can shift. The next planet rebuild orders properly.
set -euo pipefail

INDEX="${1:-geocoder.sqlite}"
CSV="${2:-wikimedia-importance.csv.gz}"
[ -f "$INDEX" ] || { echo "no such index: $INDEX" >&2; exit 1; }
[ -f "$CSV" ] || { echo "no such importance file: $CSV" >&2; exit 1; }
command -v sqlite3 >/dev/null || { echo "sqlite3 not installed" >&2; exit 1; }

ver=$(sqlite3 "$INDEX" 'PRAGMA user_version;')
if [ "$ver" = "3" ]; then
	echo "importance already correct (user_version=3: adjusted, or a post-64cb42c build), nothing to do"
	exit 0
fi

size=$(stat -c%s "$INDEX" 2>/dev/null || stat -f%z "$INDEX")
need=$((size / 4))
avail=$(($(df -Pk "$(dirname "$INDEX")" | awk 'NR==2{print $4}') * 1024))
if [ "$avail" -lt "$need" ]; then
	echo "need ~$((need / 1024 / 1024 / 1024))GB free next to $INDEX, have $((avail / 1024 / 1024 / 1024))GB" >&2
	exit 1
fi

qids=$(mktemp)
trap 'rm -f "$qids"' EXIT
echo "extracting Wikipedia-listed QIDs from $CSV ..."
gzip -dc "$CSV" | tail -n +2 | cut -f5 | grep -v '^$' | sort -u > "$qids"
echo "$(wc -l < "$qids" | tr -d ' ') QIDs; adjusting $INDEX ..."

# busy_timeout rides out the serving process's short read locks; if this still
# fails with 'database is locked', stop the server and re-run.
time sqlite3 "$INDEX" <<SQL
.output /dev/null
PRAGMA busy_timeout = 60000;
.output stdout
CREATE TABLE qids(qid TEXT PRIMARY KEY) WITHOUT ROWID;
.mode tabs
.import $qids qids
UPDATE features SET importance = importance - 0.1
WHERE wikidata <> '' AND wikidata NOT IN (SELECT qid FROM qids);
SELECT 'demoted ' || changes() || ' features with article-less QIDs';
DROP TABLE qids;
PRAGMA user_version = 3;
SQL
echo "done — restart the geocoder server (it caches nothing, but connections may hold old pages)."
