package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestLightSettingsDefaultOff(t *testing.T) {
	cfg := loadCrawlConfig()

	assert.False(t, cfg.lightCrawl, "scheduled crawls are full crawls unless LIGHT_CRAWL is set")
	assert.False(t, cfg.lightRemove, "a light run removes nothing until LIGHT_CRAWL_REMOVE is set")
	assert.Equal(t, 8, cfg.lightWeeks)

	for _, bad := range []string{"0", "-1", "53", "x", "1.5", ""} {
		t.Run("weeks "+bad, func(t *testing.T) {
			t.Setenv("LIGHT_CRAWL_WEEKS", bad)
			assert.Equal(t, 8, loadCrawlConfig().lightWeeks)
		})
	}
	for _, good := range []struct {
		in   string
		want int
	}{{"1", 1}, {"4", 4}, {"12", 12}, {"52", 52}} {
		t.Run("weeks "+good.in, func(t *testing.T) {
			t.Setenv("LIGHT_CRAWL_WEEKS", good.in)
			assert.Equal(t, good.want, loadCrawlConfig().lightWeeks)
		})
	}
}

func TestLightSettingsCanBeTurnedOn(t *testing.T) {
	t.Setenv("LIGHT_CRAWL", "true")
	t.Setenv("LIGHT_CRAWL_REMOVE", "true")

	cfg := loadCrawlConfig()

	assert.True(t, cfg.lightCrawl)
	assert.True(t, cfg.lightRemove)
}

func TestLightSettingsIgnoreJunk(t *testing.T) {
	t.Setenv("LIGHT_CRAWL", "maybe")
	t.Setenv("LIGHT_CRAWL_REMOVE", "yes please")

	cfg := loadCrawlConfig()

	assert.False(t, cfg.lightCrawl)
	assert.False(t, cfg.lightRemove)
}
