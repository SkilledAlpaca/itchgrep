// Package models holds the data shapes shared by every part of itchgrep: the
// asset itself (Asset), its smaller indexed form (IndexedAsset), and the
// small pieces of crawl bookkeeping (Stats, CrawlRecord, Tag, Traffic) that
// travel between the dataservice crawler, internal/storage, and the
// webserver. It depends on nothing else in this module, so any of those can
// import it without a cycle.
package models

import (
	"fmt"
	"itchgrep/pkg/money"
	"strings"
	"time"
)

// Asset represents one entry from an itch.io catalog - a game asset pack or
// a game (see Kind). The whole collection is serialized to one
// JSON file in the shared data directory; see internal/storage.
type Asset struct {
	GameId      string
	Title       string
	Author      string
	Description string
	Link        string
	ThumbUrl    string
	// Tags an asset was found under, sorted. itch.io's listing JSON does not
	// carry tags, so these are inferred from which tag-filtered views the asset
	// appeared in during the crawl: free information, since the crawl already
	// visits many such views and would otherwise discard everything but the
	// first sighting. Necessarily a subset of the asset's real tags - only tags
	// the crawl actually visited can appear. A game's genre is added to them
	// when the list is written, read or indexed (see WithGenreTag).
	Tags []string
	// Price as itch.io displays it, e.g. "$4.95" or "9.97€". Empty means the
	// asset costs nothing to download.
	//
	// Kept as the displayed string rather than a number because itch.io prices
	// in whichever currency the seller chose, and there is no exchange rate in
	// the listing to normalize them with. A number would therefore be either
	// wrong or unit-less; the string is at least exactly what a buyer sees.
	Price string

	// PayWhatYouWant marks an asset itch.io labels "Pay $X or more".
	//
	// Orthogonal to Price rather than a third pricing state: a pay-what-you-want
	// asset may have a zero minimum (free, but tippable) or a non-zero one
	// ($4.95 or more). Read from the price_tag's title attribute, which is the
	// only place the listing says so.
	PayWhatYouWant bool

	InvPopularity int64 // inverse popularity, derived from page number of the asset

	// InvRecency is the page an asset appeared on in the root newest view, and
	// is therefore an ordering by recency in the same way InvPopularity is one
	// by popularity: smaller is newer.
	//
	// Zero means "not seen in that view", which is most of the catalog - the
	// view stops at itch.io's 200-page ceiling, so only the newest ~7,200
	// assets can have one. Anything without a rank sorts after everything with
	// one; see RecencyRank.
	//
	// Free information: the crawl already fetches those pages as one of four
	// orderings and previously discarded their sequence.
	InvRecency int64

	// FirstSeen is when this game id first appeared in a publish, carried
	// forward publish over publish once set. Zero means unknown - either the
	// asset predates this field, or (for a genuinely new asset) the crawl has
	// not published since it arrived.
	//
	// Stamped once, at publish (cmd/dataservice), by diffing against the
	// previous publish's assets.json - never collected per-slice, so a
	// checkpoint resumed mid-crawl is unaffected and CheckpointVersion does not
	// need bumping for this field.
	FirstSeen time.Time

	// Kind says which itch.io catalog this entry came from: a game asset pack
	// (KindAssets), a game itself (KindGames), or one of the more categories
	// (MoreKinds: tools, books, comics, soundtracks, physical games, game mods;
	// ADR 0022). Empty means the entry predates the field and is an asset - every
	// entry indexed before games were crawled came from the asset catalog.
	Kind string

	// Genre is itch.io's own genre label for a game ("Visual Novel", "Action",
	// ...), read from the browse cell. Empty for assets and for games whose
	// cell carried no genre.
	Genre string

	// The details of the listing's own page (ADR 0020, 0022), published from the
	// catalog and carried through every later publish. All are omitted when empty,
	// so a listing without them is the same bytes as before, and an older build
	// ignores them. Details.go says how each is normalized.
	//
	// Score is the average rating in tenths (1 to 50) and Ratings the count of
	// ratings; the card shows them only when both are known. Platforms, Inputs,
	// Languages and Access hold the slugs of the vocabularies in details.go;
	// Session is one slug; Engines and Licenses hold cleaned names.
	Score     int      `json:",omitempty"`
	Ratings   int      `json:",omitempty"`
	Platforms []string `json:",omitempty"`
	Engines   []string `json:",omitempty"`
	Licenses  []string `json:",omitempty"`
	Session   string   `json:",omitempty"`
	Inputs    []string `json:",omitempty"`
	Languages []string `json:",omitempty"`
	Access    []string `json:",omitempty"`
	// Dated is the one date known for the listing, as a day count from
	// 1970-01-01 UTC: the page's Published date, else its Released date, else the
	// day a browse read found it. Zero when none is known. It is never a guess and
	// never later than the publish that wrote it. It is not FirstSeen, which games
	// do not keep (see ADR 0017), and nothing about /new or the recency rank reads
	// it. models.SortDated is the search option that uses it.
	Dated int `json:",omitempty"`
}

