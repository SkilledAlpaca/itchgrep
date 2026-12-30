package cache

import (
	"os"

	"itchgrep/pkg/models"
)

// resolvePriceRange is the loaded dataset's reading of a typed price range.
func (c *Cache) resolvePriceRange(opts SearchOptions, priceBands bool) SearchOptions {
	v, done := c.view()
	defer done()
	return v.resolvePriceRange(opts, priceBands)
}

func writeFile(path, content string) error { return os.WriteFile(path, []byte(content), 0o644) }

// allAssets is the listings of a dataset that holds them in memory.
func (d *dataset) allAssets() []models.Asset { return d.src.(*memList).data }

// posOf is the position of the listing with this id, zero for an unknown id.
func (d *dataset) posOf(id string) int { p, _ := d.src.Pos(id); return p }
