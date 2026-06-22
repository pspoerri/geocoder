package main

import (
	"log"
	"os"
)

func main() {
	if len(os.Args) < 2 {
		log.Fatal("usage: geocoder serve|build [flags]")
	}
	switch os.Args[1] {
	case "serve":
		serve(os.Args[2:])
	case "build":
		build(os.Args[2:])
	default:
		log.Fatalf("unknown command %q (want serve|build)", os.Args[1])
	}
}