// The values Kind takes, and the values the ?kind= parameter accepts. They
// are the plural catalog names itch.io's own browse paths use, so one
// vocabulary speaks for the URL parameter, the indexed keyword, and the facet
// labels alike.
const (
	KindAssets = "assets"
	KindGames  = "games"
)

// UnrankedPopularity is where the full catalog scan's games start in the
// popularity order. Every game the browse views reach has a page-derived
// InvPopularity far below it (at most a few thousand), so a game at or above it
// was found by the scan alone and has no rank of its own. The scan adds the
// distance from a ratings count to this value's double (see the catalog merge in
// cmd/dataservice), so such games sort after every ranked listing, the most
// rated first.
const UnrankedPopularity = 1_000_000

// Unranked reports whether the entry came from the full catalog scan alone and
// has no popularity rank from the browse views.
func (a Asset) Unranked() bool { return a.InvPopularity >= UnrankedPopularity }

// KindOrAsset is Kind with the pre-games empty value normalized to assets,
// so every reader of the field can treat "" as an asset without each of them
// re-deriving the rule.
func (a Asset) KindOrAsset() string {
	if a.Kind == "" {
		return KindAssets
	}
	return a.Kind
}

// unranked is where assets with no recency rank sort: after every asset that
// has one. Larger than any reachable page number by a wide margin.
const unranked = int64(1) << 40

// RecencyRank is InvRecency with "unknown" mapped to a value that sorts last,
// so a recency ordering does not silently present unranked assets as the newest
// things in the catalog.
func (a Asset) RecencyRank() int64 {
	if a.InvRecency <= 0 {
		return unranked
	}
	return a.InvRecency
}

// FirstSeenUnix is the indexable form of FirstSeen: zero maps to zero rather
// than to time.Time{}.Unix()'s year-one sentinel, so "unknown" is one value a
// numeric range or sort can treat consistently instead of a large negative
// number that happens to mean the same thing.
func (a Asset) FirstSeenUnix() int64 {
	if a.FirstSeen.IsZero() {
		return 0
	}
	return a.FirstSeen.Unix()
}

// Free reports whether the asset can be had for nothing.
//
// itch.io's own /game-assets/free view is the reference, and it matches this
// exactly: across a sampled page of it, all 36 cells carried no price element.
// Eight of them did carry a price_tag element, but those are sale and bundle
// badges ("-35%", "In bundle") whose title reads "Pay $0 or more" - pay-what-
// you-want with a zero minimum, which itch.io counts as free. So the presence
// of a price element, not of a price tag, is what marks an asset as paid.
func (a Asset) Free() bool { return a.Price == "" }

// PriceUSD converts the displayed price into dollars with one exchange-rate
// snapshot, and reports whether it could. Free assets are 0 and priced. An
// unreadable price (a currency the snapshot does not know) is UnknownPrice and
// not priced: not zero, so that it cannot look free to a ceiling filter or a
// cheapest-first sort.
//
// The one place this conversion lives. The dataservice bakes the result into
// the search index, and the webserver's in-memory engine recomputes it at load
// time; two copies of the rule could drift apart and make the two paths
// disagree about which assets are under $5.
func (a Asset) PriceUSD(rates money.Rates) (usd float64, priced bool) {
	if a.Free() {
		return 0, true
	}
	m, ok := money.Parse(a.Price)
	if ok {
		usd, ok = rates.USD(m)
	}
	if !ok {
		return UnknownPrice, false
	}
	return usd, true
}

