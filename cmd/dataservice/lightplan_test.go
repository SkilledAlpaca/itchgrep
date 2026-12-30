package main

import (
	"bytes"
	"context"
	"fmt"
	"testing"

	"itchgrep/internal/fetcher"
	"itchgrep/internal/storage"
	"itchgrep/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func lightPlanTags() []models.Tag {
	tags := []models.Tag{{Slug: "2d", Count: 40000}, {Slug: "pixel-art", Count: 20000}, {Slug: "3d", Count: 30000}}
	for _, s := range []string{"fonts", "icons", "tiles", "sfx", "ui", "ambient", "retro"} {
		tags = append(tags, models.Tag{Slug: s, Count: 900})
	}
	// A games tag with the same slug must not be planned for the assets catalog.
	return append(tags, models.Tag{Slug: "2d", Count: 900000, Catalog: models.KindGames})
}

func capturePlanOutput(t *testing.T) *bytes.Buffer {
	t.Helper()
	var out bytes.Buffer
	orig := reportOut
	reportOut = &out
	t.Cleanup(func() { reportOut = orig })
	return &out
}

func TestLightPlanCommandListsEveryPartAndSendsNothing(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	require.NoError(t, storage.PutTags(lightPlanTags()))
	out := capturePlanOutput(t)
	orig := fetchBrowsePage
	t.Cleanup(func() { fetchBrowsePage = orig })
	fetchBrowsePage = func(context.Context, fetcher.Slice, int64, int64) ([]models.Asset, fetcher.FetchOutcome, error) {
		t.Error("light-plan sent a request")
		return nil, fetcher.FetchFailed, nil
	}

	require.NoError(t, lightPlanCommand([]string{"-weeks", "4"}, context.Background()))

	text := out.String()
	assert.Contains(t, text, "10 asset tags")
	assert.Contains(t, text, "4 parts")
	for part := 1; part <= 4; part++ {
		assert.Contains(t, text, fmt.Sprintf("part %d of 4", part))
	}
	assert.NotContains(t, text, "part 5 of 4")
}

func TestLightPlanCommandCountsTheViewsOfTheRotation(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	require.NoError(t, storage.PutTags(lightPlanTags()))
	out := capturePlanOutput(t)

	require.NoError(t, lightPlanCommand([]string{"-weeks", "3"}, context.Background()))

	var assetTags []models.Tag
	for _, tag := range lightPlanTags() {
		if tag.Catalog == "" {
			assetTags = append(assetTags, tag)
		}
	}
	views := 0
	for part := 0; part < 3; part++ {
		views += len(fetcher.PlanLightSlices(assetTags, 36, part, 3, 1)) - 2 - len(assetTags)
	}
	assert.Contains(t, out.String(), fmt.Sprintf("rotation of 3 parts: %d views", views))
}

func TestLightPlanCommandRefusesBadWeeks(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	require.NoError(t, storage.PutTags(lightPlanTags()))

	assert.Error(t, lightPlanCommand([]string{"-weeks", "0"}, context.Background()))
	assert.Error(t, lightPlanCommand([]string{"-weeks", "53"}, context.Background()))
}

func TestLightPlanCommandNeedsTheTagCache(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())

	err := lightPlanCommand(nil, context.Background())

	require.Error(t, err)
	assert.Contains(t, err.Error(), "tags.json")
}
