package main

import (
	"bytes"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"itchgrep/internal/logging"
	"itchgrep/internal/spool"
	"itchgrep/internal/storage"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func sitemapFileBody(links ...string) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0"?><urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">`)
	for _, l := range links {
		fmt.Fprintf(&b, "<url><loc>%s</loc></url>", l)
	}
	b.WriteString(`</urlset>`)
	return b.String()
}

// serveSitemap answers the index and two games files, and a 404 for the rest.
func serveSitemap(t *testing.T, one, two []string) {
	t.Helper()
	fakeItch(t, func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/sitemap.xml":
			return fakeResponse(r, 200, `<sitemapindex><sitemap><loc>https://itch.io/sitemaps/games.xml</loc></sitemap><sitemap><loc>https://itch.io/sitemaps/games_2.xml</loc></sitemap></sitemapindex>`), nil
		case "/sitemaps/games.xml":
			return fakeResponse(r, 200, sitemapFileBody(one...)), nil
		case "/sitemaps/games_2.xml":
			return fakeResponse(r, 200, sitemapFileBody(two...)), nil
		}
		return fakeResponse(r, 404, ""), nil
	})
}

// A sitemap read puts the same links, sequence numbers and queue in the catalog
// whether its links are sorted on disk first or, for want of room, written as
// they come.
func TestTheSitemapReadWritesTheSameCatalogWithAndWithoutRoomToSort(t *testing.T) {
	prev := storage.CatalogMinFirstGenLinks
	storage.CatalogMinFirstGenLinks = 1
	t.Cleanup(func() { storage.CatalogMinFirstGenLinks = prev })

	var one, two []string
	for i := 0; i < 30; i++ {
		one = append(one, fmt.Sprintf("https://z%02d.itch.io/g%d", 30-i, i))
		two = append(two, fmt.Sprintf("https://a%02d.itch.io/h%d", i, i))
	}
	two = append(two, one[3], one[4])

	run := func(room bool) (meta storage.CatalogMeta, added int, logs string) {
		t.Setenv("DATA_DIR", t.TempDir())
		if !room {
			t.Cleanup(spool.SetFreeBytesForTest(func(string) (uint64, error) { return 1 << 20, nil }))
		}
		var out bytes.Buffer
		t.Cleanup(logging.SetOutput(&out))
		serveSitemap(t, one, two)
		added = refreshSitemap(t.Context(), time.Unix(1_700_000_000, 0))
		require.NoError(t, storage.WithCatalog(func(c *storage.Catalog) (err error) { meta, err = c.Meta(); return }))
		assert.Zero(t, spool.Used(storage.Dir()), "no temporary file is left")
		return meta, added, out.String()
	}

	sortedMeta, sortedAdded, sortedLogs := run(true)
	plainMeta, plainAdded, plainLogs := run(false)

	assert.Equal(t, 60, sortedAdded)
	assert.Equal(t, plainAdded, sortedAdded)
	assert.Equal(t, plainMeta, sortedMeta)
	assert.Equal(t, 1, sortedMeta.Gen)
	assert.EqualValues(t, 60, sortedMeta.NextSeq)
	assert.Equal(t, 60, sortedMeta.Todo)
	assert.NotContains(t, sortedLogs, "written as they arrive")
	assert.Contains(t, plainLogs, "written as they arrive", "the refusal is logged and the read goes on")
}