// Pricing is the indexable form of Free: a keyword the search index can filter
// on. A bool would do as well in bleve, but a keyword keeps the query, the URL
// parameter and the facet all speaking the same two words.
func (a Asset) Pricing() string {
	if a.Free() {
		return PricingFree
	}
	return PricingPaid
}

// The values Pricing returns, and the values the ?price= parameter accepts.
//
// Pricing itself only ever returns the first two: free and paid partition the
// catalog exactly. The two ceilings are query-side narrowings of "paid", not
// a third and fourth state an asset can be in, which is why they are listed
// here but never stored on a document.
const (
	PricingFree    = "free"
	PricingPaid    = "paid"
	PricingUnder5  = "under-5"
	PricingUnder20 = "under-20"
)

// The ceilings the two bounded price filters apply, in US dollars. Compared
// against the converted PriceUSD rather than the listed price, so a €4 asset
// is under $5 only if the exchange rate says it is.
const (
	CeilingUnder5  = 5.0
	CeilingUnder20 = 20.0
)

// The orderings the ?sort= parameter accepts.
//
// SortRecent is not a sort by publication date, because itch.io's listing
// markup carries no date to sort by. It orders by position in itch.io's own
// newest view, which is an ordering by recency without ever claiming to be a
// timestamp - and which only covers the ~7,200 assets that view reaches. The
// control is hidden entirely when the loaded dataset has no such ranks, so it
// is never offered as a promise the data cannot keep.
//
// These live here, beside the pricing vocabulary, because three packages need
// to agree on them - the query layer that applies them, the handler that parses
// them, and the templates that render the control.
const (
	SortRelevance = "relevance" // best match first; meaningless without a query
	SortPopular   = "popular"   // itch.io's own popularity ordering
	SortTitle     = "title"     // A-Z
	SortPrice     = "price"     // cheapest first, across currencies
	SortRecent    = "recent"    // itch.io's own newest ordering, as far as it reaches
)

// SortNew orders by FirstSeenUnix descending: newest arrivals first. Not one
// of the ?sort= values a URL can select - it backs the /new page alone, which
// offers exactly one ordering and no control to change it - but it lives
// beside the rest of the vocabulary because the same resolvedSort/sortOrder
// machinery in internal/cache implements it.
const SortNew = "new"

// SortGems is the hidden gems ordering (ADR 0022): listings that pass IsGem,
// best first by GemWeight. It is offered only when the dataset has enough scored
// listings (listings.DetailColumns), and a request for it against one that has
// not shows the default order.
const SortGems = "gems"

// SortSimilar orders a ?like= list by how much its listings resemble the source:
// the default while a similarity filter is on, and only then. A request for it
// without a source falls back to the ordinary default, so no address carries it
// to a page with nothing to rank by.
const SortSimilar = "similar"

func (a Asset) String() string {
	return fmt.Sprintf("GameId: %s, Title: %s, Author: %s, Description: %s, Link: %s, ThumbUrl: %s, Price: %s, InvPopularity: %d", a.GameId, a.Title, a.Author, a.Description, a.Link, a.ThumbUrl, a.Price, a.InvPopularity)
}

// Stats is what a crawl measured about its own completeness.
//
// Recorded because the number cannot be recovered afterwards: the webserver can
// count what it loaded, but only the crawl ever saw how big itch.io said the
// catalog was at the time. Without it the site could report "96,903 assets"
// and leave a visitor to assume that is all of them.
type Stats struct {
	// Indexed is how many assets (game asset packs, not games) the published
	// index holds. Assets only: games are a popularity-bounded sample of a
	// catalog some twenty times larger, so folding them in would collapse the
	// coverage percentage the site states for assets.
	Indexed int64
	// Catalog is how many assets itch.io reported having when the crawl
	// started. The denominator for Indexed.
	Catalog int64 `json:"Catalogue"`

	// GamesIndexed is how many games the published index holds: the most
	// popular ones the bounded games phase reached. Stated as a plain count,
	// never as a percentage of GamesCatalog. Zero on a dataset published
	// before games existed, which is also how the site knows to say nothing
	// about them.
	GamesIndexed int64
	// GamesCatalog is how many games itch.io reported having when the games
	// phase started. Context for GamesIndexed, not a coverage denominator.
	GamesCatalog int64
	// GamesRead is how many of GamesIndexed have had their own itch.io page
	// read for tags (ADR 0012): the share of games whose tags are the page's
	// full list rather than what tag-page crawling happened to see. Zero until
	// the game details stage has read one.
	GamesRead int64

	// CrawledAt is when the assets crawl published (UTC). Zero on stats written
	// before it was kept, and then the newest history record's time stands in
	// (storage.GetAssetsCrawled). It is separate from assets.json's modification
	// time, which every republish of the same data moves: the games publish, the
	// tag rebuild and rebuild-index. The schedule and the dates the site shows
	// ("Last index", "Updated", "Next update") follow this; Last-Modified follows
	// the file.
	CrawledAt time.Time

	// CatalogPublishedAt is when the last catalog publish (catalog-publish, the
	// full catalog import) went live, or zero when none has. It moves the dates the
	// site shows ("Last index", "Updated") when it is later than CrawledAt, and
	// nothing else: the crawl schedule and "Next update" stay on CrawledAt, so an
	// import neither postpones the next asset crawl nor makes the assets look
	// fresher than they are.
	CatalogPublishedAt time.Time `json:"catalogPublishedAt,omitempty"`
}

