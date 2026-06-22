package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"strconv"

	"github.com/ringsaturn/tzf"
)

// finder is set once at startup; lookups are concurrency-safe reads.
var finder tzf.F

func serve(args []string) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	addr := fs.String("addr", ":8080", "listen address")
	fs.Parse(args)

	var err error
	finder, err = tzf.NewDefaultFinder()
	if err != nil {
		log.Fatalf("load timezone data: %v", err)
	}

	http.HandleFunc("/timezone", timezoneHandler)

	log.Printf("listening on %s", *addr)
	log.Fatal(http.ListenAndServe(*addr, nil))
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
