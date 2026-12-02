package main

import (
	"flag"
	"log"
	"os"
)

func build(args []string) {
	fs := flag.NewFlagSet("build", flag.ExitOnError)
	in := fs.String("in", "", "located OSM .pbf (after `osmium add-locations-to-ways`)")
	out := fs.String("out", "geocoder.sqlite", "output index file")
	imp := fs.String("importance", "", "optional Nominatim wikimedia-importance.csv.gz for prominence ranking")
	fs.Parse(args)
	if *in == "" {
		log.Fatal("build: -in <located.osm.pbf> is required")
	}

	// Build beside the requested output and replace it only after a complete,
	// successful close. A stale partial from an interrupted build is discarded
	// up front, while an existing working index remains available throughout.
	work := *out + ".building"
	// The journal too: SQLite would roll a stale one back into the new file.
	for _, f := range []string{work, work + "-journal"} {
		if err := os.Remove(f); err != nil && !os.IsNotExist(err) {
			log.Fatalf("remove stale build output: %v", err)
		}
	}
	db, err := OpenIndex(work)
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
	if *imp != "" {
		log.Printf("loading prominence from %s ...", *imp)
		if err := LoadWikidataImportance(db, *imp); err != nil {
			log.Fatalf("load importance: %v", err)
		}
		if err := ApplyImportance(db); err != nil {
			log.Fatalf("apply importance: %v", err)
		}
	}
	log.Printf("filling country from nearby tagged features ...")
	if err := fillCountry(db); err != nil {
		log.Fatalf("fill country: %v", err)
	}
	// "Europe, Germany" and "Mediterranean Sea, Greece" are artefacts of
	// where the label node sits.
	if _, err := db.Exec(`UPDATE features SET country = '' WHERE type IN ('continent','sea')`); err != nil {
		log.Fatalf("clear country: %v", err)
	}
	log.Printf("ordering features by importance ...")
	if err := OrderByImportance(db); err != nil {
		log.Fatalf("order by importance: %v", err)
	}
	if err := PopulateFTS(db); err != nil {
		log.Fatalf("populate fts: %v", err)
	}
	if err := PopulateRtree(db); err != nil {
		log.Fatalf("populate rtree: %v", err)
	}
	log.Printf("creating attribute indexes ...")
	if err := CreateAttributeIndexes(db); err != nil {
		log.Fatalf("attribute indexes: %v", err)
	}
	if err := writeMeta(db, *in); err != nil {
		log.Fatalf("meta: %v", err)
	}
	if err := db.Close(); err != nil {
		log.Fatalf("close index: %v", err)
	}
	if err := os.Rename(work, *out); err != nil {
		log.Fatalf("publish index: %v", err)
	}
	log.Printf("indexed %d features into %s", total, *out)
}
