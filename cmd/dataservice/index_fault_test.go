package main

import (
	"encoding/binary"
	"hash/fnv"
	"os"
	"path/filepath"
	"testing"

	"itchgrep/internal/storage"

	"github.com/blevesearch/bleve/v2"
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

// Without debug.SetPanicOnFault this ends the test process, as it would the
// dataservice at every start.
func TestIndexNeedsRebuildWhenOpeningItFaults(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	idx, err := bleve.New(storage.IndexPath(), storage.IndexMapping())
	require.NoError(t, err)
	require.NoError(t, idx.Close())
	wildRoot(t)

	needsRebuild, reason := indexNeedsRebuild(storage.IndexPath())
	assert.True(t, needsRebuild)
	assert.Contains(t, reason, "panicked")
}
