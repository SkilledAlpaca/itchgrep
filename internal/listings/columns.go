// Package listings is the webserver's compact form of the published listings:
// the few numbers the search engine needs for every listing, held in memory as
// plain columns, and the listings themselves (titles, descriptions, links and
// the rest), which a page shows 36 at a time and which stay on disk in
// listings.dat until a page asks for them.
//
// Both ways of loading a dataset - from listings.dat, and from assets.json when
// there is no usable listings.dat - make their columns with Compute, so the
// engine built from either is the same engine by construction, not by two
// pieces of code that were meant to agree.
package listings

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"

	"itchgrep/pkg/models"
	"itchgrep/pkg/money"
)

// Unranked is the Recency of a listing with no rank in the newest view.
var Unranked = models.Asset{}.RecencyRank()

// Flags are the two yes-or-no facts the engine keeps about each listing.
const (
	FlagFree  = 1 << 0 // Asset.Free()
	FlagGames = 1 << 1 // Asset.KindOrAsset() is models.KindGames
)

// The catalog of a listing in one of the six more categories is kept in the
// three bits above the two flags: the position of the category in
// models.MoreKinds, plus one (ADR 0022). Zero is a game asset or, with FlagGames,
// a game. A build from before the categories reads only the two flags above and
// takes such a listing for an asset, which is why the categories are removed
// (catalog-publish -remove-scanned) before going back to it.
const flagKindShift = 2

func moreKindBits(kind string) uint8 {
	if i := models.KindIndex(kind); i >= 2 {
		return uint8(i-1) << flagKindShift
	}
	return 0
}

// KindOfFlags is the catalog a listing's flags name.
func KindOfFlags(f uint8) string {
	if f&FlagGames != 0 {
		return models.KindGames
	}
	if v := int(f>>flagKindShift) & 7; v >= 1 && v <= len(models.MoreKinds) {
		return models.MoreKinds[v-1]
	}
	return models.KindAssets
}

// Columns is what the engine reads about every listing, one entry per listing
// in popularity order: the position of a listing is its number everywhere.
type Columns struct {
	N int

	// Pop is InvPopularity and Recency is RecencyRank (so unranked listings
	// are a large number, not zero). Only needed while the engine is built.
	Pop, Recency []int64
	// FirstSeen is Asset.FirstSeenUnix().
	FirstSeen []int64
	// USD is the price in dollars as the index holds it (Asset.PriceUSD).
	USD []float64
	// Flags holds FlagFree and FlagGames per listing.
	Flags []uint8
	// TitleGroup numbers the distinct lowercased, trimmed titles in ascending
	// order, so that listings with equal titles share a number. Ordering by
	// (TitleGroup, position) is the A to Z ordering. Only needed while the
	// engine is built.
	TitleGroup []int32

	// Author is the keyed hash (AuthorID under AuthorKey) of the folded author
	// name, zero for none. Collided is set when two different names still share
	// a hash after every key tried, which no caller should expect.
	Author    []uint64
	AuthorKey AuthorKey
	Collided  bool

	// TagSlugs is the tag vocabulary in order of first use, and listing i's tags
	// are TagList[TagOff[i]:TagOff[i+1]]: ids into TagSlugs, sorted and without
	// repeats.
	TagSlugs []string
	TagOff   []int32
	TagList  []uint32

	// Details are the columns of the page details, nil when no listing has any or
	// the details file was not usable.
	Details *DetailColumns
}

// AuthorKey is the key of the keyed hash that turns a folded author name into
// the number the engine filters on. Each listings file, and each in-memory load,
// has a key of its own, made at random when it is built.
type AuthorKey [16]byte

// authorHasher returns the function that hashes a folded name under key:
// HMAC-SHA-256 cut to 64 bits, never zero for a name (zero means no author).
// A keyed hash because an unkeyed one (the first version used FNV-1a) lets a
// person find two names that share a hash in seconds, and two such names would
// switch the file off for the whole site. With a key chosen when the file is
// built, nobody who can only see the site can find a pair, and if the builder
// itself meets one by bad luck it picks another key (see Compute). It is a
// variable so that a test can make two authors collide.
var authorHasher = func(key AuthorKey) func(name string) uint64 {
	mac := hmac.New(sha256.New, key[:])
	var sum [sha256.Size]byte
	return func(name string) uint64 {
		if name == "" {
			return 0
		}
		mac.Reset()
		mac.Write([]byte(name))
		if h := binary.LittleEndian.Uint64(mac.Sum(sum[:0])); h != 0 {
			return h
		}
		return 1
	}
}

// AuthorID is the number a folded author name has under key. It is what the
// engine looks a requested author up by.
func AuthorID(key AuthorKey, name string) uint64 { return authorHasher(key)(name) }

// newAuthorKey makes a key from the system's random source, a variable so a
// test can choose the keys.
var newAuthorKey = func() AuthorKey {
	var k AuthorKey
	if _, err := rand.Read(k[:]); err != nil {
		panic("listings: no random numbers: " + err.Error())
	}
	return k
}

// maxKeyTries is how many keys Compute tries before it gives up on finding one
// under which no two authors collide. Each try fails with a probability near
// authors squared over 2^65, which for two million authors is about one in
// ten million, so a second try is already unlikely and a third is not expected
// in the life of the project.
const maxKeyTries = 5

// Compute reads the columns off n listings that are already in popularity
// order, given by at (the listing at a position), with the exchange rates the
// index was priced with.
//
// Tag ids are given out in the order the tags are first met, which is what the
// engine always did, so a similarity list or a tie comes out the same.
func Compute(n int, at func(i int) *models.Asset, rates money.Rates) *Columns {
	b := newBuilder(n, rates, newMemoryTitles(n))
	for i := 0; i < n; i++ {
		b.add(at(i))
	}
	c, _ := b.finish()
	c.hashAuthors(at)
	return c
}

// hashAuthors fills Author for every listing under a fresh random key, and
// tries another key, up to maxKeyTries times, when two different names come out
// with the same hash.
func (c *Columns) hashAuthors(at func(i int) *models.Asset) {
	for try := 0; try < maxKeyTries; try++ {
		c.AuthorKey = newAuthorKey()
		hash := authorHasher(c.AuthorKey)
		owner := make(map[uint64]string, c.N/4)
		c.Collided = false
		for i := 0; i < c.N; i++ {
			name := models.AuthorKey(at(i).Author)
			id := hash(name)
			c.Author[i] = id
			if id == 0 {
				continue
			}
			if who, taken := owner[id]; taken && who != name {
				c.Collided = true
				break
			}
			owner[id] = name
		}
		if !c.Collided {
			return
		}
	}
}
