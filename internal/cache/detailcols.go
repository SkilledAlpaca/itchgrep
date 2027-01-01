package cache

import (
	"cmp"
	"math/bits"
	"slices"

	"itchgrep/internal/listings"
	"itchgrep/pkg/models"
)

// This file is what the engine keeps of the page details (ADR 0022): the filters
// of the More filters panel, the Hidden gems ordering, and the options the panel
// offers. Everything is read from the columns of listings.dat or Compute, so a
// dataset loaded either way answers the same.

// maxLanguageOptions is how many languages the panel offers at most.
const maxLanguageOptions = 60

// DetailOption is one choice of the More filters panel: the word its address
// carries, the name it shows, and how many listings of the whole dataset have it.
type DetailOption struct {
	Slug, Name string
	Count      int64
}

// DetailInfo is what the dataset can be filtered by, in the order the panel lists
// it: platforms, sessions and the like in their own order, engines, licenses and
// languages by how many listings have them. It holds only choices some listing
// has, and is nil for a dataset with no details at all.
type DetailInfo struct {
	Platforms, Engines, Licenses, Sessions, Inputs, Languages, Access []DetailOption
}

// Empty reports whether the panel would have nothing to offer.
func (d *DetailInfo) Empty() bool {
	return d == nil || len(d.Platforms)+len(d.Engines)+len(d.Licenses)+len(d.Sessions)+len(d.Inputs)+len(d.Languages)+len(d.Access) == 0
}

// detailPred is the details filters of a request in the engine's terms: masks to
// meet and, for the gems filter, the rule. It is a few numbers, so a pass over a
// million listings tests each with a handful of comparisons and no allocation.
type detailPred struct {
	// none is set when the filter cannot match anything: a choice the dataset
	// does not have, or a filter against a dataset with no details.
	none bool

	platform, input, session uint8
	access                   uint16
	lang                     uint64
	engine                   uint32
	license                  uint16
	gems                     bool
	// dated lets through only the listings with a known date (models.SortDated).
	dated bool
}

// zero reports whether the predicate lets everything through.
func (p *detailPred) zero() bool { return p == nil }

// ok reports whether listing i passes. The caller has checked none.
func (p *detailPred) ok(e *engine, i int) bool {
	d := e.det
	if d == nil || p.none {
		return false
	}
	if p.platform != 0 && d.Platforms[i]&p.platform == 0 {
		return false
	}
	if p.session != 0 && d.Session[i] != p.session {
		return false
	}
	if p.input != 0 && d.Inputs[i]&p.input == 0 {
		return false
	}
	if p.access != 0 && d.Access[i]&p.access == 0 {
		return false
	}
	if p.lang != 0 && d.Languages[i]&p.lang == 0 {
		return false
	}
	if p.engine != 0 && d.Engine[i]&p.engine == 0 {
		return false
	}
	if p.license != 0 && d.License[i]&p.license == 0 {
		return false
	}
	if p.gems && !models.IsGem(int(d.Score[i]), int(d.Ratings[i])) {
		return false
	}
	if p.dated && e.feedKey(i) == 0 {
		return false
	}
	return true
}

// detailPredFor compiles the request's details filters and the gems rule, or
// returns nil when there is none to apply. A word the dataset has no listing for
// makes a filter that matches nothing, as an unknown tag does.
func (e *engine) detailPredFor(f models.DetailFilter, sortKey string) *detailPred {
	gems, dated := sortKey == models.SortGems, sortKey == models.SortDated
	if f.IsZero() && !gems && !dated {
		return nil
	}
	p := &detailPred{gems: gems, dated: dated}
	d := e.det
	if d == nil {
		p.none = true
		return p
	}
	facet := func(list []models.Facet, slug string) (bit int, ok bool) {
		if slug == "" {
			return 0, true
		}
		i := models.FacetIndex(list, slug)
		return i, i >= 0
	}
	if i, ok := facet(models.Platforms, f.Platform); !ok {
		p.none = true
	} else if f.Platform != "" {
		p.platform = 1 << uint(i)
	}
	if i, ok := facet(models.Sessions, f.Session); !ok {
		p.none = true
	} else if f.Session != "" {
		p.session = uint8(i + 1)
	}
	if i, ok := facet(models.Inputs, f.Input); !ok {
		p.none = true
	} else if f.Input != "" {
		p.input = 1 << uint(i)
	}
	if i, ok := facet(models.Access, f.Access); !ok {
		p.none = true
	} else if f.Access != "" {
		p.access = 1 << uint(i)
	}
	if i, ok := facet(models.Languages, f.Language); !ok {
		p.none = true
	} else if f.Language != "" {
		p.lang = 1 << uint(i)
	}
	if f.Engine != "" {
		if p.engine = slugBits[uint32](d.Engines, f.Engine); p.engine == 0 {
			p.none = true
		}
	}
	if f.License != "" {
		if p.license = slugBits[uint16](d.Licenses, f.License); p.license == 0 {
			p.none = true
		}
	}
	return p
}

// slugBits is the bits of every name of names whose slug is slug, so a listing
// with any of the names that share a slug matches. It is 0 when no name does.
func slugBits[T uint16 | uint32](names []string, slug string) T {
	var bits T
	for i, n := range names {
		if models.DetailSlug(n) == slug {
			bits |= 1 << uint(i)
		}
	}
	return bits
}

// postFor is the details filter of a request as the text path applies it to the
// matches the index gives (nil for none).
func (v *view) postFor(opts SearchOptions) *detailPred {
	if v.eng == nil {
		return nil
	}
	return v.eng.detailPredFor(opts.Details, opts.Sort)
}

