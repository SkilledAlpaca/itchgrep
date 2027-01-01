package templates

import (
	"net/url"
	"slices"
	"strings"
	"time"

	"itchgrep/pkg/models"
	"itchgrep/pkg/money"
)

// FeedURLFor is the address of the feed that follows these filters over one
// scope (see models.FeedScopes). It names the scope in the address, so it is a
// different feed from the original /feed, which covers assets only and keeps its
// own addresses. The catalog tab is replaced by the scope, and the sort is left
// out because a feed is always newest first. Every other filter stays, the seven
// More filters choices among them.
func (f Filters) FeedURLFor(scope models.FeedScope) string {
	v := f.Values()
	v.Del("sort")
	v.Del("kind")
	v.Set(models.FeedScopeParam, scope.Value)
	return "/feed?" + v.Encode()
}

// FeedScope is the scope the follow panel offers on this page: the one the
// catalog tab names. Data with only assets has no other scope, so it is that.
func (f Filters) FeedScope(r Results) models.FeedScope {
	if !r.HasGames && len(r.MoreKinds) == 0 {
		return models.FeedScopeForKind(models.KindAssets)
	}
	return models.FeedScopeForKind(f.Kind)
}

// NewScopedFeed is NewFeed for a feed whose address names its scope. The page it
// links back to is the search on the matching tab. dated is set when the
// entries were chosen and ordered by their own date (models.SortDated), which
// is then each entry's date.
func NewScopedFeed(f Filters, scope models.FeedScope, assets []models.Asset, rates money.Rates, newestCrawl time.Time, likeTitle string, choices *DetailChoices, dated bool) atomFeed {
	page := f
	page.Kind = scope.Kind
	title := feedTitle(f, likeTitle, choices)
	if len(f.feedParts(likeTitle, choices)) == 0 {
		title = "itchgrep — New " + scopeTitle(scope)
	} else {
		title += ", " + scope.Label
	}
	return newFeed(f.FeedURLFor(scope), page.ShareURL(), title, f, assets, rates, newestCrawl, dated)
}

func scopeTitle(scope models.FeedScope) string {
	if scope.Kind == "" {
		return "Listings"
	}
	return models.KindLabel(scope.Kind)
}

// datedTime is the moment a listing's Dated day starts, in UTC.
func datedTime(day int) time.Time {
	return time.Unix(int64(day)*86400, 0).UTC()
}

// FeedQuery is the part of a request address that picks a feed's scope, for
// handlers that must tell an original address from a scoped one.
func FeedQuery(q url.Values) (models.FeedScope, bool) {
	return models.FeedScopeFor(q.Get(models.FeedScopeParam))
}

// FeedEntryLimit is how many entries a feed holds. The feed handler's own limit
// must equal it, because the panel states it.
const FeedEntryLimit = 50

// FollowNote is the sentence block under the address in the follow panel. Every
// clause is true of the feed the address leads to.
//
// have is the catalogs the loaded data holds (Results.FeedKinds) and hasDated
// whether any listing has a known date of its own. A scoped feed lists the
// listings with a date, and game assets with none are dated by when they were
// first seen, so only the other catalogs can be left out. With no date in the
// data the feed is the original one for assets (new arrivals by first-seen date)
// and is empty for every other catalog, and the sentence says which.
//
// explicitHidden is whether this search leaves explicit listings out, and
// explicitShown whether it has some among its results: a search over data with
// none says nothing about them.
func (f Filters) FollowNote(scope models.FeedScope, have []string, hasDated, explicitHidden, explicitShown bool) string {
	limit := " that match this search, newest first, up to " + itoa(FeedEntryLimit) + "."
	var note string
	switch {
	case hasDated:
		note = "The feed lists new " + scope.NounsIn(have) + limit
		if others := undatedNouns(scope, have); others != "" {
			note += " " + capitalize(others) + " with no known date are left out."
		}
	case scope.Kind == "" || scope.Kind == models.KindAssets:
		note = "The feed lists new " + models.FeedScopeForKind(models.KindAssets).Noun + limit
		if others := othersOf(scope, have); others != "" {
			note += " " + capitalize(others) + " have no known dates yet, so they are not in the feed for now."
		}
	default:
		note = "The feed lists new " + scope.Noun + limit + " No " + scope.Noun + " have a known date yet, so the feed is empty for now."
	}
	switch {
	case explicitShown:
		note += " This search shows explicit listings, so the feed does too."
	case explicitHidden:
		note += " Explicit listings stay hidden."
	}
	if f.ResolvedSort() == models.SortGems {
		note += " The feed does not follow the Hidden gems sort."
	}
	return note
}

// undatedNouns is the nouns of the catalogs the scope covers that the feed can
// leave listings out of for having no date: every one but game assets, which are
// dated by when they were first seen when they have no date of their own. It is
// "" when the scope has none.
func undatedNouns(scope models.FeedScope, have []string) string {
	switch scope.Kind {
	case models.KindAssets:
		return ""
	case "":
		return othersOf(scope, have)
	}
	return scope.Noun
}

// othersOf is the nouns of the catalogs other than assets that the scope covers
// and the data holds, "" for none.
func othersOf(scope models.FeedScope, have []string) string {
	if scope.Kind != "" {
		return ""
	}
	rest := slices.DeleteFunc(slices.Clone(have), func(k string) bool { return k == models.KindAssets })
	if len(rest) == 0 {
		return ""
	}
	return scope.NounsIn(rest)
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