// CrawlRecord is what one crawl knew about itself at publish time. Recorded
// then because none of it can be reconstructed afterwards.
type CrawlRecord struct {
	When            time.Time // publish time, UTC
	DurationSeconds int64     // run start (this run, not checkpoint origin) to publish
	Indexed         int64     // assets (not games) in the published index
	Catalog         int64     `json:"Catalogue"` // itch.io's reported asset catalog size at crawl start
	NewAssets       int64     // asset ids absent from the previously published assets.json
	RemovedAssets   int64     // asset ids previously published, now gone
	FreeAssets      int64     // Price == "" count among assets; paid = Indexed - FreeAssets
	Pages           int64     // pages fetched this run
	SlicesDone      int64
	SlicesPlanned   int64
	Refusals        int64 // 429s from itch.io this run
	Tags            int64 // tag universe size used for planning
	Resumed         bool  // run picked up a checkpoint rather than starting fresh

	// The games phase runs after the assets publish and amends the record, so
	// every field below is zero on a record written before games existed.
	GamesIndexed int64  // games in the published index
	GamesCatalog int64  // itch.io's reported games catalog size at games-phase start
	GamesPages   int64  // pages the games phase fetched
	GamesStatus  string // one of the GamesStatus* values; empty on a pre-games record

	// GamesAttempts counts the times a restart ran this crawl's games phase again
	// because it was still pending. Persisted here so the limit on those retries
	// survives the restarts it counts.
	GamesAttempts int `json:",omitempty"`

	// Mode, Part and Parts describe a light update (ADR 0016). Mode is
	// CrawlModeLight for one and empty for a full crawl, and for every record
	// written before light updates existed. Part counts from zero and Parts is how
	// many parts the rotation had, so the next update reads the part after this one.
	Mode  string `json:",omitempty"`
	Part  int    `json:",omitempty"`
	Parts int    `json:",omitempty"`

	// Check is the weekly check a light update runs after its publish (ADR 0018).
	// Nil on every record of a full crawl, of an update with DAILY_NEW off, and of
	// every record written before the check existed.
	Check *WeeklyCheck `json:",omitempty"`

	// Source is RecordSourceCatalog for a record a catalog publish appended on a
	// day with no crawl record, and empty for a crawl's own record and for every
	// record written before the field existed. Such a record carries counts only:
	// its crawl figures (duration, pages, new and removed assets) are not a crawl's
	// and are not shown as one, and it does not date the crawl schedule.
	Source string `json:"source,omitempty"`
}

// RecordSourceCatalog is the Source of a history record written by a catalog
// publish.
const RecordSourceCatalog = "catalog"

// IsImport reports whether the record was written by a catalog publish and not
// by a crawl.
func (r CrawlRecord) IsImport() bool { return r.Source == RecordSourceCatalog }

// CrawlModeLight is the Mode of a record written by a light update.
const CrawlModeLight = "light"

