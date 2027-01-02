package web

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"itchgrep/internal/storage"
	"itchgrep/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTheIndexAgeFollowsTheCrawlAndTheValidatorFollowsTheData(t *testing.T) {
	r, c, h := perfRouterHandler(t)
	h.crawlInterval = 7 * 24 * time.Hour
	crawled := time.Now().Add(-5 * 24 * time.Hour).UTC().Truncate(time.Second)
	require.NoError(t, storage.PutStats(models.Stats{Indexed: 3, Catalog: 4, CrawledAt: crawled}))

	// A republish (the games, a tag rebuild) writes assets.json again, later.
	republished := time.Now()
	require.NoError(t, os.Chtimes(filepath.Join(os.Getenv("DATA_DIR"), storage.DataFileName), republished, republished))
	require.NoError(t, c.RefreshDataCache())

	age := h.freshness()
	assert.True(t, age.Updated.Equal(crawled), "the page says when the assets were crawled, not when the file was last written: %s", age.Updated)
	assert.Equal(t, crawled.Add(h.crawlInterval), age.Due)

	assert.True(t, c.DataUpdatedTime().After(crawled))
	assert.False(t, h.lastModified().Before(republished.Truncate(time.Second)), "Last-Modified still follows the time the data changed")
	w := get(t, r, "/")
	assert.Equal(t, republished.UTC().Truncate(time.Second).Format(http.TimeFormat), w.Header().Get("Last-Modified"))
}

func TestTheShownDateIsTheLaterOfTheCrawlAndTheCatalogPublishAndTheScheduleStaysOnTheCrawl(t *testing.T) {
	_, c, h := perfRouterHandler(t)
	h.crawlInterval = 7 * 24 * time.Hour
	crawled := time.Now().Add(-5 * 24 * time.Hour).UTC().Truncate(time.Second)
	published := time.Now().Add(-2 * time.Hour).UTC().Truncate(time.Second)
	require.NoError(t, storage.PutStats(models.Stats{Indexed: 3, Catalog: 4, CrawledAt: crawled, CatalogPublishedAt: published}))
	touch := time.Now()
	require.NoError(t, os.Chtimes(filepath.Join(os.Getenv("DATA_DIR"), storage.DataFileName), touch, touch))
	require.NoError(t, c.RefreshDataCache())

	age := h.freshness()
	assert.True(t, age.Updated.Equal(published), "Last index and Updated show the catalog publish: %s", age.Updated)
	assert.Equal(t, crawled.Add(h.crawlInterval), age.Due, "Next update stays on the crawl")
}
