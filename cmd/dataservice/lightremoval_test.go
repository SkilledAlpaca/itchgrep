package main

import (
	"bytes"
	"context"
	"fmt"
	"testing"
	"time"

	"itchgrep/internal/fetcher"
	"itchgrep/internal/logging"
	"itchgrep/internal/storage"
	"itchgrep/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func linkedAsset(id string, firstSeen time.Time) models.Asset {
	return models.Asset{GameId: id, Title: "Pack " + id, Link: "https://a" + id + ".itch.io/p", FirstSeen: firstSeen}
}

func statesFrom(m map[string]storage.LinkState) func([]string) ([]storage.LinkState, error) {
	return func(links []string) ([]storage.LinkState, error) {
		out := make([]storage.LinkState, len(links))
		for i, l := range links {
			out[i] = m[l]
		}
		return out, nil
	}
}

func TestSightedAssetsAreNeverCandidates(t *testing.T) {
	prev := []models.Asset{linkedAsset("1", time.Time{}), linkedAsset("2", time.Time{})}
	sighted := map[string]struct{}{"1": {}, "2": {}}
	states := statesFrom(map[string]storage.LinkState{prev[0].Link: storage.LinkDropped, prev[1].Link: storage.LinkNever})

	got, err := removalCandidates(prev, sighted, states, 0, 1, time.Now())

	require.NoError(t, err)
	assert.Empty(t, got, "an asset the run saw is there, whatever the sitemap says")
}

func TestOnlyUnsightedPublishedAssetsWithLinksAreCandidates(t *testing.T) {
	game := linkedAsset("3", time.Time{})
	game.Kind = models.KindGames
	noLink := linkedAsset("4", time.Time{})
	noLink.Link = ""
	listed := linkedAsset("5", time.Time{})
	dropped := linkedAsset("6", time.Time{})
	prev := []models.Asset{game, noLink, listed, dropped}
	states := statesFrom(map[string]storage.LinkState{
		game.Link: storage.LinkDropped, listed.Link: storage.LinkListed, dropped.Link: storage.LinkDropped,
	})

	got, err := removalCandidates(prev, nil, states, 0, 8, time.Now())

	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "6", got[0].id)
	assert.True(t, got[0].dropped, "a game, an asset with no link and one the sitemap still lists are left alone")
}

func TestNeverListedAssetsAreCheckedOnceACycle(t *testing.T) {
	const parts = 8
	now := time.Now()
	old := now.Add(-9 * 7 * 24 * time.Hour)
	var prev []models.Asset
	states := map[string]storage.LinkState{}
	for i := 100; i < 400; i++ {
		a := linkedAsset(fmt.Sprint(i), old)
		prev = append(prev, a)
		states[a.Link] = storage.LinkNever
	}
	young := linkedAsset("9000", now.Add(-24*time.Hour))
	for fetcher.LightPart(young.GameId, parts) != 3 {
		young.GameId += "1"
	}
	young.Link = "https://young.itch.io/p"
	prev = append(prev, young)
	states[young.Link] = storage.LinkNever

	seen := map[string]int{}
	for part := 0; part < parts; part++ {
		got, err := removalCandidates(prev, nil, statesFrom(states), part, parts, now)
		require.NoError(t, err)
		for _, c := range got {
			seen[c.id]++
			assert.Equal(t, part, fetcher.LightPart(c.id, parts), "an asset is asked about in its own part only")
			assert.False(t, c.dropped)
		}
	}

	assert.Len(t, seen, 300, "every old never-listed asset is asked about in some part of the rotation")
	for id, n := range seen {
		assert.Equal(t, 1, n, id)
	}
	assert.NotContains(t, seen, young.GameId, "an asset first seen within the rotation is not asked about yet")
}

func TestNeverListedAssetWithNoFirstSeenIsChecked(t *testing.T) {
	a := linkedAsset("55", time.Time{})
	part := fetcher.LightPart(a.GameId, 4)

	got, err := removalCandidates([]models.Asset{a}, nil, statesFrom(map[string]storage.LinkState{a.Link: storage.LinkNever}), part, 4, time.Now())

	require.NoError(t, err)
	assert.Len(t, got, 1)
}