// setupDetails makes what the engine keeps of the details from the columns: the
// gems ordering, the count of scored listings, and the options. It is a no-op for
// a dataset with no details.
func (e *engine) setupDetails(d *listings.DetailColumns) {
	e.gemOrder, e.datedOrder = []int32{}, []int32{}
	if d == nil {
		return
	}
	e.det = d
	for i := 0; i < e.n; i++ {
		if d.Dated[i] > 0 {
			e.nDated++
		}
		if e.feedKey(i) > 0 {
			e.datedOrder = append(e.datedOrder, int32(i))
		}
		if d.Score[i] > 0 && d.Ratings[i] > 0 {
			e.nScored++
		}
		if models.IsGem(int(d.Score[i]), int(d.Ratings[i])) {
			e.gemOrder = append(e.gemOrder, int32(i))
		}
	}
	weight := func(p int32) int { return models.GemWeight(int(d.Score[p]), int(d.Ratings[p])) }
	slices.SortFunc(e.gemOrder, func(a, b int32) int {
		return cmp.Or(cmp.Compare(weight(b), weight(a)), cmp.Compare(a, b))
	})
	slices.SortFunc(e.datedOrder, func(a, b int32) int {
		return cmp.Or(cmp.Compare(e.feedKey(int(b)), e.feedKey(int(a))), cmp.Compare(a, b))
	})
	e.detInfo = e.detailInfo()
}

// minutesPerDay scales a listing's Dated day to the minutes feedKey counts in.
const minutesPerDay = 1440

// maxFeedKey is the largest feedKey there can be.
const maxFeedKey = models.MaxDatedDay*minutesPerDay + minutesPerDay - 1

// feedKey is the date a scoped feed orders listing i by, as minutes since
// 1970-01-01 UTC, or 0 for a listing with no date. A game assets listing always
// has the minute it was first seen, the same date the original feed uses, and
// never its Dated day. Any other listing with a Dated day has the end of that
// day, so it sorts after every asset first seen that day; a game or more
// category listing with no Dated has none.
func (e *engine) feedKey(i int) int32 {
	if !models.IsAssetKind(e.kind[i]) {
		if e.det != nil && e.det.Dated[i] > 0 {
			return int32(int(e.det.Dated[i])*minutesPerDay + minutesPerDay - 1)
		}
		return 0
	}
	if e.firstSeen[i] <= 0 {
		return 0
	}
	if day := e.firstSeen[i] / 86400; day <= 0 || day > models.MaxDatedDay {
		return 0
	}
	return int32(e.firstSeen[i] / 60)
}

// datedRank is the place of listing p in the newest-first ordering of dated
// listings as a number to sort by, smaller first. Ties are the caller's to break
// by position.
func (e *engine) datedRank(p int32) int32 {
	if e.det == nil {
		return 1 << 30
	}
	return int32(maxFeedKey) - e.feedKey(int(p))
}

// gemRank is the place of listing p in the hidden gems ordering as a number to
// sort by, smaller first: the weight turned around. Ties are the caller's to
// break by position.
func (e *engine) gemRank(p int32) int32 {
	if e.det == nil {
		return 1 << 30
	}
	return int32(100000 - models.GemWeight(int(e.det.Score[p]), int(e.det.Ratings[p])))
}

func (e *engine) moreKindsOrNil() []string {
	if e == nil {
		return nil
	}
	return e.moreKinds
}

// hasGems reports whether the dataset has enough scored listings to offer the
// Hidden gems ordering.
func (e *engine) hasGems() bool { return e != nil && e.nScored >= models.GemsMinScored }

func countBits[T uint8 | uint16 | uint32 | uint64](col []T, n int) []int64 {
	out := make([]int64, n)
	for _, v := range col {
		for v != 0 {
			if bit := bits.TrailingZeros64(uint64(v)); bit < n {
				out[bit]++
			}
			v &= v - 1
		}
	}
	return out
}

func (e *engine) detailInfo() *DetailInfo {
	d := e.det
	info := &DetailInfo{}
	fixed := func(list []models.Facet, counts []int64) []DetailOption {
		var out []DetailOption
		for i, f := range list {
			if counts[i] > 0 {
				out = append(out, DetailOption{Slug: f.Slug, Name: f.Name, Count: counts[i]})
			}
		}
		return out
	}
	info.Platforms = fixed(models.Platforms, countBits(d.Platforms, len(models.Platforms)))
	info.Inputs = fixed(models.Inputs, countBits(d.Inputs, len(models.Inputs)))
	info.Access = fixed(models.Access, countBits(d.Access, len(models.Access)))
	sessions := make([]int64, len(models.Sessions))
	for _, s := range d.Session {
		if s > 0 && int(s) <= len(sessions) {
			sessions[s-1]++
		}
	}
	info.Sessions = fixed(models.Sessions, sessions)

	byCount := func(opts []DetailOption) []DetailOption {
		slices.SortStableFunc(opts, func(a, b DetailOption) int { return cmp.Compare(b.Count, a.Count) })
		return opts
	}
	named := func(names []string, counts []int64) []DetailOption {
		var out []DetailOption
		seen := map[string]bool{}
		for i, n := range names {
			slug := models.DetailSlug(n)
			if counts[i] > 0 && slug != "" && !seen[slug] {
				seen[slug] = true
				out = append(out, DetailOption{Slug: slug, Name: n, Count: counts[i]})
			}
		}
		return byCount(out)
	}
	info.Engines = named(d.Engines, countBits(d.Engine, len(d.Engines)))
	info.Licenses = named(d.Licenses, countBits(d.License, len(d.Licenses)))
	langs := byCount(fixed(models.Languages, countBits(d.Languages, len(models.Languages))))
	if len(langs) > maxLanguageOptions {
		langs = langs[:maxLanguageOptions]
	}
	info.Languages = langs
	if info.Empty() {
		return nil
	}
	return info
}
