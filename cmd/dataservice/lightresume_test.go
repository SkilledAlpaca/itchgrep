package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"itchgrep/internal/fetcher"
	"itchgrep/internal/storage"
	"itchgrep/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLightResumeIgnoresCatalogGrowth(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	// More than 2 percent apart: a full crawl drops such a checkpoint, because its
	// coverage arithmetic and plan were made against the old size.
	const then, now = 100_000, 110_000
	require.False(t, catalogSizeClose(then, now))

	light := newLightCrawler(crawlConfig{}, 36, then, 10, 2, 8)
	light.record(assetEntries("a", 3), nil, 0)
	light.doneSlices["root"] = struct{}{}
	light.checkpoint(true)
	grown := newLightCrawler(crawlConfig{}, 36, now, 10, 2, 8)

	grown.resume(time.Hour)

	assert.True(t, grown.resumed, "the catalog gains about an asset a minute, so a light run does not compare its size")
	assert.Len(t, grown.assets, 3)
	assert.Contains(t, grown.doneSlices, "root")

	t.Run("the full crawl still refuses the same gap", func(t *testing.T) {
		t.Setenv("DATA_DIR", t.TempDir())
		full := newCrawler(crawlConfig{}, fetcher.CatalogAssets, 36, then, 0, 10)
		full.record(assetEntries("a", 3), nil, 0)
		full.doneSlices["root"] = struct{}{}
		full.checkpoint(true)
		grownFull := newCrawler(crawlConfig{}, fetcher.CatalogAssets, 36, now, 0, 10)

		grownFull.resume(time.Hour)

		assert.False(t, grownFull.resumed)
		assert.Empty(t, grownFull.assets)
	})
}

func TestALightCheckpointIsNotAFullCrawlsAndTheReverse(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	light := newLightCrawler(crawlConfig{}, 36, 100, 10, 1, 4)
	light.record(assetEntries("l", 2), nil, 0)
	light.checkpoint(true)

	full := newCrawler(crawlConfig{}, fetcher.CatalogAssets, 36, 100, 0, 10)
	full.resume(time.Hour)
	assert.False(t, full.resumed, "a full crawl does not resume a light run's views")

	full.record(assetEntries("f", 5), nil, 0)
	full.checkpoint(true)
	again := newLightCrawler(crawlConfig{}, 36, 100, 10, 1, 4)
	again.resume(time.Hour)
	assert.True(t, again.resumed)
	assert.Len(t, again.assets, 2, "the light run still finds its own checkpoint")
}

func TestALightCheckpointOfAnotherPartIsNotResumed(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	light := newLightCrawler(crawlConfig{}, 36, 100, 10, 1, 4)
	light.record(assetEntries("l", 2), nil, 0)
	light.checkpoint(true)

	for name, c := range map[string]*crawler{
		"another part":       newLightCrawler(crawlConfig{}, 36, 100, 10, 2, 4),
		"another part count": newLightCrawler(crawlConfig{}, 36, 100, 10, 1, 8),
	} {
		c.resume(time.Hour)
		assert.False(t, c.resumed, name)
	}
	same := newLightCrawler(crawlConfig{}, 36, 100, 10, 1, 4)
	same.resume(time.Hour)
	assert.True(t, same.resumed)
}

func TestALightCrawlerKeepsItsPagesAcrossARestart(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	first := newLightCrawler(crawlConfig{}, 36, 100, 10, 0, 8)
	first.record(assetEntries("l", 2), nil, 0)
	first.pagesFetched.Store(120)
	first.checkpoint(true)

	second := newLightCrawler(crawlConfig{}, 36, 100, 10, 0, 8)
	second.resume(time.Hour)

	assert.EqualValues(t, 120, second.pagesSpent(), "the backstop counts the pages of every process of one run")
}

func TestNextLightPart(t *testing.T) {
	light := func(part, parts int) models.CrawlRecord {
		return models.CrawlRecord{Mode: models.CrawlModeLight, Part: part, Parts: parts}
	}
	full := models.CrawlRecord{}
	for _, tc := range []struct {
		name    string
		history []models.CrawlRecord
		parts   int
		want    int
	}{
		{"no record", nil, 8, 0},
		{"only full crawls", []models.CrawlRecord{full, full}, 8, 0},
		{"the part after the last", []models.CrawlRecord{light(2, 8)}, 8, 3},
		{"the last part wraps", []models.CrawlRecord{light(7, 8)}, 8, 0},
		{"a changed part count starts over", []models.CrawlRecord{light(2, 8)}, 4, 0},
		{"full crawls in between are skipped", []models.CrawlRecord{light(1, 8), full, full}, 8, 2},
		{"the newest light record counts", []models.CrawlRecord{light(1, 8), light(2, 8), full}, 8, 3},
		{"a part past the rotation starts over", []models.CrawlRecord{light(9, 8)}, 8, 0},
		{"one part is always part zero", []models.CrawlRecord{light(0, 1)}, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, nextLightPart(tc.history, tc.parts))
		})
	}
}

func TestLightRecordsDoNotChangeAFullCrawlsRecord(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	require.NoError(t, storage.PutHistory(models.CrawlRecord{When: time.Now(), Indexed: 5}))
	require.NoError(t, storage.PutHistory(models.CrawlRecord{When: time.Now(), Indexed: 6, Mode: models.CrawlModeLight, Part: 4, Parts: 8}))

	history, err := storage.GetHistory()
	require.NoError(t, err)

	require.Len(t, history, 2)
	assert.Empty(t, history[0].Mode)
	assert.Equal(t, 4, history[1].Part)
	assert.Equal(t, 5, nextLightPart(history, 8))

	raw, err := os.ReadFile(filepath.Join(storage.Dir(), storage.HistoryFileName))
	require.NoError(t, err)
	first := string(raw[:strings.Index(string(raw), "},")])
	assert.NotContains(t, first, "Mode", "a full crawl's record has no light fields, so an older build reads it unchanged")
	assert.NotContains(t, first, "Parts")
}
