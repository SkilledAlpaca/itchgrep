package fetcher

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func sitemapXML(locs ...string) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?><urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">`)
	for _, l := range locs {
		fmt.Fprintf(&b, "<url><loc>%s</loc></url>\n", l)
	}
	b.WriteString(`</urlset>`)
	return b.String()
}

func sitemapIndexXML(locs ...string) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?><sitemapindex xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">`)
	for _, l := range locs {
		fmt.Fprintf(&b, "<sitemap><loc>%s</loc></sitemap>\n", l)
	}
	b.WriteString(`</sitemapindex>`)
	return b.String()
}

// sitemapServer serves an index and files by path and counts what is asked for.
func sitemapServer(t *testing.T, files map[string]string) (*sync.Map, *httptest.Server) {
	t.Helper()
	asked := &sync.Map{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n, _ := asked.LoadOrStore(r.URL.Path, new(atomic.Int64))
		n.(*atomic.Int64).Add(1)
		if r.Header.Get("User-Agent") != UserAgent {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		body, ok := files[r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	withBaseURL(t, srv.URL)
	withFreshLimiter(t, 1000)
	return asked, srv
}

func collect(links *[]string) func([]string) error {
	return func(l []string) error {
		*links = append(*links, l...)
		return nil
	}
}

func TestTheSitemapIsReadFileByFileInOrderKeepingValidGameLinksOnly(t *testing.T) {
	asked, _ := sitemapServer(t, map[string]string{
		"/sitemap.xml": sitemapIndexXML(
			"https://itch.io/sitemaps/games.xml",
			"https://itch.io/sitemaps/games_2.xml",
			"https://itch.io/sitemaps/browse.xml",
			"https://itch.io/sitemaps/users.xml",
			"https://evil.example/sitemaps/games_3.xml",
			"https://itch.io/sitemaps/games_3.xml?x=1",
		),
		"/sitemaps/games.xml": sitemapXML("https://alpha.itch.io/one", "https://itch.io/bare", "http://beta.itch.io/plain", "https://beta.itch.io/two"),
		"/sitemaps/games_2.xml": sitemapXML("https://gamma.itch.io/three", "https://evil.example/x", "https://gamma.itch.io/embed/4",
			"https://delta.itch.io:8443/five"),
	})
	var links []string
	res, err := ReadGameSitemaps(context.Background(), collect(&links))
	require.NoError(t, err)
	assert.Equal(t, []string{"https://alpha.itch.io/one", "https://beta.itch.io/two", "https://gamma.itch.io/three"}, links)
	assert.Equal(t, SitemapRead{Files: 2, FilesRead: 2, Links: 3, Complete: true}, res)
	for _, p := range []string{"/sitemaps/browse.xml", "/sitemaps/users.xml", "/sitemaps/games_3.xml"} {
		_, asked := asked.Load(p)
		assert.False(t, asked, "%s is not a games file and is never requested", p)
	}
}

func TestAFileThatFailsIsSkippedAndTheReadIsIncomplete(t *testing.T) {
	_, _ = sitemapServer(t, map[string]string{
		"/sitemap.xml":          sitemapIndexXML("https://itch.io/sitemaps/games.xml", "https://itch.io/sitemaps/games_2.xml", "https://itch.io/sitemaps/games_3.xml"),
		"/sitemaps/games.xml":   sitemapXML("https://a.itch.io/one"),
		"/sitemaps/games_2.xml": `<urlset><url><loc>https://b.itch.io/two</loc></url><url><loc>https://b.itch.io/half`,
	})
	var links []string
	res, err := ReadGameSitemaps(context.Background(), collect(&links))
	require.NoError(t, err)
	assert.Equal(t, []string{"https://a.itch.io/one"}, links, "a file that breaks part way hands over none of its links")
	assert.False(t, res.Complete)
	assert.Equal(t, 3, res.Files)
	assert.Equal(t, 1, res.FilesRead)
	assert.Equal(t, []string{"games_2.xml", "games_3.xml"}, res.Failed)
}

func TestAnEmptyOrLinkFreeFileIsAFailedFileAndADuplicateIndexEntryIsReadOnce(t *testing.T) {
	asked, _ := sitemapServer(t, map[string]string{
		"/sitemap.xml": sitemapIndexXML("https://itch.io/sitemaps/games.xml", "https://itch.io/sitemaps/games.xml",
			"https://itch.io/sitemaps/games_2.xml", "https://itch.io/sitemaps/games_3.xml", "https://itch.io/sitemaps/games_4.xml"),
		"/sitemaps/games.xml":   sitemapXML("https://a.itch.io/one"),
		"/sitemaps/games_2.xml": sitemapXML(),
		"/sitemaps/games_3.xml": sitemapXML("https://evil.example/x", "https://itch.io/bare"),
		"/sitemaps/games_4.xml": "",
	})
	var links []string
	res, err := ReadGameSitemaps(context.Background(), collect(&links))
	require.NoError(t, err)
	assert.Equal(t, []string{"https://a.itch.io/one"}, links)
	assert.Equal(t, 4, res.Files, "the duplicate entry counts once")
	assert.Equal(t, 1, res.FilesRead)
	assert.False(t, res.Complete, "an empty file or one with no usable link is a bad answer, not an empty catalog")
	assert.Equal(t, []string{"games_2.xml", "games_3.xml", "games_4.xml"}, res.Failed)
	n, _ := asked.Load("/sitemaps/games.xml")
	assert.EqualValues(t, 1, n.(*atomic.Int64).Load())
}

func TestTheSitemapIndexFailingIsAnError(t *testing.T) {
	sitemapServer(t, map[string]string{})
	_, err := ReadGameSitemaps(context.Background(), func([]string) error { return nil })
	assert.Error(t, err)

	sitemapServer(t, map[string]string{"/sitemap.xml": sitemapIndexXML("https://itch.io/sitemaps/browse.xml")})
	_, err = ReadGameSitemaps(context.Background(), func([]string) error { return nil })
	assert.ErrorContains(t, err, "no games files")
}

func TestSitemapLimits(t *testing.T) {
	t.Run("a file over the size limit fails", func(t *testing.T) {
		prev := maxSitemapBytes
		maxSitemapBytes = 400
		t.Cleanup(func() { maxSitemapBytes = prev })
		sitemapServer(t, map[string]string{
			"/sitemap.xml":        sitemapIndexXML("https://itch.io/sitemaps/games.xml"),
			"/sitemaps/games.xml": sitemapXML(strings.Repeat("https://a.itch.io/x,", 1)) + strings.Repeat(" ", 1000),
		})
		res, err := ReadGameSitemaps(context.Background(), func([]string) error { return nil })
		require.NoError(t, err)
		assert.Equal(t, []string{"games.xml"}, res.Failed)
	})
	t.Run("a file over the link limit fails", func(t *testing.T) {
		prev := maxSitemapLinks
		maxSitemapLinks = 3
		t.Cleanup(func() { maxSitemapLinks = prev })
		sitemapServer(t, map[string]string{
			"/sitemap.xml":        sitemapIndexXML("https://itch.io/sitemaps/games.xml"),
			"/sitemaps/games.xml": sitemapXML("https://a.itch.io/1", "https://a.itch.io/2", "https://a.itch.io/3", "https://a.itch.io/4"),
		})
		res, err := ReadGameSitemaps(context.Background(), func([]string) error { return nil })
		require.NoError(t, err)
		assert.Equal(t, []string{"games.xml"}, res.Failed)
		assert.False(t, res.Complete)
	})
	t.Run("an index naming too many files is an error", func(t *testing.T) {
		prev := maxSitemapFiles
		maxSitemapFiles = 2
		t.Cleanup(func() { maxSitemapFiles = prev })
		sitemapServer(t, map[string]string{
			"/sitemap.xml": sitemapIndexXML("https://itch.io/sitemaps/games.xml", "https://itch.io/sitemaps/games_2.xml", "https://itch.io/sitemaps/games_3.xml"),
		})
		_, err := ReadGameSitemaps(context.Background(), func([]string) error { return nil })
		assert.ErrorContains(t, err, "more than 2")
	})
}

func TestLinksAreHandedOverInChunks(t *testing.T) {
	locs := make([]string, sitemapChunk+5)
	for i := range locs {
		locs[i] = fmt.Sprintf("https://a.itch.io/g%d", i)
	}
	sitemapServer(t, map[string]string{
		"/sitemap.xml":        sitemapIndexXML("https://itch.io/sitemaps/games.xml"),
		"/sitemaps/games.xml": sitemapXML(locs...),
	})
	var sizes []int
	res, err := ReadGameSitemaps(context.Background(), func(l []string) error {
		sizes = append(sizes, len(l))
		return nil
	})
	require.NoError(t, err)
	assert.Equal(t, []int{sitemapChunk, 5}, sizes)
	assert.Equal(t, sitemapChunk+5, res.Links)
}

func TestAnErrorFromTheReceiverEndsTheRead(t *testing.T) {
	sitemapServer(t, map[string]string{
		"/sitemap.xml":        sitemapIndexXML("https://itch.io/sitemaps/games.xml"),
		"/sitemaps/games.xml": sitemapXML("https://a.itch.io/one"),
	})
	_, err := ReadGameSitemaps(context.Background(), func([]string) error { return fmt.Errorf("disk full") })
	assert.ErrorContains(t, err, "disk full")
}

func TestASitemapFileIsRetriedOn429AndEndsWithItsContext(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()
	withBaseURL(t, srv.URL)
	withFreshLimiter(t, 1000)
	_, err := ReadGameSitemaps(context.Background(), func([]string) error { return nil })
	assert.Error(t, err)
	assert.EqualValues(t, sitemapAttempts, hits.Load())

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = ReadGameSitemaps(ctx, func([]string) error { return nil })
	assert.ErrorIs(t, err, context.Canceled)
}

func TestSitemapParsingIgnoresEntitiesAndOddMarkup(t *testing.T) {
	doc := `<?xml version="1.0"?><!DOCTYPE urlset [<!ENTITY x SYSTEM "file:///etc/passwd">]><urlset><url><loc>https://a.itch.io/ok</loc></url></urlset>`
	var locs []string
	err := readLocs(strings.NewReader(doc), func(l string) error { locs = append(locs, l); return nil })
	assert.NoError(t, err)
	assert.Equal(t, []string{"https://a.itch.io/ok"}, locs)

	locs = nil
	long := "https://a.itch.io/" + strings.Repeat("x", maxSitemapLoc)
	err = readLocs(strings.NewReader(sitemapXML(long, "https://a.itch.io/short")), func(l string) error { locs = append(locs, l); return nil })
	assert.NoError(t, err)
	assert.Equal(t, []string{"https://a.itch.io/short"}, locs, "an address past the limit is skipped")

	assert.Error(t, readLocs(strings.NewReader("<urlset><url><loc>x"), func(string) error { return nil }))
	assert.NoError(t, readLocs(strings.NewReader(""), func(string) error { return nil }))
}
