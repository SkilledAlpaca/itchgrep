package cache

import (
	"testing"

	"itchgrep/pkg/models"
	"itchgrep/pkg/money"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// buildVisibleOld is buildVisible as it was: a map write per tag of every
// listing. It stays here to show the array counts give the same maps.
func buildVisibleOld(e *engine) *visible {
	if e == nil || e.nExplicit == 0 {
		return nil
	}
	vis := &visible{
		n:           e.n - e.nExplicit,
		tagCatalog:  make(map[string]int64, 1024),
		kindCatalog: emptyKindHistograms(),
	}
	for i := 0; i < e.n; i++ {
		if e.isExplicit(i) {
			continue
		}
		vis.byKind[e.kindNo[i]]++
		hist := vis.kindCatalog[models.KindAt(int(e.kindNo[i]))]
		for _, t := range e.tagList[e.tagOff[i]:e.tagOff[i+1]] {
			slug := e.tagSlugs[t]
			vis.tagCatalog[slug]++
			hist[slug]++
		}
	}
	vis.tagCounts = topTags(vis.tagCatalog)
	return vis
}

// kindHistogramsOld is engine.kindHistograms as it was.
func (e *engine) kindHistogramsOld() map[string]map[string]int64 {
	out := emptyKindHistograms()
	for i := 0; i < e.n; i++ {
		hist := out[models.KindAt(int(e.kindNo[i]))]
		for _, t := range e.tagList[e.tagOff[i]:e.tagOff[i+1]] {
			hist[e.tagSlugs[t]]++
		}
	}
	return out
}

func TestLoadTimeHistogramsMatchTheMapCounts(t *testing.T) {
	all, _ := explicitMix(11, 3000)
	for i := range all {
		// Spread the listings over every catalog.
		all[i].Kind = models.KindAt(i % models.NumKinds)
	}
	e := buildEngine(all, money.Fallback())
	require.NotZero(t, e.nExplicit)
	assert.Equal(t, buildVisibleOld(e), buildVisible(e))
	assert.Equal(t, e.kindHistogramsOld(), e.kindHistograms())
}