// knownAnswer is what the known page says when all is well: its own id, and the
// category game-assets from a Category row.
var knownAnswer = fetcher.Listing{ID: "1", Category: "game-assets", CategoryFound: true}

func fakeListings(answers map[string]func() (fetcher.Listing, fetcher.ListingOutcome)) (removalEnv, *[]string) {
	var asked []string
	return removalEnv{
		knownLink: "https://known.itch.io/p",
		knownID:   "1",
		fetch: func(_ context.Context, link string) (fetcher.Listing, fetcher.ListingOutcome) {
			asked = append(asked, link)
			if link == "https://known.itch.io/p" {
				if f, ok := answers[link]; ok {
					return f()
				}
				return knownAnswer, fetcher.ListingOK
			}
			return answers[link]()
		},
	}, &asked
}

func answer(l fetcher.Listing, o fetcher.ListingOutcome) func() (fetcher.Listing, fetcher.ListingOutcome) {
	return func() (fetcher.Listing, fetcher.ListingOutcome) { return l, o }
}

func TestConfirmRemovalsByOutcome(t *testing.T) {
	asset := fetcher.Listing{ID: "7", Category: "game-assets", CategoryFound: true}
	for _, tc := range []struct {
		name    string
		listing fetcher.Listing
		outcome fetcher.ListingOutcome
		want    removalVerdict
	}{
		{"ok, the same asset", asset, fetcher.ListingOK, verdictKeep},
		{"ok, another id", fetcher.Listing{ID: "8", Category: "game-assets", CategoryFound: true}, fetcher.ListingOK, verdictRemove},
		{"ok, another category now", fetcher.Listing{ID: "7", Category: "games", CategoryFound: true}, fetcher.ListingOK, verdictRemove},
		{"ok, no Category row: the parser's default is not an answer", fetcher.Listing{ID: "7", Category: "games"}, fetcher.ListingOK, verdictKeep},
		{"ok, a Category row whose link names nothing known", fetcher.Listing{ID: "7", Category: "other"}, fetcher.ListingOK, verdictKeep},
		{"gone", fetcher.Listing{}, fetcher.ListingGone, verdictRemove},
		{"noindex", fetcher.Listing{}, fetcher.ListingNoIndex, verdictRemove},
		{"restricted", fetcher.Listing{}, fetcher.ListingRestricted, verdictKeep},
		{"nopanel", fetcher.Listing{}, fetcher.ListingNoPanel, verdictKeep},
		{"refused", fetcher.Listing{}, fetcher.ListingRefused, verdictKeep},
		{"unavailable", fetcher.Listing{}, fetcher.ListingUnavailable, verdictKeep},
		{"failed", fetcher.Listing{}, fetcher.ListingFailed, verdictKeep},
		{"rejected", fetcher.Listing{}, fetcher.ListingRejected, verdictKeep},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cand := removalCandidate{id: "7", link: "https://a7.itch.io/p"}
			env, _ := fakeListings(map[string]func() (fetcher.Listing, fetcher.ListingOutcome){cand.link: answer(tc.listing, tc.outcome)})

			noms, read, err := confirmRemovals(context.Background(), env, []removalCandidate{cand})

			require.NoError(t, err)
			assert.Equal(t, 3, read, "the known page before, the candidate, and the known page after")
			if tc.want == verdictKeep {
				assert.Empty(t, noms)
				return
			}
			require.Len(t, noms, 1)
			assert.Equal(t, tc.want, noms[0].verdict)
			assert.Equal(t, "7", noms[0].id)
		})
	}
}

