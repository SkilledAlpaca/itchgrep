package storage

import (
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"itchgrep/internal/logging"
	"itchgrep/pkg/models"
)

// The weekly tag counts: how many published listings carry each tag, saved once
// per ISO week so a trends page can draw them later. Nothing reads them yet, and
// no build older than this one knows the folder, so it is never read by one.
//
// One gzip file per week lives in TagCountsDirName, named after the week
// ("2026-W53.json.gz"). Every publish that changes what is served (PutAssetsFrom)
// writes the file of the current week, so a later publish in the same week
// replaces that week's entry and the folder holds at most maxTagCountWeeks files.
// One file per week, and not one file for all of them, because a week's tag list
// is hundreds of kilobytes of JSON at a million listings: a publish then writes
// one compressed file of about a fifth of that and does not rewrite two years of
// weeks to add one.
const (
	// TagCountsDirName is the folder, in the data directory, of the weekly files.
	TagCountsDirName = "tagcounts"

	// TagCountsVersion is the layout of a week's file. A file with a higher number
	// was written by a newer build and is kept aside, not read and not replaced.
	TagCountsVersion = 1

	// TagCountsMinListings is how many listings a tag needs to be stored in a
	// week's entry. The long tail below it is a single listing's own invention and
	// would be most of the file; its size is kept as the distinct count.
	TagCountsMinListings = 5

	maxTagCountWeeks  = 104
	tagCountsFileExt  = ".json.gz"
	tagCountsReadCap  = 64 << 20
	tagCountsScratchN = 32
)

// TagCountSet is the tag counts of one group of listings.
type TagCountSet struct {
	// Listings is how many listings the group had, with or without tags.
	Listings int64 `json:"listings"`
	// DistinctTags is how many different tag slugs the group carried, counting the
	// ones under TagCountsMinListings that Tags leaves out.
	DistinctTags int64 `json:"distinct"`
	// Tags is each tag slug with at least TagCountsMinListings listings, and how
	// many listings carry it. A listing counts once for a tag it names twice.
	Tags map[string]int64 `json:"tags"`
}

// TagCountsWeek is one week's entry: the last publish of that ISO week (UTC).
type TagCountsWeek struct {
	Version int       `json:"version"`
	Week    string    `json:"week"`
	Time    time.Time `json:"time"`

	// Assets are the asset packs.
	Assets TagCountSet `json:"assets"`
	// Games are the games with a rank from the browse views.
	Games TagCountSet `json:"games"`
	// GamesUnranked are the games only the full catalog scan found
	// (models.Asset.Unranked), kept apart so a large import does not read as a
	// trend in Games.
	GamesUnranked TagCountSet `json:"gamesUnranked"`
}

// tagCountsNow is the clock of the weekly entries, replaced by a test.
var tagCountsNow = time.Now

// tagCountsWeek is the ISO week of t in UTC, as "2026-W53".
func tagCountsWeek(t time.Time) string {
	y, w := t.UTC().ISOWeek()
	return fmt.Sprintf("%04d-W%02d", y, w)
}

func tagCountsDir() string { return pathTo(TagCountsDirName) }

// tagCounter counts tags in one pass over the listings, with three counts of
// distinct tags in memory and nothing else kept of a listing.
type tagCounter struct {
	sets    [3]tagCountsAcc
	scratch []string
}

type tagCountsAcc struct {
	listings int64
	tags     map[string]int64
}

const (
	accAssets = iota
	accGames
	accUnranked
)

func newTagCounter() *tagCounter {
	c := &tagCounter{scratch: make([]string, 0, tagCountsScratchN)}
	for i := range c.sets {
		c.sets[i].tags = make(map[string]int64)
	}
	return c
}

