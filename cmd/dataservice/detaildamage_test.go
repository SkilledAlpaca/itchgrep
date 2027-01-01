package main

import (
	"context"
	"testing"

	"itchgrep/internal/storage"
	"itchgrep/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A catalog that opens but has a page that cannot be read must not stop a publish
// that can do without it: the page details come from the published list alone
// then, and nothing already published is lost. Only a publish that needs the
// catalog to say what to publish stops, and it says so.

func seedDetailedPublished(t *testing.T) {
	t.Helper()
	held := models.Asset{GameId: "5001", Title: "Held", Link: "https://x.itch.io/held", Score: 47, Ratings: 12, Platforms: []string{"linux"}}
	seedPublished(t, append(assetEntries("a", 2), held), gameEntries("old", 4))
	seedBigCatalog(t, 800)
}

func requireHeldDetails(t *testing.T) {
	t.Helper()
	all, err := storage.GetAssets()
	require.NoError(t, err)
	for _, a := range all {
		if a.GameId == "5001" {
			assert.Equal(t, 47, a.Score, "the details already published are kept")
			assert.Equal(t, []string{"linux"}, a.Platforms)
			return
		}
	}
	t.Fatal("the listing with details is no longer published")
}

func TestADamagedCatalogPageStopsNoPublishThatCanDoWithoutIt(t *testing.T) {
	ops := map[string]func(t *testing.T){
		"games publish": func(t *testing.T) {
			status, err := publishGames(gamesResult{games: gameEntries("n", 4), totalGames: 100, pages: 2})
			require.NoError(t, err)
			assert.Equal(t, models.GamesStatusFresh, status)
		},
		"crawl publish": func(t *testing.T) {
			held := models.Asset{GameId: "5001", Title: "Held", Link: "https://x.itch.io/held"}
			require.NoError(t, publishCrawl([]models.Asset{held}, nil, nil))
		},
		"index rebuild": func(t *testing.T) {
			require.NoError(t, rebuildIndexOffline())
		},
		"remove scanned": func(t *testing.T) {
			require.NoError(t, catalogPublishCommand([]string{"-remove-scanned"}, context.Background()))
		},
	}
	for name, damage := range damages {
		for opName, op := range ops {
			t.Run(name+"/"+opName, func(t *testing.T) {
				fakePhases(t, nil, nil)
				seedDetailedPublished(t)
				damage(t)
				op(t)
				requireHeldDetails(t)
				assert.Nil(t, detailCache.table, "the details table is let go when the publish ends")
			})
		}
	}
}

func TestTheCatalogErrorOutlivesTheReleaseOfTheDetailsTable(t *testing.T) {
	for name, damage := range damages {
		t.Run(name, func(t *testing.T) {
			fakePhases(t, nil, nil)
			seedDetailedPublished(t)
			damage(t)
			run, err := storage.NewSpoolRun()
			require.NoError(t, err)
			defer run.Close()
			list, err := newListWriter(run, "list")
			require.NoError(t, err)
			require.Error(t, list.catalogErr, "the damaged catalog is reported")
			f, err := list.finish()
			require.NoError(t, err)
			f.Close()
			assert.Nil(t, detailCache.table, "the table was let go")
			assert.Error(t, list.catalogErr, "the error is still the writer's to give after the release")
		})
	}
}

func TestReleasingAnEarlierRunsWriterKeepsALaterRunsTable(t *testing.T) {
	fakePhases(t, nil, nil)
	seedDetailedPublished(t)
	first, err := storage.NewSpoolRun()
	require.NoError(t, err)
	defer first.Close()
	second, err := storage.NewSpoolRun()
	require.NoError(t, err)
	defer second.Close()
	old := mustListWriter(t, first, "old")
	newer := mustListWriter(t, second, "newer")
	require.NotNil(t, detailCache.table)
	old.release()
	assert.NotNil(t, detailCache.table, "the earlier run's release leaves the newer table")
	assert.Same(t, newer.details, detailCache.table)
	newer.release()
	assert.Nil(t, detailCache.table, "the newer run's own release drops it")
}

func TestAPlainCatalogPublishStillFailsLoudlyOnADamagedCatalog(t *testing.T) {
	for name, damage := range damages {
		t.Run(name, func(t *testing.T) {
			fakePhases(t, nil, nil)
			seedDetailedPublished(t)
			before, _ := publishedKinds(t)
			damage(t)
			err := catalogPublishCommand(nil, context.Background())
			require.Error(t, err)
			assert.ErrorContains(t, err, "nothing was changed")
			after, _ := publishedKinds(t)
			assert.Equal(t, ids(before), ids(after))
			requireHeldDetails(t)
		})
	}
}