// WeeklyCheck compares what a light update published with what it started from
// and with what the daily reads found. It is read from local data only, and a
// warning in it never undoes the publish. Counts that are zero are left out.
type WeeklyCheck struct {
	AssetsBefore, AssetsAfter, AssetsAdded, AssetsRemoved int64 `json:",omitempty"`
	GamesBefore, GamesAfter, GamesAdded, GamesRemoved     int64 `json:",omitempty"`

	// DailyFound is how many listings a daily or weekly browse read found since
	// the last check, and DailyPublished how many of them the publish holds.
	DailyFound, DailyPublished int64 `json:",omitempty"`

	// Untagged is how many published listings carry no tag, and UntaggedNew how
	// many of the published new listings (DailyPublished) do.
	Untagged, UntaggedNew int64 `json:",omitempty"`

	// SitemapGaps counts the sitemap's links that are neither published nor
	// queued, by category ("unknown" for a link nothing has read).
	SitemapGaps map[string]int64 `json:",omitempty"`

	// DailyAgeHours is how long ago the last complete daily read ended. It is
	// zero when none ever completed, which DailyNever says.
	DailyAgeHours float64 `json:",omitempty"`
	DailyNever    bool    `json:",omitempty"`

	// Warnings are the lines the check logged as warnings.
	Warnings []string `json:",omitempty"`
}

// The values CrawlRecord.GamesStatus takes.
const (
	GamesStatusOff     = "off"     // GAMES_MAX_PAGES=0: the publish holds no games
	GamesStatusFresh   = "fresh"   // the games phase finished and its games were published
	GamesStatusKept    = "kept"    // the phase collected under half of the previous games, which stayed
	GamesStatusFailed  = "failed"  // the phase errored; the previous games stayed
	GamesStatusPending = "pending" // the assets publish is live and the games phase has not finished
)

// Tag is an itch.io facet and the number of entries carrying it.
// It lives here rather than in internal/fetcher because internal/storage
// caches the discovered tag universe and must not depend on the fetcher.
type Tag struct {
	Slug  string // e.g. "pixel-art", without the "tag-" prefix
	Count int64
	// Catalog is which itch.io catalog the count refers to (models.KindAssets
	// or models.KindGames). The same slug exists in both vocabularies with
	// different counts - "action" tags assets and games independently - so a
	// cached universe must say which is which. Empty means assets, the
	// catalog tags.json held before games existed.
	Catalog string

	// Updated is when discovery measured this tag. Kept per tag, not per
	// file, because one file holds both catalogs' vocabularies: the file's
	// own modification time moves whenever either catalog is rewritten, so
	// it cannot say how old the other catalog's half is. Zero means the
	// entry predates the field, and the cache's file time stands in for it.
	Updated time.Time `json:",omitzero"`
}

// TagListing is how many loaded listings carry a tag, in all and per catalog.
// Unlike Tag it is counted from the dataset being served, so a page can state
// it as a fact about what the visitor will find there.
type TagListing struct {
	Slug   string
	Total  int64
	Assets int64
	Games  int64
}

// IndexedAsset is a smaller version of Asset, used for indexing.
//
// Three of its fields duplicate information already present in the others.
// That is deliberate: searching and filtering want the same data analyzed two
// different ways, and bleve applies one analyzer per field.
//
//   - Tags is analyzed normally, so "pixel-art" is searchable as "pixel art".
//   - TagSlugs holds the identical values as untouched keywords, so a filter can
//     ask for exactly tag-2d and not also match every asset mentioning "2d".
//   - SortTitle is the lowercased title as a single keyword, so an A-Z sort
//     orders by the whole title rather than by its first analyzed term.
type IndexedAsset struct {
	GameId        string
	Title         string
	Author        string
	AuthorKey     string // the author folded to one keyword, for exact filtering
	Description   string
	Tags          []string
	TagSlugs      []string
	Pricing       string // PricingFree or PricingPaid
	SortTitle     string
	InvPopularity int64
	RecencyRank   int64

	// Kind is the catalog keyword (KindAssets or KindGames) the ?kind= filter
	// matches on. Unlike the asset form's Kind it is never empty: documents
	// published before games were indexed are normalized to KindAssets at
	// index time.
	Kind string

	// Genre is itch.io's genre label, indexed as text so "visual novel" is a
	// search term. Empty when the source cell carried none.
	Genre string

	// FirstSeenUnix is Asset.FirstSeenUnix(), duplicated onto the document
	// because bleve can only filter and sort on what it indexed. Zero, like the
	// field it mirrors, means unknown rather than "just arrived".
	FirstSeenUnix int64

	// PriceUSD is what the asset costs in dollars, per the exchange-rate
	// snapshot in force when the index was built. It exists because "under $5"
	// and "cheapest first" both need one number that compares across the
	// dozen-odd currencies sellers price in.
	//
	// Unreadable prices are stored as UnknownPrice rather than 0, so that an
	// asset whose currency this build did not recognize sorts last and matches
	// no ceiling, instead of presenting itself as the cheapest thing on offer.
	PriceUSD float64
}

