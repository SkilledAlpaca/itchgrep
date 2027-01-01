package templates

import (
	"net/url"
	"strconv"
	"strings"

	"itchgrep/pkg/models"
)

// This file is the page details on the site (ADR 0022): the More filters panel's
// parameters, the score line of a card, and the More categories tabs.

// The query parameters of the More filters panel. Each holds the address word of
// one choice, and at most one choice for each.
const (
	ParamPlatform = "platform"
	ParamEngine   = "engine"
	ParamLicense  = "license"
	ParamSession  = "session"
	ParamInput    = "input"
	ParamLanguage = "lang"
	ParamAccess   = "access"
)

// MoreFiltersID is the id of the panel, which the toggle names.
const MoreFiltersID = "more-filters"

// DetailOption is one choice of a More filters select: the word its address
// carries, its name, and how many listings of the dataset have it.
type DetailOption struct {
	Slug, Name string
	Count      int64
}

// DetailChoices is what the More filters panel offers, from the published data.
// Only choices some listing has are in it.
type DetailChoices struct {
	Platforms, Engines, Licenses, Sessions, Inputs, Languages, Access []DetailOption
}

// Empty reports whether there is nothing to choose from.
func (d *DetailChoices) Empty() bool {
	return d == nil || len(d.Platforms)+len(d.Engines)+len(d.Licenses)+len(d.Sessions)+len(d.Inputs)+len(d.Languages)+len(d.Access) == 0
}

type detailField struct {
	param string
	value *string
}

func (f *Filters) detailFields() [7]detailField {
	d := &f.Details
	return [7]detailField{
		{ParamPlatform, &d.Platform}, {ParamEngine, &d.Engine}, {ParamLicense, &d.License}, {ParamSession, &d.Session},
		{ParamInput, &d.Input}, {ParamLanguage, &d.Language}, {ParamAccess, &d.Access},
	}
}

// addDetailValues writes the set detail filters as query parameters.
func (f Filters) addDetailValues(v url.Values) {
	for _, d := range f.detailFields() {
		if *d.value != "" {
			v.Set(d.param, *d.value)
		}
	}
}

// HasDetails reports whether any More filters choice is made.
func (f Filters) HasDetails() bool { return !f.Details.IsZero() }

// DetailCount is how many More filters choices are made, which the toggle shows.
func (f Filters) DetailCount() int { return f.Details.Count() }

// WithDetails returns these filters with the More filters choices replaced.
func (f Filters) WithDetails(d models.DetailFilter) Filters {
	next := f
	next.Details = d
	return next
}

// DetailsCleared returns these filters without any More filters choice, and
// without the Hidden gems sort, which is a filter too.
func (f Filters) DetailsCleared() Filters {
	next := f
	next.Details = models.DetailFilter{}
	return next
}

// DetailFilterLabel is a More filters choice in words for the live status, or ""
// when none is made, written from the option names the page offers.
func (f Filters) DetailFilterLabel(choices *DetailChoices) string {
	if !f.HasDetails() {
		return ""
	}
	var parts []string
	name := func(opts []DetailOption, slug string) string {
		for _, o := range opts {
			if o.Slug == slug {
				return o.Name
			}
		}
		return slug
	}
	if choices == nil {
		choices = &DetailChoices{}
	}
	d := f.Details
	for _, p := range []struct {
		slug string
		opts []DetailOption
	}{{d.Platform, choices.Platforms}, {d.Engine, choices.Engines}, {d.License, choices.Licenses}, {d.Session, choices.Sessions}, {d.Input, choices.Inputs}, {d.Language, choices.Languages}, {d.Access, choices.Access}} {
		if p.slug != "" {
			parts = append(parts, name(p.opts, p.slug))
		}
	}
	return strings.Join(parts, ", ")
}

// moreFiltersOpen is whether the panel is open when the page loads: it is while
// any choice in it is made, so a visitor sees why the list is short.
func moreFiltersOpen(f Filters) bool { return f.HasDetails() }

// moreFiltersToggleLabel is the toggle's visible word.
const moreFiltersToggleLabel = "More filters"

// ratingsText is the count of ratings as the card says it: "(31 ratings)".
func ratingsText(n int) string {
	if n == 1 {
		return "(1 rating)"
	}
	return "(" + humanizeCount(int64(n)) + " ratings)"
}

// ShowsScore reports whether a card has a score line: the score and the count of
// ratings are both known.
func ShowsScore(a models.Asset) bool { return a.Rated() }

// scoreName is the accessible name of a score: "Rated 4.9 out of 5, 31 ratings".
func scoreName(a models.Asset) string {
	n := "ratings"
	if a.Ratings == 1 {
		n = "rating"
	}
	return "Rated " + a.ScoreText() + " out of 5, " + humanizeCount(int64(a.Ratings)) + " " + n
}

// kindEyebrow is what a card of one of the more categories calls itself, "Tool"
// or "Game mod".
func kindEyebrow(kind string) string {
	one, _ := models.KindNoun(kind)
	if one == "" {
		return ""
	}
	return strings.ToUpper(one[:1]) + one[1:]
}

// MoreTabs is the more categories a page offers as tabs: the ones the dataset
// holds, in the order of models.MoreKinds, and the one in force even when it is
// empty here (a link to a category with nothing in it still shows its own tab).
func MoreTabs(have []string, active string) []string {
	var out []string
	for _, k := range models.MoreKinds {
		if k == active || containsString(have, k) {
			out = append(out, k)
		}
	}
	return out
}

func containsString(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// numberOf is a count for an attribute.
func numberOf(n int) string { return strconv.Itoa(n) }
