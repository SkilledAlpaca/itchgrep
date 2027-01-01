package main

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"itchgrep/internal/storage"
	"itchgrep/pkg/models"
	"itchgrep/pkg/money"
)

// defaultNow dates the dataset when -now is not given. A fixed instant, not
// time.Now(), so two runs write byte-identical JSON.
var defaultNow = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

type options struct {
	Assets  int
	Games   int
	Seed    uint64
	History int
	Dir     string
	Now     time.Time
	// TagTail adds that many rare tags, each on a few assets, so the tag
	// vocabulary runs past the 200 the sidebar facet keeps. Zero adds none and
	// leaves the dataset exactly as it was.
	TagTail int
	// Legacy writes the dataset of the live site before its first games phase:
	// assets only, an index with no Kind or Genre field, and history and stats
	// that know nothing of games. Games is forced to zero.
	Legacy bool
	// More is how many listings each of the six more categories gets; zero adds
	// none. Details gives about a third of every kind the page details. Both
	// draw from their own random stream, so with them off the dataset is
	// exactly what it was.
	More    int
	Details bool
}

// run writes the whole dataset in the order a crawl publishes one: the index,
// then rates, then assets.json last, so a webserver watching assets.json never
// sees a list without its index.
func run(o options) error {
	if o.Assets < 0 || o.Games < 0 || o.History < 0 {
		return errors.New("n, games and history must not be negative")
	}
	if o.Now.IsZero() {
		o.Now = defaultNow
	}
	if err := storage.EnsureWritable(); err != nil {
		return err
	}
	unlock, err := storage.LockPublish("fixture", 0)
	if err != nil {
		return err
	}
	defer unlock()

	if o.Legacy {
		o.Games = 0
	}
	all := generate(o)
	rates := money.Fallback()

	if o.Legacy {
		for i := range all {
			all[i].Kind = ""
		}
		if err := buildLegacyIndex(all, rates); err != nil {
			return fmt.Errorf("legacy index: %w", err)
		}
	} else if _, err := storage.BuildIndex(all, rates); err != nil {
		return fmt.Errorf("storage.BuildIndex: %w", err)
	}
	if err := storage.PublishIndex(); err != nil {
		return fmt.Errorf("storage.PublishIndex: %w", err)
	}
	if err := storage.PutRates(rates); err != nil {
		return err
	}
	if err := storage.PutAssets(all); err != nil {
		return err
	}
	if err := storage.PutFirstSeen(firstSeenOf(all)); err != nil {
		return err
	}
	if err := storage.PutTags(tagsOf(all, o.Now)); err != nil {
		return err
	}
	stats := statsOf(o)
	if err := storage.PutStats(stats); err != nil {
		return err
	}
	if err := writeHistory(o, stats); err != nil {
		return err
	}
	return storage.PutTraffic(trafficOf(o))
}

// generate returns the dataset: assets first, then games, each led by its
// worst cases at the most popular ranks so they land on the first page of the
// default ordering.
func generate(o options) []models.Asset {
	rng := rand.New(rand.NewPCG(o.Seed, o.Seed^0x9e3779b97f4a7c15))
	g := &generator{rng: rng, now: o.Now, used: map[string]int{}, cap: tagCap(o.Games)}

	out := make([]models.Asset, 0, o.Assets+o.Games)
	out = append(out, g.catalog(o.Assets, models.KindAssets, assetWorstCases(), 100_000, 0)...)
	out = append(out, g.catalog(o.Games, models.KindGames, gameWorstCases(), 5_000_000, 200)...)
	addTagTail(out[:min(o.Assets, len(out))], o.TagTail)
	out = addMore(out, o)
	addDetails(out, o)
	return out
}

type generator struct {
	rng *rand.Rand
	now time.Time
	// used counts the games each game tag has been given, and cap is how many
	// one may be given (see tagCap).
	used map[string]int
	cap  int
}

func (g *generator) pick(list []string) string { return list[g.rng.IntN(len(list))] }

