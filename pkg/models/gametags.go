package models

import (
	"regexp"
	"slices"
	"sort"
	"strings"
)

// Outcomes of reading a game's own itch.io page for its tags.
const (
	GameTagOK     = "ok"     // the page's info table listed tags or genres
	GameTagNone   = "none"   // the page answered but listed no tags and no genres
	GameTagGone   = "gone"   // 404 or 410
	GameTagFailed = "failed" // an error, a refusal or an unexpected status; Fails counts them
)

const (
	// MaxTagsPerGame bounds the tags a page reading may add to one game. A
	// game's existing tags are never dropped; the page's tags fill what room is
	// left. itch.io allows a game about ten tags and a genre, so thirty is slack
	// for the tag-page tags that pages do not list, not a limit a real game meets.
	MaxTagsPerGame = 30

	// MinSharedGameTag is how many indexed games must carry a slug on their pages
	// for it to count as a tag when it is not in itch.io's games vocabulary.
	// One-off tags (fnf-test-huggy-wuggy) are noise: nobody filters by them and
	// every one costs a tag-list row. Five keeps a tag that a handful of games
	// really share and drops the long tail of single games' private labels.
	MinSharedGameTag = 5

	// GameTagMaxMissing is how many publishes a game may be absent from the index
	// before its reading is dropped from the stored file.
	GameTagMaxMissing = 3

	gameTagFileVersion = 1
	maxSlugLen         = 48
)

var tagSlugPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// ValidTagSlug reports whether s is a well-formed tag slug: lowercase letters,
// digits and hyphens, not starting with a hyphen, at most 48 bytes.
func ValidTagSlug(s string) bool {
	return len(s) > 0 && len(s) <= maxSlugLen && tagSlugPattern.MatchString(s)
}

// GameTagReading is what reading one game's own page found. The slugs are one
// space-joined string, sorted, because that is half the size of a JSON array
// for a file with a row for every indexed game.
type GameTagReading struct {
	Slugs   string `json:"s,omitempty"`
	At      int64  `json:"t"` // unix seconds of the last attempt
	Outcome string `json:"o"`
	Fails   int    `json:"f,omitempty"` // consecutive failed attempts
	Missing int    `json:"m,omitempty"` // publishes this game has been absent from the index

	// Empty is set on an ok reading when a later read of the page found no tags.
	// One empty read does not replace a good reading; a second one, on a later
	// run, does.
	Empty bool `json:"e,omitempty"`
}

// SlugList is the slugs read, in order.
func (r GameTagReading) SlugList() []string { return strings.Fields(r.Slugs) }

// HasPage reports whether the reading holds a page that was actually read.
func (r GameTagReading) HasPage() bool {
	return r.Outcome == GameTagOK || r.Outcome == GameTagNone
}

// GameTagFile is the stored set of readings, keyed by GameId.
type GameTagFile struct {
	Version int `json:"v"`
	// Pruned is the assets.json time (unix nanoseconds) at which absent games
	// were last counted, so two runs against one publish count it once.
	Pruned int64 `json:"p,omitempty"`
	// Run is when the last run of the stage began (unix seconds).
	Run int64 `json:"r,omitempty"`
	// Done is when the last run that was not cut short ended (unix seconds). A
	// run is unfinished while Run is later than Done: the process was killed or
	// asked to stop, and the stage resumes it at the next start without waiting.
	Done int64 `json:"d,omitempty"`
	// Resumes counts the starts that picked up an unfinished run since a run
	// last finished, so a process that keeps dying is not restarted into the
	// stage forever.
	Resumes int `json:"x,omitempty"`
	// Unpublished is set when readings changed that no rebuild has published
	// yet, so a run that was stopped after saving some, or that has nothing left
	// to read, still publishes them when it ends.
	Unpublished bool                      `json:"u,omitempty"`
	Games       map[string]GameTagReading `json:"g"`
}

// NewGameTagFile is an empty file.
func NewGameTagFile() GameTagFile {
	return GameTagFile{Version: gameTagFileVersion, Games: map[string]GameTagReading{}}
}