// add counts one listing. Its tags are reduced to the slugs the tag pages accept
// (models.NormalizeTagSlug), so a tag counted here is a tag with a page.
func (c *tagCounter) add(a *models.Asset) {
	if a.IsMore() {
		// The six more categories are not counted: the weekly counts are of
		// assets and games, so a publish with categories does not look like a
		// rise in every tag (ADR 0022).
		return
	}
	acc := &c.sets[accAssets]
	if a.KindOrAsset() == models.KindGames {
		acc = &c.sets[accGames]
		if a.Unranked() {
			acc = &c.sets[accUnranked]
		}
	}
	acc.listings++
	seen := c.scratch[:0]
	for _, raw := range a.Tags {
		slug := models.NormalizeTagSlug(raw)
		if slug == "" || slices.Contains(seen, slug) {
			continue
		}
		seen = append(seen, slug)
		if n, ok := acc.tags[slug]; ok {
			acc.tags[slug] = n + 1
		} else {
			acc.tags[strings.Clone(slug)] = 1
		}
	}
	c.scratch = seen[:0]
}

func (acc *tagCountsAcc) set() TagCountSet {
	out := TagCountSet{Listings: acc.listings, DistinctTags: int64(len(acc.tags)), Tags: make(map[string]int64)}
	for tag, n := range acc.tags {
		if n >= TagCountsMinListings {
			out.Tags[tag] = n
		}
	}
	return out
}

// week is the entry for the counts so far, made at the given time.
func (c *tagCounter) week(at time.Time) TagCountsWeek {
	at = at.UTC()
	return TagCountsWeek{
		Version:       TagCountsVersion,
		Week:          tagCountsWeek(at),
		Time:          at,
		Assets:        c.sets[accAssets].set(),
		Games:         c.sets[accGames].set(),
		GamesUnranked: c.sets[accUnranked].set(),
	}
}

// countingSource is an AssetSource that counts each listing as the one pass over
// it goes by, so a publish that is already writing the list does not read it
// again to count it.
type countingSource struct {
	AssetSource
	c *tagCounter
}

func (s countingSource) Each(fn func(i int, a *models.Asset) error) error {
	s.c.reset()
	return s.AssetSource.Each(func(i int, a *models.Asset) error {
		s.c.add(a)
		return fn(i, a)
	})
}

func (c *tagCounter) reset() {
	for i := range c.sets {
		c.sets[i] = tagCountsAcc{tags: make(map[string]int64)}
	}
}

// recordTagCounts saves the counts as the entry of the current week. It runs
// after the listings are written and only logs a failure: the counts are a
// record for a page that does not exist yet, and a publish must never stop or
// fail for them.
func recordTagCounts(c *tagCounter) {
	defer func() {
		if r := recover(); r != nil {
			logging.Warning("Recording the weekly tag counts failed: %v", r)
		}
	}()
	if err := putTagCounts(c.week(tagCountsNow())); err != nil {
		logging.Warning("Recording the weekly tag counts failed: %v", err)
	}
}

