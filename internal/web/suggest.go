package web

import (
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"itchgrep/internal/web/templates"
	"itchgrep/pkg/models"
)

// Tag suggestions for a search that found nothing: the tags whose names are close
// to the words that were typed, so "tilset farmm" offers Tileset and Farming.
//
// They are cheap by construction. The candidates are the tags the loaded data
// has (the list the sitemap and All Tags use), copied once per publish into
// slices of keys and counts; a request compares at most maxSuggestWords words
// against them with integer arithmetic and no index query, so the work is
// bounded by the size of the vocabulary and nothing a visitor types can grow it.
// An explicit tag is never a candidate: this is advice a visitor did not ask
// for, and it must not lead to a page they chose not to see.
const (
	// maxSuggestWords is how many words of the query are looked at.
	maxSuggestWords = 6
	// maxSuggestWordLen bounds a word, so the comparison stays small.
	maxSuggestWordLen = 24
	// minSuggestWordLen is the shortest word that suggests anything: two letters
	// are a prefix of half the vocabulary.
	minSuggestWordLen = 3
	// MaxSuggestions is how many tags the notice offers.
	MaxSuggestions = 4
)

type suggestTag struct {
	slug string
	// keys are what the tag is called, as TagKey spells them: the slug's and the
	// readable name's, one when they agree.
	keys                 [2]string
	nKeys                int
	assets, games, total int64
}

// suggestIndex is the candidates, built once per dataset.
type suggestIndex struct {
	tags []suggestTag
}

func newSuggestIndex(listings []models.TagListing) *suggestIndex {
	idx := &suggestIndex{tags: make([]suggestTag, 0, len(listings))}
	for _, l := range listings {
		if models.IsExplicitTag(l.Slug) || normalizeTag(l.Slug) != l.Slug {
			continue
		}
		t := suggestTag{slug: l.Slug, assets: l.Assets, games: l.Games, total: l.Total}
		t.keys[0] = templates.TagKey(l.Slug)
		t.nKeys = 1
		if name := templates.TagKey(templates.TagName(l.Slug)); name != "" && name != t.keys[0] {
			t.keys[1], t.nKeys = name, 2
		}
		if t.keys[0] == "" {
			continue
		}
		idx.tags = append(idx.tags, t)
	}
	return idx
}

func (t suggestTag) count(kind string) int64 {
	switch kind {
	case models.KindAssets:
		return t.assets
	case models.KindGames:
		return t.games
	}
	return t.total
}

// suggestWords reduces a query to the words worth comparing: letters and digits,
// lowercased, long enough, each once, the first few only.
func suggestWords(query string) []string {
	var out []string
	for _, field := range strings.Fields(query) {
		w := templates.TagKey(field)
		if utf8.RuneCountInString(w) < minSuggestWordLen || slices.Contains(out, w) {
			continue
		}
		if utf8.RuneCountInString(w) > maxSuggestWordLen {
			w = string([]rune(w)[:maxSuggestWordLen])
		}
		out = append(out, w)
		if len(out) == maxSuggestWords {
			break
		}
	}
	return out
}

// editLimit is how many single-character edits still count as the same word.
func editLimit(n int) int {
	switch {
	case n < 4:
		return 0
	case n < 8:
		return 1
	}
	return 2
}

// closeness is how near key is to word, lower being nearer, or -1 for not near:
// the same word, a name that starts with it, a word that starts with the name
// (a typo at the end, "farmm" for Farm), or a few edits away.
func closeness(word, key string) int {
	switch {
	case word == key:
		return 0
	case strings.HasPrefix(key, word):
		return 10 + min(len(key)-len(word), 9)
	case len(key) >= 4 && strings.HasPrefix(word, key):
		return 20 + min(len(word)-len(key), 9)
	}
	limit := editLimit(utf8.RuneCountInString(word))
	if limit == 0 {
		return -1
	}
	if d := editDistance(word, key, limit); d >= 0 {
		return 30 + d
	}
	return -1
}

// editDistance is the number of single-character insertions, deletions,
// substitutions, and swaps of neighbors between a and b, or -1 when it is more
// than limit. The work is bounded by limit and the shorter length.
func editDistance(a, b string, limit int) int {
	ra, rb := []rune(a), []rune(b)
	if d := len(ra) - len(rb); d > limit || -d > limit {
		return -1
	}
	prev2 := make([]int, len(rb)+1)
	prev := make([]int, len(rb)+1)
	cur := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur[0] = i
		best := cur[0]
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			v := min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
			if i > 1 && j > 1 && ra[i-1] == rb[j-2] && ra[i-2] == rb[j-1] {
				v = min(v, prev2[j-2]+1)
			}
			cur[j] = v
			best = min(best, v)
		}
		if best > limit {
			return -1
		}
		prev2, prev, cur = prev, cur, prev2
	}
	if prev[len(rb)] > limit {
		return -1
	}
	return prev[len(rb)]
}

// suggest is the tags nearest the words, nearest first and then the most used,
// none of them in skip, at most limit.
func (idx *suggestIndex) suggest(words []string, kind string, skip func(slug string) bool, limit int) []templates.TagSuggestion {
	if idx == nil || len(words) == 0 || limit <= 0 {
		return nil
	}
	type scored struct {
		slug  string
		score int
		count int64
	}
	var hits []scored
	for i := range idx.tags {
		t := &idx.tags[i]
		n := t.count(kind)
		if n <= 0 || (skip != nil && skip(t.slug)) {
			continue
		}
		best := -1
		for _, w := range words {
			for k := 0; k < t.nKeys; k++ {
				if c := closeness(w, t.keys[k]); c >= 0 && (best < 0 || c < best) {
					best = c
				}
			}
		}
		if best >= 0 {
			hits = append(hits, scored{t.slug, best, n})
		}
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].score != hits[j].score {
			return hits[i].score < hits[j].score
		}
		if hits[i].count != hits[j].count {
			return hits[i].count > hits[j].count
		}
		return hits[i].slug < hits[j].slug
	})
	if len(hits) > limit {
		hits = hits[:limit]
	}
	out := make([]templates.TagSuggestion, len(hits))
	for i, h := range hits {
		out[i] = templates.TagSuggestion{Slug: h.slug, Count: h.count}
	}
	return out
}

// suggestState is the handler's cached candidates, rebuilt only when a publish
// changes the data.
type suggestState struct {
	suggestMu  sync.Mutex
	suggestIdx *suggestIndex
	suggestAt  time.Time
}

// suggestIndexFor is the candidates for the loaded dataset, built on first use
// and again after a publish.
func (h *handler) suggestIndexFor() *suggestIndex {
	stamp := h.cache.DataUpdatedTime()
	h.suggestMu.Lock()
	defer h.suggestMu.Unlock()
	if h.suggestIdx == nil || !h.suggestAt.Equal(stamp) {
		h.suggestIdx = newSuggestIndex(h.cache.TagListings(templates.MinIndexedListings))
		h.suggestAt = stamp
	}
	return h.suggestIdx
}

// tagSuggestions are the tags close to what an empty search asked for.
func (h *handler) tagSuggestions(f templates.Filters) []templates.TagSuggestion {
	words := suggestWords(f.Query)
	if len(words) == 0 {
		return nil
	}
	skip := func(slug string) bool { return f.HasTag(slug) || f.HasNotTag(slug) }
	return h.suggestIndexFor().suggest(words, f.Kind, skip, MaxSuggestions)
}
