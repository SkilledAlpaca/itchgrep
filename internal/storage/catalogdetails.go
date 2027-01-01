package storage

import (
	"cmp"
	"slices"
	"time"

	"itchgrep/pkg/models"
)

// maxDistinctNames bounds how many different engine or license names the count of
// a publish remembers. Page text is untrusted and a catalog of two million pages
// can hold two million made-up names; past this many new names are not counted,
// and a name that was not counted cannot reach the most common few anyway.
const maxDistinctNames = 50_000

// DetailVocab turns the details of catalog records into what a publish puts on a
// listing (ADR 0022). Platforms, inputs, session lengths, accessibility options
// and languages are looked up in the fixed vocabularies of package models. Engines
// and licenses have no fixed list, so a first pass over the catalog counts them
// (Count), Freeze picks the most common (models.MaxPublishedEngines and
// MaxPublishedLicenses), and only those names are kept by Read.
type DetailVocab struct {
	engines, licenses map[string]int
	keepEngines       map[string]struct{}
	keepLicenses      map[string]struct{}
	frozen            bool
	// now is the instant dates are held to: none is later. Zero means the time of
	// the read; tests set it with SetNow.
	now time.Time
}

// SetNow fixes the instant the dates of Read are held to.
func (v *DetailVocab) SetNow(t time.Time) { v.now = t }

// NewDetailVocab returns a vocabulary that has counted nothing.
func NewDetailVocab() *DetailVocab {
	return &DetailVocab{engines: map[string]int{}, licenses: map[string]int{}}
}

func count(m map[string]int, names []string) {
	for _, n := range names {
		if _, seen := m[n]; seen || len(m) < maxDistinctNames {
			m[n]++
		}
	}
}

// Count adds the engine and license names of a record that has details.
func (v *DetailVocab) Count(rec CatalogRecord) {
	if !rec.HasDetails() {
		return
	}
	count(v.engines, models.NormalizeEngines(rec.Engine))
	count(v.licenses, models.NormalizeLicenses(rec.License))
}

func top(m map[string]int, limit int) map[string]struct{} {
	names := make([]string, 0, len(m))
	for n := range m {
		names = append(names, n)
	}
	slices.SortFunc(names, func(a, b string) int { return cmp.Or(cmp.Compare(m[b], m[a]), cmp.Compare(a, b)) })
	if len(names) > limit {
		names = names[:limit]
	}
	keep := make(map[string]struct{}, len(names))
	for _, n := range names {
		keep[n] = struct{}{}
	}
	return keep
}

// Freeze ends the counting and fixes which engine and license names are kept.
func (v *DetailVocab) Freeze() {
	v.keepEngines = top(v.engines, models.MaxPublishedEngines)
	v.keepLicenses = top(v.licenses, models.MaxPublishedLicenses)
	v.frozen = true
}

// Engines are the engine names that are kept, in no order.
func (v *DetailVocab) Engines() []string { return keys(v.keepEngines) }

// Licenses are the license names that are kept, in no order.
func (v *DetailVocab) Licenses() []string { return keys(v.keepLicenses) }

func keys(m map[string]struct{}) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func filter(names []string, keep map[string]struct{}) []string {
	var out []string
	for _, n := range names {
		if _, ok := keep[n]; ok {
			out = append(out, n)
		}
	}
	return out
}

// Read is the details of a record as a listing holds them: an Asset with only the
// detail fields set. ok is false for a record whose page was read before the
// details were saved, and for one whose page said nothing that is kept.
//
// A score outside 1 to 50 is dropped, and so is a score with no count of ratings:
// the count says how many people gave it. Freeze must have been called.
func (v *DetailVocab) Read(rec CatalogRecord) (a models.Asset, ok bool) {
	found := rec.Found
	if found == 0 {
		found = rec.Sighted
	}
	now := v.now
	if now.IsZero() {
		now = time.Now()
	}
	a.Dated = models.ListingDay(rec.Published, rec.Released, found, now)
	if !rec.HasDetails() {
		return a, a.Dated != 0
	}
	if rec.Ratings > 0 {
		a.Ratings = rec.Ratings
		if rec.Score >= 1 && rec.Score <= 50 {
			a.Score = rec.Score
		}
	}
	a.Platforms = models.NormalizePlatforms(rec.Platforms)
	a.Engines = filter(models.NormalizeEngines(rec.Engine), v.keepEngines)
	a.Licenses = filter(models.NormalizeLicenses(rec.License), v.keepLicenses)
	a.Session = models.NormalizeSession(rec.Session)
	a.Inputs = models.NormalizeInputs(rec.Inputs)
	a.Languages = models.NormalizeLanguages(rec.Languages)
	a.Access = models.NormalizeAccessibility(rec.Accessibility)
	return a, a.HasDetails()
}