// catalog builds n entries of one kind. rankBase offsets InvPopularity the
// way the crawl does for games, so a game never ties with an asset's rank.
func (g *generator) catalog(n int, kind string, worst []models.Asset, idBase, rankBase int64) []models.Asset {
	out := make([]models.Asset, 0, n)
	for i := 0; i < n; i++ {
		var a models.Asset
		if i < len(worst) {
			a = worst[i]
		} else {
			a = g.ordinary(kind)
		}
		a.GameId = fmt.Sprintf("%d", idBase+int64(i))
		a.Kind = kind
		a.InvPopularity = rankBase + int64(i)/36 + 1
		if a.Link == "" {
			a.Link = fmt.Sprintf("https://%s.itch.io/%s", slugOf(a.Author), slugOf(a.Title))
		}
		if kind == models.KindAssets {
			a.InvRecency = g.recencyRank(i)
			a.FirstSeen = g.firstSeen(i, len(worst))
		}
		out = append(out, a)
	}
	return out
}

// recencyRank gives a third of the assets a rank in the newest root view,
// which is how little of the catalog that view reaches; the rest stay zero.
func (g *generator) recencyRank(i int) int64 {
	if g.rng.IntN(3) != 0 {
		return 0
	}
	return int64(g.rng.IntN(200)) + 1
}

// firstSeen stamps 40% of the ordinary assets as arrivals in the last 60
// days, a few of them in the last day, and leaves the rest as old stock with
// no stamp - the shape /new is meant to filter. Worst cases are old stock.
func (g *generator) firstSeen(i, worst int) time.Time {
	if i < worst || g.rng.IntN(100) >= 40 {
		return time.Time{}
	}
	age := time.Duration(g.rng.IntN(60*24*60)) * time.Minute
	if g.rng.IntN(20) == 0 {
		age = time.Duration(g.rng.IntN(24*60)) * time.Minute
	}
	return g.now.Add(-age).Truncate(time.Second)
}

func (g *generator) ordinary(kind string) models.Asset {
	games := kind == models.KindGames
	subject := g.pick(assetSubjects)
	if games {
		subject = g.pick(gameSubjects)
	}
	title := fmt.Sprintf("%s %s %s", g.pick(adjectives), subject, g.pick(titleTails))
	a := models.Asset{
		Title:       title,
		Author:      g.pick(firstNames) + " " + g.pick(lastNames),
		Description: g.description(),
		ThumbUrl:    g.thumb(),
		Tags:        g.tags(games),
	}
	if g.rng.IntN(6) == 0 {
		a.Author = g.pick(firstNames) + g.pick(studioTails)
	}
	if games && g.rng.IntN(100) < 88 {
		a.Genre = g.pick(genres)
	}
	g.price(&a)
	return a
}

func (g *generator) description() string {
	if g.rng.IntN(12) == 0 {
		return ""
	}
	words := 6 + g.rng.IntN(16)
	parts := make([]string, words)
	for i := range parts {
		parts[i] = g.pick(descriptionWords)
	}
	s := strings.Join(parts, " ")
	return strings.ToUpper(s[:1]) + s[1:] + "."
}

// thumb is a mix: about a quarter are inline data: URIs, which the CSP allows
// and which load with no network; most are real-shaped img.itch.zone URLs,
// which the CSP also allows and which fail to load here, so the placeholder
// state gets exercised; the rest carry none.
func (g *generator) thumb() string {
	switch r := g.rng.IntN(100); {
	case r < 25:
		return dataThumb(g.pick(thumbColors))
	case r < 80:
		return itchThumb(g.rng.IntN(9_000_000) + 100_000)
	default:
		return ""
	}
}

func itchThumb(id int) string {
	return fmt.Sprintf("https://img.itch.zone/aW1nLzEyMzQ1Ng==/315x250%%23c/%06x.png", id)
}