// JoinSlugs validates, deduplicates and sorts slugs into a reading's string.
func JoinSlugs(slugs []string) string {
	clean := make([]string, 0, len(slugs))
	for _, s := range slugs {
		if ValidTagSlug(s) {
			clean = append(clean, s)
		}
	}
	slices.Sort(clean)
	clean = slices.Compact(clean)
	return strings.Join(clean, " ")
}

// Prune counts, for the publish identified by publish, every reading whose game
// is not in present, drops those absent for GameTagMaxMissing publishes, and
// resets the count of those that are present. It does nothing a second time for
// the same publish. It returns how many readings it dropped.
func (f *GameTagFile) Prune(present map[string]struct{}, publish int64) int {
	if f.Pruned == publish || f.Games == nil {
		return 0
	}
	f.Pruned = publish
	dropped := 0
	for id, r := range f.Games {
		if _, ok := present[id]; ok {
			if r.Missing != 0 {
				r.Missing = 0
				f.Games[id] = r
			}
			continue
		}
		r.Missing++
		if r.Missing >= GameTagMaxMissing {
			delete(f.Games, id)
			dropped++
			continue
		}
		f.Games[id] = r
	}
	return dropped
}

// CountRead is how many of the games have a reading of a page.
func CountRead(games []Asset, f GameTagFile) int64 {
	var n int64
	for _, g := range games {
		if g.KindOrAsset() == KindGames && f.Games[g.GameId].HasPage() {
			n++
		}
	}
	return n
}

// Intern replaces every tag string in assets with one shared copy. A decoded
// asset list holds a separate string for every tag of every game; with about
// eight tags on 92,387 games that is some 700,000 small strings for a few
// thousand distinct values. It returns the interner, which MergeGameTags can
// reuse. It writes into the tag slices it is given, so it is for a list just
// decoded, not one other code is reading.
func Intern(assets []Asset) map[string]string {
	in := make(map[string]string, 4096)
	for i := range assets {
		internTags(assets[i].Tags, in)
	}
	return in
}

// Interner hands back one shared copy of each distinct string it is given. The
// loader uses it for the fields that repeat across listings (authors, prices,
// genres, kinds and tags), so a list of two million listings holds each of those
// values once rather than once per listing. It is only for the duration of a
// load: the map is dropped afterwards and the listings keep the shared strings.
type Interner struct{ m map[string]string }

// NewInterner returns an empty Interner.
func NewInterner() *Interner { return &Interner{m: make(map[string]string, 4096)} }

// String returns the shared copy of s.
func (in *Interner) String(s string) string {
	if c, ok := in.m[s]; ok {
		return c
	}
	in.m[s] = s
	return s
}

// Asset replaces the repeated strings of a with their shared copies. It writes
// into a's tag slice, so it is for a listing just decoded, not one other code
// is reading.
func (in *Interner) Asset(a *Asset) {
	a.Author = in.String(a.Author)
	a.Price = in.String(a.Price)
	a.Genre = in.String(a.Genre)
	a.Kind = in.String(a.Kind)
	internTags(a.Tags, in.m)
}

func internTags(tags []string, in map[string]string) {
	for i, t := range tags {
		if c, ok := in[t]; ok {
			tags[i] = c
		} else {
			in[t] = t
		}
	}
}

// CapTags cuts tags to MaxTagsPerGame, keeping the most widely shared first (by
// the counts in shared, then by name). The explicit tags are exempt from the cut:
// they are all kept, and the others fill what room is left, so a listing that is
// explicit never stops being so for having many tags. The result is a new slice
// when anything was cut, and the order is not defined.
func CapTags(tags []string, shared map[string]int) []string {
	if len(tags) <= MaxTagsPerGame {
		return tags
	}
	var explicit, rest []string
	for _, t := range tags {
		if IsExplicitTag(t) {
			explicit = append(explicit, t)
		} else {
			rest = append(rest, t)
		}
	}
	sort.Slice(rest, func(i, j int) bool {
		if shared[rest[i]] != shared[rest[j]] {
			return shared[rest[i]] > shared[rest[j]]
		}
		return rest[i] < rest[j]
	})
	if room := max(MaxTagsPerGame-len(explicit), 0); len(rest) > room {
		rest = rest[:room]
	}
	return append(explicit, rest...)
}