func TestConfirmRemovalsAbortedChecksNothing(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cand := removalCandidate{id: "7", link: "https://a7.itch.io/p"}
	env, _ := fakeListings(map[string]func() (fetcher.Listing, fetcher.ListingOutcome){cand.link: func() (fetcher.Listing, fetcher.ListingOutcome) {
		cancel()
		return fetcher.Listing{}, fetcher.ListingAborted
	}})

	noms, _, err := confirmRemovals(ctx, env, []removalCandidate{cand, {id: "8", link: "https://a8.itch.io/p"}})

	assert.Error(t, err)
	assert.Empty(t, noms)
}

func TestConfirmRemovalsStopsOnRefusals(t *testing.T) {
	answers := map[string]func() (fetcher.Listing, fetcher.ListingOutcome){}
	var cands []removalCandidate
	for i := 0; i < 12; i++ {
		c := removalCandidate{id: fmt.Sprint(i), link: fmt.Sprintf("https://a%d.itch.io/p", i)}
		cands = append(cands, c)
		switch {
		case i == 0:
			answers[c.link] = answer(fetcher.Listing{}, fetcher.ListingGone)
		case i < 6:
			answers[c.link] = answer(fetcher.Listing{}, fetcher.ListingRefused)
		default:
			answers[c.link] = answer(fetcher.Listing{}, fetcher.ListingGone)
		}
	}
	env, asked := fakeListings(answers)

	noms, _, err := confirmRemovals(context.Background(), env, cands)

	require.Error(t, err)
	assert.Empty(t, noms, "after five refusals in a row the earlier answers are not trusted either")
	assert.Len(t, *asked, 1+6, "the known page, the first candidate and the five refusals; no more")
}

func TestConfirmRemovalsAnAnswerBreaksTheStreak(t *testing.T) {
	answers := map[string]func() (fetcher.Listing, fetcher.ListingOutcome){}
	var cands []removalCandidate
	for i := 0; i < 12; i++ {
		c := removalCandidate{id: fmt.Sprint(i), link: fmt.Sprintf("https://a%d.itch.io/p", i)}
		cands = append(cands, c)
		if i%5 == 4 {
			answers[c.link] = answer(fetcher.Listing{ID: c.id, Category: "game-assets", CategoryFound: true}, fetcher.ListingOK)
		} else {
			answers[c.link] = answer(fetcher.Listing{}, fetcher.ListingUnavailable)
		}
	}
	env, _ := fakeListings(answers)

	_, _, err := confirmRemovals(context.Background(), env, cands)

	assert.NoError(t, err, "four in a row and then a good answer is not a turned-away site")
}

func TestConfirmRemovalsNeedsTheKnownPageAfterToo(t *testing.T) {
	cand := removalCandidate{id: "7", link: "https://a7.itch.io/p"}
	reads := 0
	env := removalEnv{knownLink: "https://known.itch.io/p", knownID: "1"}
	env.fetch = func(_ context.Context, link string) (fetcher.Listing, fetcher.ListingOutcome) {
		if link == env.knownLink {
			reads++
			if reads == 2 {
				return fetcher.Listing{}, fetcher.ListingRefused
			}
			return knownAnswer, fetcher.ListingOK
		}
		return fetcher.Listing{}, fetcher.ListingGone
	}

	noms, _, err := confirmRemovals(context.Background(), env, []removalCandidate{cand})

	assert.Error(t, err)
	assert.Empty(t, noms, "a site that began refusing midway taught the run nothing")
}

func TestConfirmRemovalsNeedsTheKnownPageToReadAsAnAsset(t *testing.T) {
	cand := removalCandidate{id: "7", link: "https://a7.itch.io/p"}
	for _, tc := range []struct {
		name  string
		known fetcher.Listing
	}{
		{"another id", fetcher.Listing{ID: "2", Category: "game-assets", CategoryFound: true}},
		{"no Category row", fetcher.Listing{ID: "1", Category: "games"}},
		{"a Category row whose link changed", fetcher.Listing{ID: "1", Category: "other"}},
		{"another category", fetcher.Listing{ID: "1", Category: "games", CategoryFound: true}},
	} {
		for _, moment := range []string{"before", "after"} {
			t.Run(tc.name+", "+moment, func(t *testing.T) {
				reads := 0
				env := removalEnv{knownLink: "https://known.itch.io/p", knownID: "1"}
				env.fetch = func(_ context.Context, link string) (fetcher.Listing, fetcher.ListingOutcome) {
					if link != env.knownLink {
						return fetcher.Listing{}, fetcher.ListingGone
					}
					reads++
					if (moment == "before") == (reads == 1) {
						return tc.known, fetcher.ListingOK
					}
					return knownAnswer, fetcher.ListingOK
				}

				noms, _, err := confirmRemovals(context.Background(), env, []removalCandidate{cand})

				assert.Error(t, err)
				assert.Empty(t, noms, "a page that reads differently shows the markup changed, so nothing is removed")
			})
		}
	}
}

