package cache

import (
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Dataset two reuses dataset one's index, and dataset three replaces it. The
// index must outlive a request that still holds dataset one.
func TestAReusedIndexIsNotClosedUnderARequestOnTheDatasetBeforeTheReuse(t *testing.T) {
	c := loadedCacheWithTags(t, nil)
	spy := &closeSpy{indexAPI: c.cur.index}
	c.cur.index = spy

	v, leave := c.view()
	done := sync.OnceFunc(leave)
	defer done()
	touchAssets(t, time.Now().Add(time.Minute))
	require.NoError(t, c.RefreshDataCache())
	require.Same(t, spy, c.current().index, "the second dataset reuses the open index")
	publishRenamed(t, c, "Giraffe Sprite Pack", time.Now().Add(2*time.Minute))
	require.NoError(t, c.RefreshDataCache())

	time.Sleep(200 * time.Millisecond)
	assert.EqualValues(t, 0, spy.closed.Load(), "a request on the first dataset still uses the index")
	res, err := v.find(t.Context(), SearchOptions{Query: "zebra", Page: 1})
	require.NoError(t, err)
	assert.Equal(t, []string{"2"}, ids(res))
	done()
	require.Eventually(t, func() bool { return spy.closed.Load() == 1 }, 5*time.Second, 5*time.Millisecond)
}
