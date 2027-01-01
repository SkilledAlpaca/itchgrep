package cache

import "itchgrep/pkg/models"

// ByID is the answer to a lookup of listings by id.
type ByID struct {
	// Assets are the listings found, in the order the ids were asked for.
	Assets []models.Asset
	// Missing is how many ids matched no listing: gone from the index, or never
	// in it.
	Missing int
	// ExplicitHidden is how many found listings were left out for being explicit.
	ExplicitHidden int
	// Dataset describes the dataset the answer came from.
	Dataset DatasetInfo
}

// ListingsByID finds the listings with these ids, for a page that was given a
// list of ids and nothing else. It reads the id map and the listings, not the
// search index, so it costs the same however the ids were chosen, takes no search
// slot, and keeps no record of the ids. With hideExplicit set, explicit listings
// are counted and left out.
func (c *Cache) ListingsByID(ids []string, hideExplicit bool) (ByID, error) {
	c.EnsureFresh()
	v, done := c.view()
	defer done()
	if !v.loaded() {
		return ByID{}, ErrNotReady
	}
	var out ByID
	pos := make([]int32, 0, len(ids))
	for _, id := range ids {
		p, ok := v.src.Pos(id)
		if !ok {
			out.Missing++
			continue
		}
		if hideExplicit && v.eng != nil && v.eng.isExplicit(p) {
			out.ExplicitHidden++
			continue
		}
		pos = append(pos, int32(p))
	}
	assets, err := v.src.Get(pos)
	if err != nil {
		return ByID{}, err
	}
	out.Assets = assets
	out.Dataset = v.info()
	return out, nil
}