func dataThumb(color string) string {
	return "data:image/svg+xml," + strings.NewReplacer("#", "%23", "<", "%3C", ">", "%3E", "\"", "'", " ", "%20").
		Replace(fmt.Sprintf("<svg xmlns='http://www.w3.org/2000/svg' viewBox='0 0 315 250'><rect width='315' height='250' fill='%s'/></svg>", color))
}

func (g *generator) tags(games bool) []string {
	if games {
		return g.gameTagSet()
	}
	pool := assetTagPool
	switch r := g.rng.IntN(100); {
	case r < 4:
		return nil
	case r < 8:
		return g.tagSet(pool, 14+g.rng.IntN(10))
	default:
		return g.tagSet(pool, 1+g.rng.IntN(9))
	}
}

func (g *generator) tagSet(pool []string, n int) []string {
	if n > len(pool) {
		n = len(pool)
	}
	seen := make(map[string]bool, n)
	for len(seen) < n {
		seen[pool[g.rng.IntN(len(pool))]] = true
	}
	out := make([]string, 0, n)
	for t := range seen {
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}

// price leaves 45% free (a tenth of those pay-what-you-want with a zero
// minimum, which itch.io counts as free) and prices the rest in whichever
// currency the draw lands on.
func (g *generator) price(a *models.Asset) {
	if g.rng.IntN(100) < 45 {
		a.PayWhatYouWant = g.rng.IntN(10) == 0
		return
	}
	p := currencyPrices[g.rng.IntN(len(currencyPrices))]
	a.Price = p.format(1+g.rng.IntN(60), g.rng.IntN(100))
	a.PayWhatYouWant = g.rng.IntN(15) == 0
}

// firstSeenOf is the map firstseen.json holds: every asset, games excluded,
// with the stamps the generator gave them.
func firstSeenOf(all []models.Asset) storage.FirstSeenMap {
	m := make(storage.FirstSeenMap)
	for _, a := range all {
		if !a.IsAsset() {
			continue
		}
		m[a.GameId] = storage.FirstSeenRecord{FirstSeen: a.FirstSeen}
	}
	return m
}

// tagsOf derives the tag universe the dataservice would have cached: each tag
// with how many entries carry it, per catalog. As in the real file, a game tag's
// count is itch.io's own total for it, not how many games the fixture holds.
func tagsOf(all []models.Asset, now time.Time) []models.Tag {
	counts := map[string]map[string]int64{models.KindAssets: {}, models.KindGames: {}}
	for _, a := range all {
		if a.IsMore() {
			continue
		}
		for _, t := range a.Tags {
			counts[a.KindOrAsset()][t]++
		}
	}
	for slug, total := range gameTagTotals() {
		if _, ok := counts[models.KindGames][slug]; ok {
			counts[models.KindGames][slug] = total
		}
	}
	var out []models.Tag
	for _, kind := range []string{models.KindAssets, models.KindGames} {
		var slugs []string
		for s := range counts[kind] {
			slugs = append(slugs, s)
		}
		sort.Strings(slugs)
		for _, s := range slugs {
			out = append(out, models.Tag{Slug: s, Count: counts[kind][s], Catalog: kind, Updated: now})
		}
	}
	return out
}

// statsOf states asset coverage near the real site's (about 89%) and the
// games as a plain count, as the dataservice records them.
func statsOf(o options) models.Stats {
	if o.Legacy {
		return models.Stats{Indexed: int64(o.Assets), Catalog: int64(float64(o.Assets) / 0.89)}
	}
	return models.Stats{
		Indexed:      int64(o.Assets),
		Catalog:      int64(float64(o.Assets) / 0.89),
		GamesIndexed: int64(o.Games),
		GamesCatalog: 1_900_000,
	}
}

// writeHistory replaces history.json with o.History weekly records ending a
// day before o.Now. It removes the old file first: PutHistory appends, so a
// second run would otherwise double the history and break determinism.
func writeHistory(o options, stats models.Stats) error {
	path := filepath.Join(storage.Dir(), storage.HistoryFileName)
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	rng := rand.New(rand.NewPCG(o.Seed, 0x68697374))
	firstWithGames := o.History - 3
	if o.Legacy {
		firstWithGames = o.History
	}
	for i := 0; i < o.History; i++ {
		frac := 0.9 + 0.1*float64(i+1)/float64(max(o.History, 1))
		rec := models.CrawlRecord{
			When:            o.Now.Add(-24*time.Hour - time.Duration(o.History-1-i)*7*24*time.Hour),
			DurationSeconds: 19_000 + int64(rng.IntN(5_000)),
			Indexed:         int64(float64(stats.Indexed) * frac),
			Catalog:         stats.Catalog,
			NewAssets:       int64(20 + rng.IntN(60)),
			RemovedAssets:   int64(rng.IntN(15)),
			Pages:           int64(2_800 + rng.IntN(500)),
			SlicesDone:      int64(400 + rng.IntN(60)),
			SlicesPlanned:   520,
			Refusals:        int64(rng.IntN(30)),
			Tags:            int64(800 + rng.IntN(100)),
			Resumed:         rng.IntN(8) == 0,
		}
		rec.FreeAssets = int64(float64(rec.Indexed) * 0.47)
		if i >= firstWithGames {
			rec.GamesIndexed = int64(float64(stats.GamesIndexed) * frac)
			rec.GamesCatalog = stats.GamesCatalog
			rec.GamesPages = 5_000
			rec.GamesStatus = models.GamesStatusFresh
		}
		if i == o.History-2 && o.History >= 4 && !o.Legacy {
			rec.GamesStatus = models.GamesStatusKept
		}
		if err := storage.PutHistory(rec); err != nil {
			return err
		}
	}
	return nil
}

// trafficOf fills the public counters and the 90-day activity ring so /stats
// has a populated grid: busier on weekdays, with a few quiet days.
func trafficOf(o options) models.Traffic {
	rng := rand.New(rand.NewPCG(o.Seed, 0x74726166))
	t := models.Traffic{
		FirstSeen: o.Now.Add(-120 * 24 * time.Hour).Truncate(24 * time.Hour),
		Total:     184_220, Index: 61_004, Results: 90_410, About: 2_113, Stats: 1_877,
		Static: 400_000, New: 3_100, Feed: 900, Tag: 12_050, Saved: 700, Other: 150, Searches: 74_300,
	}
	today := o.Now.Unix() / 86400
	for d := int64(0); d < models.DaysKept; d++ {
		day := today - d
		searches := uint64(200 + rng.IntN(900))
		if (day+4)%7 >= 5 {
			searches /= 3
		}
		if rng.IntN(15) == 0 {
			searches = 0
		}
		t.Days[day%models.DaysKept] = models.DayBucket{EpochDay: day, Searches: searches}
	}
	return t
}

func slugOf(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case b.Len() > 0 && !strings.HasSuffix(b.String(), "-"):
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "untitled"
	}
	if len(out) > 40 {
		out = out[:40]
	}
	return out
}

// addTagTail gives each of n rare tags to up to three assets, spread by a fixed
// stride rather than the generator's random numbers, so adding a tail never
// changes anything else the seed produces. The names read like real tags
// ("Mossy ruins 007") so the tag list looks as it would with a long tail.
func addTagTail(assets []models.Asset, n int) {
	if len(assets) == 0 {
		return
	}
	for i := 0; i < n; i++ {
		slug := fmt.Sprintf("%s-%03d", tailWords[i%len(tailWords)], i)
		for k := 0; k < 1+i%3; k++ {
			at := (i*37 + k*101) % len(assets)
			if !slices.Contains(assets[at].Tags, slug) {
				assets[at].Tags = append(assets[at].Tags, slug)
			}
		}
	}
}

var tailWords = []string{"mossy-ruins", "neon-alley", "tiny-bridge", "ember-forge", "paper-cutout", "salt-marsh", "copper-pipe", "glass-tower", "dust-storm", "lantern-light"}
