package models

import (
	"slices"
	"strings"
)

// FeedScopeParam is the query parameter that names which kinds of listing a
// search feed covers. A feed address without it is the original one and covers
// assets only, so every subscription made before the parameter existed keeps
// returning what it always did.
const FeedScopeParam = "covers"

// FeedScope is one choice of what a search feed covers.
type FeedScope struct {
	// Value is what the address carries after covers=.
	Value string
	// Label is the words a feed title ends with.
	Label string
	// Noun is what the panel says the feed lists, in "lists new ...".
	Noun string
	// Kind is the catalog the search is limited to, or "" for every catalog.
	Kind string
}

// FeedScopes is the one list of what a feed can cover. The feed handler reads
// it, and so do the address builder and the panel text. It is made from the one
// list of kinds (kinds.go), so a new category has its scope the moment it has a
// kind. "all" stays first: it is the choice that has no catalog limit, and it
// covers every kind in the list.
var FeedScopes = feedScopes()

func feedScopes() []FeedScope {
	scopes := []FeedScope{
		{Value: "all", Label: "all listings", Kind: ""},
		{Value: KindAssets, Label: "game assets", Noun: "game assets", Kind: KindAssets},
		{Value: KindGames, Label: "games", Noun: "games", Kind: KindGames},
	}
	for _, k := range MoreKinds {
		_, many := KindNoun(k)
		scopes = append(scopes, FeedScope{Value: k, Label: many, Noun: many, Kind: k})
	}
	return scopes
}

// NounsIn is what the panel says the feed lists. The all scope names the noun of
// each kind in have (the kinds the loaded data holds), in the order of the list,
// so it never names a category the site has no listing in.
func (s FeedScope) NounsIn(have []string) string {
	if s.Kind != "" {
		return s.Noun
	}
	var nouns []string
	for _, o := range FeedScopes {
		if o.Kind != "" && slices.Contains(have, o.Kind) {
			nouns = append(nouns, o.Noun)
		}
	}
	switch len(nouns) {
	case 0:
		return "listings"
	case 1:
		return nouns[0]
	}
	last := len(nouns) - 1
	return strings.Join(nouns[:last], ", ") + " and " + nouns[last]
}

// FeedScopeFor finds a scope by the value in an address.
func FeedScopeFor(value string) (FeedScope, bool) {
	for _, s := range FeedScopes {
		if s.Value == value {
			return s, true
		}
	}
	return FeedScope{}, false
}

// FeedScopeForKind is the scope that matches a catalog tab: "" for the All tab.
func FeedScopeForKind(kind string) FeedScope {
	for _, s := range FeedScopes {
		if s.Kind == kind {
			return s
		}
	}
	return FeedScopes[0]
}
