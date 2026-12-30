// Command crawlcompare compares the assets.json files of a light run and a full
// crawl against the one both started from, and prints the measures the light
// crawl plan sets limits for (docs/architecture/decisions/0016-light-weekly-crawl.md).
//
// It is a tool for the trial and is not in the dataservice image. It reads three
// files and sends nothing anywhere:
//
//	go run ./cmd/crawlcompare -base base/assets.json -full full/assets.json -light light/assets.json
//
// base is a copy of the published list from before either run, full the list a
// full crawl published from it, light the list a light run published from the
// same copy within a day.
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"

	"itchgrep/pkg/models"
)

func main() {
	base := flag.String("base", "", "assets.json from before both runs")
	full := flag.String("full", "", "assets.json a full crawl published")
	light := flag.String("light", "", "assets.json a light run published")
	weeks := flag.Int("weeks", 8, "LIGHT_CRAWL_WEEKS, for the stale share")
	flag.Parse()
	if *base == "" || *full == "" || *light == "" {
		fmt.Fprintln(os.Stderr, "crawlcompare needs -base, -full and -light")
		os.Exit(2)
	}
	r, err := compare(*base, *full, *light)
	if err != nil {
		fmt.Fprintln(os.Stderr, "crawlcompare:", err)
		os.Exit(1)
	}
	r.print(os.Stdout, *weeks)
}

// listing is what the comparison keeps of an asset: a few fields, so three lists
// of 180,000 assets are a few tens of megabytes.
type listing struct {
	title, price, link string
	tags               int
}

// list is one assets.json: the assets by id, and the number of ranked games, the
// games the browse views reached (the ones the scan alone found are not counted).
type list struct {
	assets      map[string]listing
	rankedGames int
}

// readList streams one assets.json. The games are counted and not kept, since a
// published list holds about two million of them.
func readList(path string) (list, error) {
	f, err := os.Open(path)
	if err != nil {
		return list{}, err
	}
	defer f.Close()
	dec := json.NewDecoder(bufio.NewReaderSize(f, 1<<20))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('[') {
		return list{}, fmt.Errorf("%s: not a list of assets", path)
	}
	l := list{assets: map[string]listing{}}
	for dec.More() {
		var a models.Asset
		if err := dec.Decode(&a); err != nil {
			return list{}, fmt.Errorf("%s: %w", path, err)
		}
		if a.KindOrAsset() == models.KindGames {
			if !a.Unranked() {
				l.rankedGames++
			}
			continue
		}
		l.assets[a.GameId] = listing{title: a.Title, price: a.Price, link: a.Link, tags: len(a.Tags)}
	}
	if _, err := dec.Token(); err != nil && err != io.EOF {
		return list{}, fmt.Errorf("%s: %w", path, err)
	}
	return l, nil
}

// report is the counts behind each measure; the ratios are methods on it.
type report struct {
	BaseAssets, FullAssets, LightAssets int

	// NewInFull is the assets the full crawl has that the base does not, and
	// NewInBoth those the light run has too. AvgTagsFull and AvgTagsLight are the
	// mean tag counts of the second group in each list.
	NewInFull, NewInBoth      int
	AvgTagsFull, AvgTagsLight float64

	// Touched is the assets in all three lists whose title, price or link the
	// light run changed from the base: the ones it sighted, as far as the files can
	// tell. TouchedEqual is how many of them match the full crawl in all three.
	Touched, TouchedEqual int

	// InBoth is the assets in the light and full lists; Differ those whose title or
	// price are not the same in the two.
	InBoth, Differ int

	// ChangeRate is the share of the assets in the base and the full list whose
	// title, price or link the full crawl changed: what a week of the site does.
	ChangeRate float64

	// MissingLight is the base assets the light list lacks, which is what the run
	// removed; MissingLightInFull is those the full crawl still has.
	MissingLight, MissingLightInFull int

	// RankedFull and RankedLight are the ranked games in the full and light lists.
	RankedFull, RankedLight int
}

