#!/usr/bin/env bash
# In-place upgrade of an existing geocoder.sqlite: adds the btree fast-path
# indexes for typed /reverse and filtered /nearby (typed reverse worst case
# ~259s -> ~50ms, default-radius-50 /nearby ~0.9s -> ~10ms on a planet index).
# features_notable (importance > 0.2) supersedes the older features_prominent
# (>= 0.3): it also covers /nearby?min_importance=0.21..0.3. A file that has
# features_prominent keeps it; drop it by hand to reclaim the space.
# No rebuild, no schema change; the server detects the indexes at next start.
# Idempotent — safe to re-run; an interrupted run leaves the index unchanged.
#
# Usage: ./scripts/upgrade-index.sh [/path/to/geocoder.sqlite]   (default: ./geocoder.sqlite)
# Needs: sqlite3, and ~25% of the index size in free disk (~11GB for a planet
# index). Run it on the host next to the file, not inside the container (the
# compose mount is read-only). Takes minutes on a planet index.
set -euo pipefail

INDEX="${1:-geocoder.sqlite}"
[ -f "$INDEX" ] || { echo "no such index: $INDEX" >&2; exit 1; }
command -v sqlite3 >/dev/null || { echo "sqlite3 not installed" >&2; exit 1; }

# The two indexes add ~25% of the file size; refuse to start without room.
size=$(stat -c%s "$INDEX" 2>/dev/null || stat -f%z "$INDEX")
need=$((size / 4))
avail=$(($(df -Pk "$(dirname "$INDEX")" | awk 'NR==2{print $4}') * 1024))
if [ "$avail" -lt "$need" ]; then
	echo "need ~$((need / 1024 / 1024 / 1024))GB free next to $INDEX, have $((avail / 1024 / 1024 / 1024))GB" >&2
	exit 1
fi

echo "adding btree indexes to $INDEX ..."
# busy_timeout rides out the serving process's short read locks; if this
# still fails with 'database is locked', stop the server and re-run.
time sqlite3 "$INDEX" >/dev/null <<'SQL'
PRAGMA busy_timeout = 60000;
CREATE INDEX IF NOT EXISTS features_type_loc ON features(type, lat, lon, importance);
CREATE INDEX IF NOT EXISTS features_notable ON features(lat, lon, importance) WHERE importance > 0.2;
SQL
sqlite3 "$INDEX" "SELECT ' - ' || name FROM sqlite_schema WHERE type='index' ORDER BY name;"
echo "done — restart the geocoder server to pick the indexes up."