// MergeGameTags adds what the games' own pages say to their tags, in place, and
// is idempotent: merging the result again changes nothing.
//
// A game's tags become its existing tags (the tag pages' and its genre, never
// dropped), plus the slugs its page listed that are known: in vocab, itch.io's
// games vocabulary from tags.json, or listed by at least MinSharedGameTag of
// the games passed in. Malformed slugs are dropped. The page's slugs fill only
// the room MaxTagsPerGame leaves, the most widely shared first. Only games whose
// page was read (HasPage) change, and each gets a new tag slice with interned
// strings: the slice the caller held is never written through.
func MergeGameTags(assets []Asset, f GameTagFile, vocab map[string]struct{}) {
	m := NewGameTagMerger(f, vocab)
	if m == nil {
		return
	}
	for i := range assets {
		m.Count(&assets[i])
	}
	for i := range assets {
		m.Apply(&assets[i])
	}
}

// GameTagMerger is MergeGameTags for a list that is read one listing at a time:
// every listing goes through Count first, and then, in a second pass, through
// Apply, which is what MergeGameTags does to each listing once the counts are in.
// It holds the counts of the slugs, not the listings.
type GameTagMerger struct {
	f      GameTagFile
	vocab  map[string]struct{}
	in     map[string]string
	shared map[string]int
}

// NewGameTagMerger returns the merger for the readings f, or nil when there are
// none (then no listing changes and neither pass is needed).
func NewGameTagMerger(f GameTagFile, vocab map[string]struct{}) *GameTagMerger {
	if len(f.Games) == 0 {
		return nil
	}
	return &GameTagMerger{f: f, vocab: vocab, in: make(map[string]string, 4096), shared: make(map[string]int, 4096)}
}

// Count is the first pass: it counts the slugs of a game whose page was read.
func (m *GameTagMerger) Count(a *Asset) {
	if a.KindOrAsset() != KindGames {
		return
	}
	r, ok := m.f.Games[a.GameId]
	if !ok || !r.HasPage() {
		return
	}
	for _, s := range r.SlugList() {
		m.shared[s]++
	}
}

// Apply is the second pass: it merges the page's slugs into the tags of a, and
// gives the game its genre as a tag. A listing that is not a game whose page was
// read is left as it is.
func (m *GameTagMerger) Apply(a *Asset) {
	if a.KindOrAsset() != KindGames {
		return
	}
	r, ok := m.f.Games[a.GameId]
	if !ok || !r.HasPage() {
		return
	}
	shared := m.shared
	var extra []string
	for _, s := range r.SlugList() {
		if !ValidTagSlug(s) || slices.Contains(a.Tags, s) {
			continue
		}
		// An explicit tag is always kept, shared or not, whatever room is left.
		if _, known := m.vocab[s]; known || shared[s] >= MinSharedGameTag || IsExplicitTag(s) {
			extra = append(extra, s)
		}
	}
	var explicit []string
	rest := extra[:0]
	for _, s := range extra {
		if IsExplicitTag(s) {
			explicit = append(explicit, s)
		} else {
			rest = append(rest, s)
		}
	}
	extra = rest
	room := MaxTagsPerGame - len(a.Tags) - len(explicit)
	if len(extra)+len(explicit) > 0 {
		sort.Slice(extra, func(x, y int) bool {
			if shared[extra[x]] != shared[extra[y]] {
				return shared[extra[x]] > shared[extra[y]]
			}
			return extra[x] < extra[y]
		})
		if len(extra) > max(room, 0) {
			extra = extra[:max(room, 0)]
		}
		extra = append(extra, explicit...)
		tags := make([]string, 0, len(a.Tags)+len(extra))
		tags = append(tags, a.Tags...)
		tags = append(tags, extra...)
		slices.Sort(tags)
		a.Tags = tags
	}
	*a = a.WithGenreTag()
	own := make([]string, len(a.Tags))
	copy(own, a.Tags)
	internTags(own, m.in)
	a.Tags = own
}