func putTagCounts(w TagCountsWeek) error {
	dir := tagCountsDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("os.MkdirAll %s: %w", dir, err)
	}
	sweepTagCountTemps(dir)

	tmp, err := os.CreateTemp(dir, w.Week+tagCountsFileExt+".tmp-*")
	if err != nil {
		return fmt.Errorf("os.CreateTemp: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	zw := gzip.NewWriter(tmp)
	if err := json.NewEncoder(zw).Encode(w); err != nil {
		tmp.Close()
		return fmt.Errorf("Write %s: %w", tmpName, err)
	}
	if err := zw.Close(); err != nil {
		tmp.Close()
		return fmt.Errorf("Write %s: %w", tmpName, err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("Sync %s: %w", tmpName, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("Close %s: %w", tmpName, err)
	}
	if err := os.Rename(tmpName, filepath.Join(dir, w.Week+tagCountsFileExt)); err != nil {
		return fmt.Errorf("os.Rename: %w", err)
	}
	syncDir(dir)
	trimTagCountWeeks(dir)
	return nil
}

// sweepTagCountTemps removes leftovers of a write that was killed before its
// rename, the way cleanupOrphanedTempFiles does for the data directory.
func sweepTagCountTemps(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-orphanTempFileAge)
	for _, e := range entries {
		if e.IsDir() || !strings.Contains(e.Name(), ".tmp-") {
			continue
		}
		if info, err := e.Info(); err == nil && info.ModTime().Before(cutoff) {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// tagCountWeekFiles is the names of the weekly files in dir, oldest week first.
func tagCountWeekFiles(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var names []string
	for _, e := range entries {
		n := e.Name()
		if e.IsDir() || !strings.HasSuffix(n, tagCountsFileExt) || !isWeekName(strings.TrimSuffix(n, tagCountsFileExt)) {
			continue
		}
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}

// isWeekName reports whether s has the shape of "2026-W53".
func isWeekName(s string) bool {
	if len(s) != 8 || s[4] != '-' || s[5] != 'W' {
		return false
	}
	for _, i := range []int{0, 1, 2, 3, 6, 7} {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func trimTagCountWeeks(dir string) {
	names := tagCountWeekFiles(dir)
	for len(names) > maxTagCountWeeks {
		if err := os.Remove(filepath.Join(dir, names[0])); err != nil {
			logging.Warning("Removing the oldest weekly tag counts %s failed: %v", names[0], err)
		}
		names = names[1:]
	}
}

// GetTagCounts returns the weekly tag counts, oldest week first: at most 104
// weeks, one entry per ISO week (UTC), each the last publish of its week. A
// folder that does not exist yet is no weeks and no error. A week's file that is
// damaged, or was written by a newer build, is moved aside (renameCorruptAside)
// and left out; the others are still returned.
//
// Every tag is here as the publish counted it, explicit ones included
// (models.IsExplicitTag): hiding them is for the page that shows the counts, as
// the tag pages hide explicit listings by default. Tags with fewer than
// TagCountsMinListings listings in a week are not stored; TagCountSet.DistinctTags
// says how many there were. Games the catalog scan alone found are counted apart
// in GamesUnranked, so a large import does not look like a trend in Games.
func GetTagCounts() ([]TagCountsWeek, error) {
	dir := tagCountsDir()
	if _, err := os.Stat(dir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("os.Stat %s: %w", dir, err)
	}
	var weeks []TagCountsWeek
	for _, name := range tagCountWeekFiles(dir) {
		path := filepath.Join(dir, name)
		w, err := readTagCountsWeek(path)
		if err == nil && w.Week != strings.TrimSuffix(name, tagCountsFileExt) {
			err = fmt.Errorf("the file is for week %q", w.Week)
		}
		if err != nil {
			logging.Error("The weekly tag counts %s could not be used: %v", path, err)
			moveAside(path)
			continue
		}
		weeks = append(weeks, w)
	}
	return weeks, nil
}

func readTagCountsWeek(path string) (TagCountsWeek, error) {
	var w TagCountsWeek
	f, err := os.Open(path)
	if err != nil {
		return w, err
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return w, err
	}
	defer zr.Close()
	dec := json.NewDecoder(io.LimitReader(zr, tagCountsReadCap))
	if err := dec.Decode(&w); err != nil {
		return w, err
	}
	if w.Version > TagCountsVersion {
		return w, fmt.Errorf("version %d is newer than this build's %d", w.Version, TagCountsVersion)
	}
	if w.Version < 1 {
		return w, fmt.Errorf("version %d", w.Version)
	}
	return w, nil
}

// moveAside is renameCorruptAside for a file anywhere in the data directory.
func moveAside(path string) {
	dst := fmt.Sprintf("%s.corrupt-%d", path, time.Now().Unix())
	if err := os.Rename(path, dst); err != nil {
		logging.Error("%s could not be moved aside to %s: %v", path, dst, err)
		return
	}
	logging.Error("%s moved aside to %s for inspection", path, dst)
}