func TestRemovalCandidatesAreCappedDroppedFirst(t *testing.T) {
	var prev []models.Asset
	states := map[string]storage.LinkState{}
	for i := 0; i < maxRemovalReads+50; i++ {
		a := linkedAsset(fmt.Sprint(100000+i), time.Time{})
		prev = append(prev, a)
		states[a.Link] = storage.LinkDropped
	}
	never := linkedAsset("77", time.Time{})
	prev = append([]models.Asset{never}, prev...)
	states[never.Link] = storage.LinkNever

	got, err := removalCandidates(prev, nil, statesFrom(states), fetcher.LightPart("77", 1), 1, time.Now())

	require.NoError(t, err)
	assert.Len(t, got, maxRemovalReads)
	for _, c := range got {
		assert.True(t, c.dropped, "the never-listed asset waits behind every dropped one")
	}
}

func TestConfirmRemovalsNeedsTheKnownPage(t *testing.T) {
	cand := removalCandidate{id: "7", link: "https://a7.itch.io/p"}
	gone := map[string]func() (fetcher.Listing, fetcher.ListingOutcome){cand.link: answer(fetcher.Listing{}, fetcher.ListingGone)}

	t.Run("the known page does not answer ok", func(t *testing.T) {
		env, asked := fakeListings(gone)
		for _, o := range []fetcher.ListingOutcome{fetcher.ListingGone, fetcher.ListingRefused, fetcher.ListingNoPanel, fetcher.ListingFailed} {
			gone["https://known.itch.io/p"] = answer(fetcher.Listing{}, o)

			noms, _, err := confirmRemovals(context.Background(), env, []removalCandidate{cand})

			assert.Error(t, err)
			assert.Empty(t, noms, "a site that does not serve a page it served before says nothing about this one")
		}
		assert.NotContains(t, *asked, cand.link, "and the candidates are not read")
	})
	t.Run("there is no known page", func(t *testing.T) {
		env, _ := fakeListings(gone)
		env.knownLink = ""

		noms, _, err := confirmRemovals(context.Background(), env, []removalCandidate{cand})

		assert.Error(t, err)
		assert.Empty(t, noms)
	})
	t.Run("no candidates need no known page", func(t *testing.T) {
		env, asked := fakeListings(gone)
		env.knownLink = ""

		noms, read, err := confirmRemovals(context.Background(), env, nil)

		assert.NoError(t, err)
		assert.Empty(t, noms)
		assert.Zero(t, read)
		assert.Empty(t, *asked)
	})
}

func TestLogNominationsSaysWhatItWouldHaveDone(t *testing.T) {
	var buf bytes.Buffer
	t.Cleanup(logging.SetOutput(&buf))

	logNominations([]removalNomination{
		{removalCandidate: removalCandidate{id: "7", link: "https://a7.itch.io/p", dropped: true}, verdict: verdictRemove, reason: "gone"},
		{removalCandidate: removalCandidate{id: "8", link: "https://a8.itch.io/p"}, verdict: verdictRemove, reason: "ok, now category games"},
	})

	out := buf.String()
	assert.Contains(t, out, "Light crawl: nominated 7 for removal: https://a7.itch.io/p, page answered gone")
	assert.Contains(t, out, "Light crawl: nominated 8 for removal: https://a8.itch.io/p, page answered ok, now category games")
}
