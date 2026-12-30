package fetcher

import (
	"itchgrep/pkg/models"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// lightTags is a vocabulary with every shape the plan treats differently: tags
// under the ceiling, tags over it, and enough of both for the pairs.
func lightTags() []models.Tag {
	return []models.Tag{
		smallTag("fonts"), smallTag("icons"), smallTag("tiles"), smallTag("sfx"), smallTag("ui"),
		bigTag("2d"), bigTag("pixel-art"), bigTag("sprites"), bigTag("music"),
	}
}

// leftOutOfRotation is what PlanSlices makes that the light plan never rotates:
// the two root views, the last-30-days views and the newest re-orderings, which
// the root, newest root and newest/tag-X views cover.
func leftOutOfRotation(s Slice) bool {
	return s.IsRoot() || s.IsNewestRoot() || s.Filter == FilterRecent || (s.Sort == SortNewest && len(s.Tags) > 0)
}

func TestLightPartsCoverThePlanOnce(t *testing.T) {
	tags := lightTags()
	for _, parts := range []int{1, 3, 8} {
		fixed := map[string]bool{}
		seen := map[string]int{}
		for part := 0; part < parts; part++ {
			plan := PlanLightSlices(tags, testItemsPerPage, part, parts, 123)
			require.GreaterOrEqual(t, len(plan), 2+len(tags))
			for i, s := range plan[:2+len(tags)] {
				if part == 0 {
					fixed[s.Label()] = true
				}
				assert.True(t, fixed[s.Label()], "part %d slice %d (%s) is not one every part reads", part, i, s.Label())
			}
			for _, s := range plan[2+len(tags):] {
				seen[s.Label()]++
			}
		}
		var want []string
		for _, s := range PlanSlices(CatalogAssets, tags, testItemsPerPage) {
			if !leftOutOfRotation(s) {
				want = append(want, s.Label())
			}
		}
		assert.ElementsMatch(t, want, keys(seen), "%d parts: the union is the plan without the views the first three cover", parts)
		for label, n := range seen {
			assert.Equal(t, 1, n, "%d parts: %s is in %d parts", parts, label, n)
		}
	}
}

func keys(m map[string]int) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestLightPlanLeadsWithTheRootNewestRootAndEveryTagNewest(t *testing.T) {
	tags := lightTags()

	plan := PlanLightSlices(tags, testItemsPerPage, 2, 8, 5000)

	require.GreaterOrEqual(t, len(plan), 2+len(tags))
	assert.True(t, plan[0].IsRoot())
	assert.True(t, plan[1].IsNewestRoot())
	assert.EqualValues(t, testCeiling/testItemsPerPage, plan[0].PagesToFetch(testItemsPerPage), "the root view is read to its ceiling")
	assert.EqualValues(t, testCeiling/testItemsPerPage, plan[1].PagesToFetch(testItemsPerPage))
	for _, s := range plan[2 : 2+len(tags)] {
		assert.Equal(t, SortNewest, s.Sort)
		require.Len(t, s.Tags, 1)
		assert.EqualValues(t, 5000, s.StopBelowID, "a newest tag view stops by id")
		assert.Zero(t, s.PageCap, "and is not capped while it knows where to stop")
	}
	assert.Equal(t, "newest/tag-2d", plan[2+indexOfTag(tags, "2d")].Label())
}

func indexOfTag(tags []models.Tag, slug string) int {
	for i, t := range tags {
		if t.Slug == slug {
			return i
		}
	}
	return -1
}

func TestLightPlanWithNoMarkReadsAFewPagesOfEachTagNewest(t *testing.T) {
	plan := PlanLightSlices(lightTags(), testItemsPerPage, 0, 8, 0)

	for _, s := range plan[2 : 2+len(lightTags())] {
		assert.Zero(t, s.StopBelowID)
		assert.EqualValues(t, 8, s.PageCap, "with no mark there is nothing to stop on: eight pages")
		assert.LessOrEqual(t, s.PagesToFetch(testItemsPerPage), int64(8))
	}
}

func TestLightPlanCapsAbandonableViews(t *testing.T) {
	tags := lightTags()
	checked := 0
	for part := 0; part < 4; part++ {
		for _, s := range PlanLightSlices(tags, testItemsPerPage, part, 4, 99) {
			assert.True(t, s.Valid(), "%s breaks the URL grammar", s.Label())
			if s.IsRoot() || s.IsNewestRoot() || s.Sort == SortNewest {
				continue
			}
			if s.PageInFull {
				assert.Zero(t, s.PageCap, "%s is paged to its end", s.Label())
				continue
			}
			checked++
			assert.EqualValues(t, LightViewDepthCap, s.PageCap, "%s may be abandoned by a full crawl, so a light run reads only its first window", s.Label())
			assert.LessOrEqual(t, s.PagesToFetch(testItemsPerPage), int64(LightViewDepthCap))
		}
	}
	assert.Positive(t, checked, "the fixture has views that a full crawl may abandon")
}

func TestLightPartIsStableAndInRange(t *testing.T) {
	for _, parts := range []int{1, 2, 8, 52} {
		for _, label := range []string{"tag-fonts", "free/tag-2d", "pixel-art/sprites", ""} {
			p := LightPart(label, parts)
			assert.GreaterOrEqual(t, p, 0)
			assert.Less(t, p, parts)
			assert.Equal(t, p, LightPart(label, parts))
		}
	}
	assert.Equal(t, 0, LightPart("anything", 1))
	assert.Equal(t, 0, LightPart("anything", 0), "no parts is one part")
}

func TestLightPartSpreadsViewsEvenlyEnough(t *testing.T) {
	counts := make([]int, 8)
	for i := 0; i < 8000; i++ {
		counts[LightPart("tag-"+string(rune('a'+i%26))+string(rune('a'+(i/26)%26))+string(rune('a'+(i/676)%26)), 8)]++
	}
	for part, n := range counts {
		assert.Greater(t, n, 700, "part %d", part)
		assert.Less(t, n, 1300, "part %d", part)
	}
}
