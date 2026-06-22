package main

import (
	"database/sql"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/ringsaturn/tzf"
)

// finder is set once at startup; lookups are concurrency-safe reads.
var finder tzf.F

func serve(args []string) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	addr := fs.String("addr", ":8080", "listen address")
	indexPath := fs.String("index", "geocoder.sqlite", "index file")
	fs.Parse(args)

	var err error
	finder, err = tzf.NewDefaultFinder()
	if err != nil {
		log.Fatalf("load timezone data: %v", err)
	}

	db, err := OpenIndex(*indexPath)
	if err != nil {
		log.Fatalf("open index %s: %v", *indexPath, err)
	}

	http.HandleFunc("/timezone", timezoneHandler)
	http.HandleFunc("/search", searchHandler(db))
	http.HandleFunc("/reverse", reverseHandler(db))

	log.Printf("listening on %s", *addr)
	log.Fatal(http.ListenAndServe(*addr, nil))
}

func searchHandler(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("q")
		if q == "" {
			http.Error(w, "missing q", http.StatusBadRequest)
			return
		}
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		res, err := Search(db, q, limit)
		if err != nil {
			http.Error(w, "search failed", http.StatusInternalServerError)
			log.Printf("search %q: %v", q, err)
			return
		}
		for i := range res {
			res[i].Timezone = finder.GetTimezoneName(res[i].Lon, res[i].Lat)
		}
		writeJSON(w, res)
	}
}

func reverseHandler(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		lat, lon, err := latlon(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		f, err := Reverse(db, lat, lon)
		if err != nil {
			if strings.Contains(err.Error(), "features_rtree") {
				http.Error(w, "reverse index unavailable; rebuild the index", http.StatusServiceUnavailable)
			} else {
				http.Error(w, "reverse failed", http.StatusInternalServerError)
				log.Printf("reverse %f,%f: %v", lat, lon, err)
			}
			return
		}
		if f == nil {
			http.Error(w, "no feature found near point", http.StatusNotFound)
			return
		}
		f.Timezone = finder.GetTimezoneName(lon, lat) // timezone of the queried point
		writeJSON(w, f)
	}
}

func timezoneHandler(w http.ResponseWriter, r *http.Request) {
	lat, lon, err := latlon(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	tz := finder.GetTimezoneName(lon, lat) // tzf takes (lng, lat)
	if tz == "" {
		http.Error(w, "no timezone for point", http.StatusNotFound)
		return
	}
	writeJSON(w, map[string]string{"timezone": tz})
}

func latlon(r *http.Request) (lat, lon float64, err error) {
	q := r.URL.Query()
	lat, err = strconv.ParseFloat(q.Get("lat"), 64)
	if err != nil {
		return 0, 0, fmt.Errorf("invalid lat")
	}
	lon, err = strconv.ParseFloat(q.Get("lon"), 64)
	if err != nil {
		return 0, 0, fmt.Errorf("invalid lon")
	}
	if lat < -90 || lat > 90 || lon < -180 || lon > 180 {
		return 0, 0, fmt.Errorf("lat/lon out of range")
	}
	return lat, lon, nil
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}