// UnknownPrice is where assets with an unparseable price sort and filter: past
// any ceiling anyone would set, and last in a cheapest-first ordering.
const UnknownPrice = 1e9

// AuthorKey folds an author's name to the form the index filters on. Exported
// because the query side has to derive the same key from a URL parameter, and
// two subtly different foldings would mean an author link that matches nothing.
func AuthorKey(author string) string {
	return strings.ToLower(strings.Join(strings.Fields(author), " "))
}

// NewIndexedAsset derives the indexable form of an asset, including the
// duplicated fields described above.
//
// priceUSD is passed in rather than computed here because it depends on an
// exchange-rate snapshot, which is a thing the crawl fetches and this package
// has no business knowing about.
func NewIndexedAsset(a Asset, priceUSD float64) IndexedAsset {
	a = a.WithGenreTag()
	return IndexedAsset{
		GameId:        a.GameId,
		Title:         a.Title,
		Author:        a.Author,
		AuthorKey:     AuthorKey(a.Author),
		Description:   a.Description,
		Tags:          a.Tags,
		TagSlugs:      a.Tags,
		Pricing:       a.Pricing(),
		SortTitle:     strings.ToLower(strings.TrimSpace(a.Title)),
		InvPopularity: a.InvPopularity,
		RecencyRank:   a.RecencyRank(),
		Kind:          a.KindOrAsset(),
		Genre:         a.Genre,
		FirstSeenUnix: a.FirstSeenUnix(),
		PriceUSD:      priceUSD,
	}
}

func (a IndexedAsset) String() string {
	return fmt.Sprintf("GameId: %s, Title: %s, Author: %s, Description: %s, Tags: %v, Pricing: %s, InvPopularity: %d", a.GameId, a.Title, a.Author, a.Description, a.Tags, a.Pricing, a.InvPopularity)
}

// DaysKept is how many UTC days the search-activity ring holds, and so how
// far back the /stats grid can look.
const DaysKept = 90

// DayBucket is one slot of a DaysKept-day ring: how many searches landed on a
// given UTC day. EpochDay (Unix seconds / 86400), not a time.Time, so a bucket
// compares with plain integer equality when deciding whether it is stale.
//
// AssetSearches and GameSearches are how many of the day's searches were limited
// to one tab, counted from the day TabsSince in Traffic names. They are part of
// Searches, not extra to it: most searches use the All tab and are only in the
// total. Both are omitted while zero, so a file written by this version reads
// the same as an older one, and an older version reading it skips the keys it
// does not know.
type DayBucket struct {
	EpochDay      int64
	Searches      uint64
	AssetSearches uint64 `json:",omitempty"`
	GameSearches  uint64 `json:",omitempty"`
}

// Traffic is the persisted form of internal/metrics.Counters: what survives a
// restart. It carries only aggregate counts - no addresses, no user agents,
// no query text - because it is read back out onto a public page.
type Traffic struct {
	// FirstSeen is when counting began, kept separate from process start so a
	// restart does not reset "counting since" on the public page.
	FirstSeen time.Time

	Total, Index, Results, About, Stats, Static uint64
	// New, Feed, Tag and Saved were added after the first release of this
	// struct - a traffic.json written before then has none of these keys, and
	// json.Unmarshal leaves them at zero rather than failing, so an old file
	// still loads; the counters it never tracked simply start counting now.
	New, Feed, Tag, Saved, Privacy, Other uint64
	Searches                              uint64

	// Days replaced an hourly ring of the same shape. A traffic.json written
	// before then carries an "Hours" key this struct no longer has, which
	// json.Unmarshal skips, and has no "Days" key, which it leaves empty - so
	// an old file still loads and the activity grid simply starts blank.
	Days [DaysKept]DayBucket

	// TabsSince is the UTC epoch day on which counting searches by tab began:
	// the first day this version ran on that data. Zero in a file written
	// before, which the webserver fills in at start-up. Omitted while zero.
	TabsSince int64 `json:",omitempty"`
}
