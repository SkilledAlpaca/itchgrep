package cache

import (
	"errors"
	"fmt"

	"itchgrep/pkg/models"
)

// listSource is where a dataset gets its listings: their ids, which position an
// id is at, and the listings themselves for the few a page shows. Positions are
// popularity order, and everything else the cache keeps about a listing (the
// engine, the document map, the hit cache) is indexed by them.
//
// There are two. memList holds every listing in memory, as the webserver always
// did, and is what loads from assets.json. A *listings.File holds only the ids and reads
// the rest from listings.dat when a page asks, which keeps the text of two
// million listings, twice during a swap, out of memory.
type listSource interface {
	// Len is the number of listings.
	Len() int
	// Pos is the position of the listing with this id.
	Pos(id string) (int, bool)
	// ID is the id of the listing at position p.
	ID(p int) string
	// Get returns the listings at the given positions, in that order.
	Get(pos []int32) ([]models.Asset, error)
	// Range returns the listings from position start up to but not including end.
	Range(start, end int64) ([]models.Asset, error)
	// Close releases what the source holds open.
	Close() error
}

// memList is every listing in memory, sorted by popularity, with the id map that
// finds one.
type memList struct {
	data []models.Asset
	byID map[string]int
}

// newMemList indexes data, which must already be in popularity order.
func newMemList(data []models.Asset) *memList {
	byID := make(map[string]int, len(data))
	for i := range data {
		byID[data[i].GameId] = i
	}
	return &memList{data: data, byID: byID}
}

func (m *memList) Len() int                  { return len(m.data) }
func (m *memList) ID(p int) string           { return m.data[p].GameId }
func (m *memList) Close() error              { return nil }
func (m *memList) Pos(id string) (int, bool) { p, ok := m.byID[id]; return p, ok }

func (m *memList) Get(pos []int32) ([]models.Asset, error) {
	out := make([]models.Asset, 0, len(pos))
	for _, p := range pos {
		out = append(out, m.data[p])
	}
	return out, nil
}

func (m *memList) Range(start, end int64) ([]models.Asset, error) {
	if start < 0 || end < start || end > int64(len(m.data)) {
		return nil, fmt.Errorf("cache: the range %d to %d is outside the %d listings", start, end, len(m.data))
	}
	return m.data[start:end], nil
}

// errListingGone is what at returns for a listing whose record is damaged and so
// was left out. A search that starts from such a listing (?like=) answers as it
// does for an id that is not there.
var errListingGone = errors.New("cache: the listing cannot be read")

// loaded reports whether the dataset holds listings at all.
func (d *dataset) loaded() bool { return d.src != nil }

// count is the number of listings.
func (d *dataset) count() int {
	if d.src == nil {
		return 0
	}
	return d.src.Len()
}

// at is the one listing at position p.
func (d *dataset) at(p int) (models.Asset, error) {
	got, err := d.src.Get([]int32{int32(p)})
	if err != nil {
		return models.Asset{}, err
	}
	if len(got) == 0 {
		return models.Asset{}, errListingGone
	}
	return got[0], nil
}
