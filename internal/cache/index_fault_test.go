package cache

import (
	"encoding/binary"
	"hash/fnv"
	"os"
	"path/filepath"
	"testing"
	"time"

	"itchgrep/internal/storage"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// wildRoot makes root.bolt of the published index name, with valid checksums, a
// root page 16 GB past the end of the file. bbolt reads it through its memory
// map, which is a fault ("unexpected fault address") and not an ordinary panic.
// A few flipped bytes in a page do the same on some file layouts.
func wildRoot(t *testing.T) {
	t.Helper()
	path := filepath.Join(storage.IndexPath(), "store", "root.bolt")
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	for _, page := range []int{0, 4096} {
		meta := raw[page+16:]
		binary.LittleEndian.PutUint64(meta[16:], 1<<22)
		sum := fnv.New64a()
		_, _ = sum.Write(meta[:56])
		binary.LittleEndian.PutUint64(meta[56:], sum.Sum64())
	}
	require.NoError(t, os.WriteFile(path, raw, 0o600))
}

// Without debug.SetPanicOnFault this does not fail, it ends the test process, as
// it would the webserver.
func TestAnIndexThatFaultsOnOpenIsAnErrorAndNotTheEndOfTheProcess(t *testing.T) {
	c := loadedCacheWithTags(t, nil)
	replaceIndexDir(t, fixtures())
	wildRoot(t)
	touchAssets(t, time.Now().Add(time.Minute))

	require.ErrorContains(t, c.RefreshDataCache(), "panicked")
	assert.True(t, storage.IndexMarkedStale(), "the dataservice is asked for a repair")
	got, err := c.Find(SearchOptions{Query: "zebra", Page: 1})
	require.NoError(t, err)
	assert.Equal(t, []string{"2"}, ids(got), "the loaded data keeps serving")
}
