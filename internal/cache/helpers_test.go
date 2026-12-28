package cache

import "os"

// resolvePriceRange is the loaded dataset's reading of a typed price range.
func (c *Cache) resolvePriceRange(opts SearchOptions, priceBands bool) SearchOptions {
	v, done := c.view()
	defer done()
	return v.resolvePriceRange(opts, priceBands)
}

func writeFile(path, content string) error { return os.WriteFile(path, []byte(content), 0o644) }
