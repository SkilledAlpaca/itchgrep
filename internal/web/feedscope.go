package web

import "itchgrep/pkg/models"

// feedPlan is what a feed asks the search for.
type feedPlan struct {
	// kind is the catalog, "" for every catalog.
	kind string
	// minFirstSeen is the first-seen floor, 0 for none.
	minFirstSeen int64
	// sort is the ordering.
	sort string
	// dated is set when the entries are dated by the listing's own date
	// (models.SortDated) and not by when it was first seen.
	dated bool
}

// feedSearch is what a feed asks for.
//
// An address that does not name a scope is an original one and gets what it
// always got: assets with a first-seen date, newest first, which is what an
// arrival is. A scoped address covers the catalogs its scope names and lists
// the listings with a date, newest first, each dated by that date. A game asset
// with no date of its own is dated by when it was first seen, the date the
// original feed uses. Games and the more categories have no first-seen date, so
// a floor on it would leave them out, and they need a date of their own.
func feedSearch(scope models.FeedScope, scoped bool) feedPlan {
	if !scoped {
		return originalFeed
	}
	return feedPlan{kind: scope.Kind, sort: models.SortDated, dated: true}
}

// originalFeed is the feed of every address that names no scope.
var originalFeed = feedPlan{kind: models.KindAssets, minFirstSeen: 1, sort: models.SortNew}

// feedFallback is what a scoped feed asks for when the loaded data has no listing
// with a date of its own, which is true until a publish carries them: the
// original feed for the scopes that include assets, the only listings that have a
// date of any kind then. The other scopes have nothing to list, which is false
// here.
func feedFallback(scope models.FeedScope) (feedPlan, bool) {
	if scope.Kind == "" || scope.Kind == models.KindAssets {
		return originalFeed, true
	}
	return feedPlan{}, false
}
