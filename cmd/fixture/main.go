// Command fixture writes a deterministic, network-free dataset to DATA_DIR
// through the same storage and index code the dataservice publishes with, so
// the webserver, the browser tests and the chaos tests have something to run
// against without crawling itch.io.
//
// The dataset is built to hurt: it leads with the worst cases a catalog can
// produce (unbreakable and right-to-left titles, emoji, HTML-like text,
// missing fields, every currency, a huge price, names that differ only by
// accents), then fills the rest with ordinary-looking entries. The same flags
// always produce the same assets.json, firstseen.json, stats, history, tags and
// traffic; only file modification times, which the webserver reads as "index
// updated", follow the wall clock.
//
//	go run ./cmd/fixture -data ./data-fixture
//	DATA_DIR=./data-fixture go run ./cmd/webserver
package main

import (
	"flag"
	"fmt"
	"os"
	"time"

	"itchgrep/internal/logging"
	"itchgrep/internal/storage"
)

func main() {
	logging.Init()

	opts := options{}
	var now string
	flag.IntVar(&opts.Assets, "n", 5000, "how many assets to write")
	flag.IntVar(&opts.Games, "games", 2000, "how many games to write")
	flag.Uint64Var(&opts.Seed, "seed", 1, "random seed; the same flags and seed give the same dataset")
	flag.IntVar(&opts.History, "history", 12, "how many crawl history records to write")
	flag.IntVar(&opts.TagTail, "tagtail", 0, "add this many rare tags, so the tag vocabulary runs past 200")
	flag.BoolVar(&opts.Legacy, "legacy", false, "write the data of a site before its first games phase: assets only, an index with no Kind field, history with no games status")
	flag.IntVar(&opts.More, "more", 0, "how many listings to write in each of the six more categories (tools, books, comics, soundtracks, physical games, game mods)")
	flag.BoolVar(&opts.Details, "details", false, "give about a third of the listings a score, a rating count, and the page details")
	flag.StringVar(&opts.Dir, "data", "", "directory to write to (default: $DATA_DIR, else ./data)")
	flag.StringVar(&now, "now", defaultNow.Format(time.RFC3339), "the instant the dataset is dated against, RFC 3339")
	flag.Parse()

	t, err := time.Parse(time.RFC3339, now)
	if err != nil {
		fmt.Fprintf(os.Stderr, "fixture: -now: %v\n", err)
		os.Exit(2)
	}
	opts.Now = t.UTC()

	if opts.Dir != "" {
		if err := os.Setenv("DATA_DIR", opts.Dir); err != nil {
			fmt.Fprintf(os.Stderr, "fixture: %v\n", err)
			os.Exit(1)
		}
	}
	if err := run(opts); err != nil {
		fmt.Fprintf(os.Stderr, "fixture: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("fixture: wrote %d assets and %d games to %s\n", opts.Assets, opts.Games, storage.Dir())
}
