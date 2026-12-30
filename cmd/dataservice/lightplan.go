package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"itchgrep/internal/fetcher"
	"itchgrep/internal/storage"
	"itchgrep/pkg/models"
)

// lightPlanCommand is "dataservice light-plan [-weeks N] [-items-per-page N]": it
// prints how many views and pages each part of the light rotation reads, worked
// out from the cached tag list (tags.json) alone. It sends nothing to itch.io,
// so it can run beside a crawl and replaces the estimates in the light crawl
// plan with the exact count for the tags the site holds.
//
// The pages of a newest tag view cannot be known before a run, because they stop
// by listing id; the output gives the least (two) and the most (what the tag's
// size allows) a view can take.
func lightPlanCommand(args []string, ctx context.Context) error {
	fs := flag.NewFlagSet("light-plan", flag.ContinueOnError)
	weeks := fs.Int("weeks", loadCrawlConfig().lightWeeks, "parts in the rotation, 1 to 52 (default LIGHT_CRAWL_WEEKS)")
	perPage := fs.Int64("items-per-page", 36, "listings on one browse page")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *weeks < 1 || *weeks > MaxLightWeeks {
		return fmt.Errorf("-weeks must be from 1 to %d", MaxLightWeeks)
	}
	if *perPage < 1 {
		return errors.New("-items-per-page must be positive")
	}

	all, _, err := storage.GetTags()
	if err != nil {
		return fmt.Errorf("the tag list cannot be read, so there is nothing to plan from (run a crawl first, or check tags.json): %w", err)
	}
	var tags []models.Tag
	for _, t := range all {
		if tagInCatalog(t, fetcher.CatalogAssets) {
			tags = append(tags, t)
		}
	}
	if len(tags) == 0 {
		return errors.New("tags.json holds no asset tags, so there is nothing to plan from")
	}

	w := reportOut
	fmt.Fprintf(w, "Light plan from tags.json: %d asset tags, %d parts, %d listings a page. Nothing was sent to itch.io.\n\n", len(tags), *weeks, *perPage)

	// The first slices of every part are the same, so part 0 stands for them.
	first := fetcher.PlanLightSlices(tags, *perPage, 0, *weeks, 1)
	fixed := 2 + len(tags)
	var newestMin, newestMax int64
	for _, s := range first[2:fixed] {
		newestMin += min(2, s.PagesToFetch(*perPage))
		newestMax += s.PagesToFetch(*perPage)
	}
	fmt.Fprintf(w, "Every run\n")
	fmt.Fprintf(w, "  root view:                      %d pages\n", first[0].PagesToFetch(*perPage))
	fmt.Fprintf(w, "  newest view:                    %d pages\n", first[1].PagesToFetch(*perPage))
	fmt.Fprintf(w, "  newest views of %d tags: %d to %d pages (they stop by listing id)\n\n", len(tags), newestMin, newestMax)

	totalViews := 0
	var minRun, maxRun int64
	for part := 0; part < *weeks; part++ {
		plan := fetcher.PlanLightSlices(tags, *perPage, part, *weeks, 1)
		var pages int64
		for _, s := range plan[fixed:] {
			pages += s.PagesToFetch(*perPage)
		}
		totalViews += len(plan) - fixed
		fmt.Fprintf(w, "part %d of %d: %d views, %d pages\n", part+1, *weeks, len(plan)-fixed, pages)
		run := first[0].PagesToFetch(*perPage) + first[1].PagesToFetch(*perPage) + pages
		if part == 0 || run+newestMin < minRun {
			minRun = run + newestMin
		}
		maxRun = max(maxRun, run+newestMax)
	}
	fmt.Fprintf(w, "\nrotation of %d parts: %d views\n", *weeks, totalViews)
	fmt.Fprintf(w, "browse pages in one run: %d to %d, before the asset count, tag discovery, sitemap, removal checks and games\n", minRun, maxRun)
	return nil
}
