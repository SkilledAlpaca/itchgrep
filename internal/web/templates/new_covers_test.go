package templates

import (
	"strings"
	"testing"
	"time"

	"itchgrep/pkg/models"
	"itchgrep/pkg/money"

	"github.com/stretchr/testify/assert"
)

func arrival(id string, day int) models.Asset {
	return models.Asset{
		GameId:    id,
		Title:     "Pack " + id,
		Link:      "https://a.itch.io/" + id,
		ThumbUrl:  "https://img.itch.zone/" + id + ".png",
		FirstSeen: time.Date(2026, 12, day, 9, 0, 0, 0, time.UTC),
	}
}

func coverTags(html string) []string {
	var out []string
	for _, part := range strings.Split(html, "<img ")[1:] {
		tag, _, _ := strings.Cut(part, ">")
		if strings.Contains(tag, "img.itch.zone") {
			out = append(out, tag)
		}
	}
	return out
}

func TestNewPageLoadsItsFirstTwoCoversAtOnce(t *testing.T) {
	// The second cover is in a later group than the first.
	assets := []models.Asset{arrival("1", 30), arrival("2", 29), arrival("3", 29), arrival("4", 28)}
	html := render(t, ArrivalsPage(assets, money.Fallback(), NewExplicit{}, false))

	imgs := coverTags(html)
	if assert.Len(t, imgs, 4) {
		assert.NotContains(t, imgs[0], `loading="lazy"`)
		assert.NotContains(t, imgs[1], `loading="lazy"`)
		assert.Contains(t, imgs[2], `loading="lazy"`)
		assert.Contains(t, imgs[3], `loading="lazy"`)
	}
}

func TestNewPagePreconnectsToTheImageHostOnlyWithCovers(t *testing.T) {
	const preconnect = `<link rel="preconnect" href="https://img.itch.zone">`
	with := render(t, Layout("New — itchgrep", Shell{Covers: true}, ArrivalsPage(nil, money.Fallback(), NewExplicit{}, false)))
	assert.Contains(t, with, preconnect)
	without := render(t, Layout("About — itchgrep", Shell{}, About(Freshness{}, Coverage{})))
	assert.NotContains(t, without, preconnect)
	search := render(t, Layout("T", Shell{Search: true}, About(Freshness{}, Coverage{})))
	assert.Contains(t, search, preconnect)
}
