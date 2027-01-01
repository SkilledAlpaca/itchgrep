package web

import (
	"net/url"

	"itchgrep/internal/cache"
	"itchgrep/internal/web/templates"
	"itchgrep/pkg/models"
)

// parseDetails reads the More filters parameters (ADR 0022). Each holds one
// word. A choice from a fixed list (platform, session length, input, language,
// accessibility) is kept only when it is on the list. An engine or a license is
// a name the data holds, so it is kept when it is shaped like the address word of
// one (lower-case letters, digits and hyphens, no longer than
// models.MaxDetailSlug); one the data does not hold matches nothing, as an
// unknown tag does. Anything else is dropped, so no address can carry more than
// one short word for each of the seven, which is what bounds the pages a crawler
// can reach and the answers the cache keeps. A word the loaded data does not hold
// is dropped later, by onlyWhatTheDataHas, once the data is known.
func parseDetails(q url.Values) models.DetailFilter {
	return models.DetailFilter{
		Platform: fromList(q.Get(templates.ParamPlatform), models.Platforms),
		Engine:   nameWord(q.Get(templates.ParamEngine)),
		License:  nameWord(q.Get(templates.ParamLicense)),
		Session:  fromList(q.Get(templates.ParamSession), models.Sessions),
		Input:    fromList(q.Get(templates.ParamInput), models.Inputs),
		Language: fromList(q.Get(templates.ParamLanguage), models.Languages),
		Access:   fromList(q.Get(templates.ParamAccess), models.Access),
	}
}

func fromList(word string, list []models.Facet) string {
	if models.FacetIndex(list, word) < 0 {
		return ""
	}
	return word
}

func nameWord(word string) string {
	if word == "" || len(word) > models.MaxDetailSlug {
		return ""
	}
	for i := 0; i < len(word); i++ {
		c := word[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return ""
		}
	}
	return word
}

// onlyWhatTheDataHas drops the choices the loaded data has no way to make: a
// catalog it holds nothing of, a More filters word none of its listings carry
// (which includes every word when it has no details), and the Hidden gems sort
// when it is not offered. Such an address, hand-typed or stale, would show an
// empty page with a filter the page has no control to remove.
func onlyWhatTheDataHas(f templates.Filters, r templates.Results) templates.Filters {
	switch {
	case f.Kind == "" || f.Kind == models.KindAssets:
	case f.Kind == models.KindGames:
		if !r.HasGames {
			f.Kind = ""
		}
	case !containsKind(r.MoreKinds, f.Kind):
		f.Kind = ""
	}
	if f.Sort == models.SortGems && !r.HasGems {
		f.Sort = ""
	}
	var d templates.DetailChoices
	if r.Details != nil {
		d = *r.Details
	}
	keep := func(word string, opts []templates.DetailOption) string {
		for _, o := range opts {
			if o.Slug == word {
				return word
			}
		}
		return ""
	}
	f.Details = models.DetailFilter{
		Platform: keep(f.Details.Platform, d.Platforms),
		Engine:   keep(f.Details.Engine, d.Engines),
		License:  keep(f.Details.License, d.Licenses),
		Session:  keep(f.Details.Session, d.Sessions),
		Input:    keep(f.Details.Input, d.Inputs),
		Language: keep(f.Details.Language, d.Languages),
		Access:   keep(f.Details.Access, d.Access),
	}
	return f
}

func containsKind(list []string, kind string) bool {
	for _, k := range list {
		if k == kind {
			return true
		}
	}
	return false
}

// detailChoices is what the More filters panel offers, as the templates take it.
func detailChoices(d *cache.DetailInfo) *templates.DetailChoices {
	if d.Empty() {
		return nil
	}
	conv := func(in []cache.DetailOption) []templates.DetailOption {
		out := make([]templates.DetailOption, len(in))
		for i, o := range in {
			out[i] = templates.DetailOption{Slug: o.Slug, Name: o.Name, Count: o.Count}
		}
		return out
	}
	return &templates.DetailChoices{
		Platforms: conv(d.Platforms), Engines: conv(d.Engines), Licenses: conv(d.Licenses), Sessions: conv(d.Sessions),
		Inputs: conv(d.Inputs), Languages: conv(d.Languages), Access: conv(d.Access),
	}
}
