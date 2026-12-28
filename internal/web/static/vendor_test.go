package static

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"path"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	chromeDir     = "vendor/fleeceforge-chrome"
	chromeVersion = "2026-11-26.1"
)

// chromeFiles is every kit file this site vendors. The kit's manifest lists
// more (the footer and header snippets, the compact variant); a file not
// listed here is not copied, so it must not appear in the directory either.
var chromeFiles = []string{
	"ff-tokens.css", "ff-base.css", "ff-header.css", "ff-toggle.css",
	"ff-notfound.css", "ff-tokens-product.css", "ff-footer.css",
	"theme.js", "toggle.js", "fleeceforge-logo-v2-150.png",
}

type chromeManifest struct {
	Version string            `json:"version"`
	Files   map[string]string `json:"files"`
}

func readChromeManifest(t *testing.T) chromeManifest {
	t.Helper()
	raw, err := FS.ReadFile(path.Join(chromeDir, "manifest.json"))
	require.NoError(t, err)
	var m chromeManifest
	require.NoError(t, json.Unmarshal(raw, &m))
	return m
}

func TestVendoredChromeMatchesItsManifest(t *testing.T) {
	m := readChromeManifest(t)
	assert.Equal(t, chromeVersion, m.Version, "the pinned kit version")

	for _, name := range chromeFiles {
		want, ok := m.Files[name]
		require.True(t, ok, "%s is not in the kit manifest", name)
		b, err := FS.ReadFile(path.Join(chromeDir, name))
		require.NoError(t, err, name)
		sum := sha256.Sum256(b)
		assert.Equal(t, want, hex.EncodeToString(sum[:]), "%s differs from kit version %s", name, chromeVersion)
	}
}

func TestVendoredChromeHoldsNothingElse(t *testing.T) {
	entries, err := fs.ReadDir(FS, chromeDir)
	require.NoError(t, err)
	got := map[string]bool{}
	for _, e := range entries {
		got[e.Name()] = true
	}
	want := map[string]bool{"manifest.json": true}
	for _, name := range chromeFiles {
		want[name] = true
	}
	assert.Equal(t, want, got)
}

func TestVendoredChromeIsServedThroughTheHashedPaths(t *testing.T) {
	for _, name := range chromeFiles {
		rel := path.Join(chromeDir, name)
		assert.Len(t, Hash(rel), hashLen, rel)
		u := URL(rel)
		assert.NotEqual(t, "/static/"+rel, u, "%s has no fingerprint in its URL", rel)
		got, immutable, ok := Resolve(u[len("/static/"):])
		assert.True(t, ok, u)
		assert.True(t, immutable, u)
		assert.Equal(t, rel, got, u)
	}
}
