package main

import (
	"flag"
	"log"
)

func build(args []string) {
	fs := flag.NewFlagSet("build", flag.ExitOnError)
	in := fs.String("in", "", "located OSM .pbf (after `osmium add-locations-to-ways`)")
	out := fs.String("out", "geocoder.sqlite", "output index file")
	fs.Parse(args)
	if *in == "" {
		log.Fatal("build: -in <located.osm.pbf> is required")
	}

	db, err := OpenIndex(*out)
	if err != nil {
		log.Fatalf("open index: %v", err)
	}
	defer db.Close()
	if err := CreateSchema(db); err != nil {
		log.Fatalf("schema: %v", err)
	}

	const batchSize = 10000
	batch := make([]Feature, 0, batchSize)
	total := 0
	flush := func() {
		if len(batch) == 0 {
			return
		}
		if err := InsertFeatures(db, batch); err != nil {
			log.Fatalf("insert: %v", err)
		}
		batch = batch[:0]
	}
	err = extract(*in, func(f Feature) {
		batch = append(batch, f)
		total++
		if len(batch) == batchSize {
			flush()
		}
	})
	if err != nil {
		log.Fatalf("extract: %v", err)
	}
	flush()
	if err := PopulateFTS(db); err != nil {
		log.Fatalf("populate fts: %v", err)
	}
	if err := PopulateRtree(db); err != nil {
		log.Fatalf("populate rtree: %v", err)
	}
	log.Printf("indexed %d features into %s", total, *out)
}