// compare reads the three lists and counts. Nothing is judged here; the limits
// are the plan's, applied by whoever reads the report.
func compare(basePath, fullPath, lightPath string) (report, error) {
	base, err := readList(basePath)
	if err != nil {
		return report{}, err
	}
	full, err := readList(fullPath)
	if err != nil {
		return report{}, err
	}
	light, err := readList(lightPath)
	if err != nil {
		return report{}, err
	}

	r := report{
		BaseAssets: len(base.assets), FullAssets: len(full.assets), LightAssets: len(light.assets),
		RankedFull: full.rankedGames, RankedLight: light.rankedGames,
	}
	var tagsFull, tagsLight int
	for id, f := range full.assets {
		if _, known := base.assets[id]; !known {
			r.NewInFull++
			if l, ok := light.assets[id]; ok {
				r.NewInBoth++
				tagsFull += f.tags
				tagsLight += l.tags
			}
		}
	}
	if r.NewInBoth > 0 {
		r.AvgTagsFull = float64(tagsFull) / float64(r.NewInBoth)
		r.AvgTagsLight = float64(tagsLight) / float64(r.NewInBoth)
	}

	inBaseAndFull, changed := 0, 0
	for id, b := range base.assets {
		f, inFull := full.assets[id]
		if inFull {
			inBaseAndFull++
			if !sameText(b, f) {
				changed++
			}
		}
		l, inLight := light.assets[id]
		if !inLight {
			r.MissingLight++
			if inFull {
				r.MissingLightInFull++
			}
			continue
		}
		if inFull && !sameText(b, l) {
			r.Touched++
			if sameText(l, f) {
				r.TouchedEqual++
			}
		}
	}
	if inBaseAndFull > 0 {
		r.ChangeRate = float64(changed) / float64(inBaseAndFull)
	}
	for id, l := range light.assets {
		if f, ok := full.assets[id]; ok {
			r.InBoth++
			if l.title != f.title || l.price != f.price {
				r.Differ++
			}
		}
	}
	return r, nil
}

// sameText is whether two sightings of an asset agree on title, price and link.
func sameText(a, b listing) bool { return a.title == b.title && a.price == b.price && a.link == b.link }

func ratio(n, d int) float64 {
	if d == 0 {
		return 0
	}
	return float64(n) / float64(d)
}

// NewShare is the share of the full crawl's new assets the light run has too.
func (r report) NewShare() float64 { return ratio(r.NewInBoth, r.NewInFull) }

// TagShare is the light run's average tag count over the full crawl's, for those assets.
func (r report) TagShare() float64 {
	if r.AvgTagsFull == 0 {
		return 0
	}
	return r.AvgTagsLight / r.AvgTagsFull
}

// TouchedShare is the share of the assets the light run sighted whose title, price
// and link match the full crawl's.
func (r report) TouchedShare() float64 { return ratio(r.TouchedEqual, r.Touched) }

// DifferShare is the share of the assets in both lists whose title or price differ.
func (r report) DifferShare() float64 { return ratio(r.Differ, r.InBoth) }

// StaleShare is the expected share of assets a rotation of this many weeks leaves
// out of date: an asset is read once in weeks weeks, so on average it is
// (weeks-1)/2 weeks old, and the site changes ChangeRate of its assets a week.
func (r report) StaleShare(weeks int) float64 {
	if weeks < 1 {
		return 0
	}
	return r.ChangeRate * float64(weeks-1) / 2
}

// RemovedInFullShare is the share of the assets the light run removed that the
// full crawl still has.
func (r report) RemovedInFullShare() float64 { return ratio(r.MissingLightInFull, r.MissingLight) }

// RankedRatio is the light run's ranked games over the full crawl's.
func (r report) RankedRatio() float64 { return ratio(r.RankedLight, r.RankedFull) }

func (r report) print(w io.Writer, weeks int) {
	p := func(format string, a ...any) { fmt.Fprintf(w, format+"\n", a...) }
	p("assets: base %d, full %d, light %d", r.BaseAssets, r.FullAssets, r.LightAssets)
	p("new in the full crawl that the light run has: %d of %d (%.1f%%; pass at 95%% or more)", r.NewInBoth, r.NewInFull, r.NewShare()*100)
	p("their average tags: light %.2f, full %.2f (%.1f%%; pass at 95%% or more)", r.AvgTagsLight, r.AvgTagsFull, r.TagShare()*100)
	p("sighted by the light run with title, price and link equal to the full crawl's: %d of %d (%.1f%%; pass at 99%% or more)", r.TouchedEqual, r.Touched, r.TouchedShare()*100)
	p("title or price differs, assets in both: %d of %d (%.1f%%; pass at 2%% or less)", r.Differ, r.InBoth, r.DifferShare()*100)
	p("weekly change rate %.2f%%; expected stale share with %d weeks: %.2f%% (pass at 5%% or less)", r.ChangeRate*100, weeks, r.StaleShare(weeks)*100)
	p("base assets missing from the light list: %d; the full crawl still has %d (%.1f%% of them; pass at 1%% or less; check every one against the nominations in the log)", r.MissingLight, r.MissingLightInFull, r.RemovedInFullShare()*100)
	p("ranked games: light %d, full %d (%.1f%%; pass within 5%%)", r.RankedLight, r.RankedFull, r.RankedRatio()*100)
	p("requests and index builds come from the log of the light run, not from these files")
}
