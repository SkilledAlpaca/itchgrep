package fetcher

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"itchgrep/internal/logging"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
)

// itch.io's sitemap lists every public listing: sitemap.xml names the files
// sitemaps/games.xml, games_2.xml and so on, up to 50,000 links each, about 2.6
// million in all (ADR 0017). The full catalog scan reads them to learn which
// pages exist. The files carry no dates and no ids, only addresses, listed
// oldest first.
//
// Requests go through the browse client: the shared limiter, User-Agent, cookie
// jar and redirect rules. Every file is parsed as a stream under hard limits,
// and only links that pass ValidGameLink are kept.

// The three limits are variables so a test can lower them.
var (
	// maxSitemapBytes bounds one file. A full one is about 3.2 MB.
	maxSitemapBytes int64 = 20 << 20

	// maxSitemapFiles bounds how many files the index may name.
	maxSitemapFiles = 200

	// maxSitemapLinks bounds the links read from one file. The files hold 50,000.
	maxSitemapLinks = 100_000
)

const (
	// maxSitemapLoc bounds one address.
	maxSitemapLoc = 2048

	// sitemapChunk is how many links one emit call carries.
	sitemapChunk = 20_000

	// sitemapAttempts is how many times one file is asked for on an error, a 429
	// or a 503.
	sitemapAttempts = 3
)

// sitemapFilePattern is the only file name the index may send the reader to. The
// name is taken from the match and requested on the browse origin, so an index
// cannot point the reader at another host.
var sitemapFilePattern = regexp.MustCompile(`^https://itch\.io/sitemaps/(games(?:_[0-9]{1,4})?\.xml)$`)

// SitemapRead is what one pass over the sitemap did.
type SitemapRead struct {
	Files     int      // games files the index names
	FilesRead int      // of those, how many were read in full
	Links     int      // links kept, duplicates between files included
	Complete  bool     // every file was read in full
	Failed    []string // files that could not be read
}

// ReadGameSitemaps reads the sitemap index and then each games file, handing
// the links that pass ValidGameLink to emit in chunks, in the order the file
// lists them. A file that fails is skipped and recorded, so one bad file does
// not hide the rest; its links are not emitted at all, never half of them. The
// error is non-nil when the index itself cannot be read, when emit fails, or
// when ctx ends.
func ReadGameSitemaps(ctx context.Context, emit func(links []string) error) (SitemapRead, error) {
	var res SitemapRead
	var names []string
	err := fetchSitemapDoc(ctx, baseURL+"/sitemap.xml", func() { names = names[:0] }, func(loc string) error {
		if m := sitemapFilePattern.FindStringSubmatch(loc); m != nil {
			if slices.Contains(names, m[1]) {
				return nil
			}
			if len(names) >= maxSitemapFiles {
				return fmt.Errorf("the sitemap index names more than %d games files", maxSitemapFiles)
			}
			names = append(names, m[1])
		}
		return nil
	})
	if err != nil {
		return res, fmt.Errorf("reading the sitemap index: %w", err)
	}
	if len(names) == 0 {
		return res, errors.New("the sitemap index names no games files")
	}
	res.Files = len(names)

	for _, name := range names {
		var links []string
		seen := 0
		err := fetchSitemapDoc(ctx, baseURL+"/sitemaps/"+name, func() { links, seen = links[:0], 0 }, func(loc string) error {
			if seen++; seen > maxSitemapLinks {
				return fmt.Errorf("more than %d links", maxSitemapLinks)
			}
			if _, ok := ValidGameLink(loc); ok {
				links = append(links, loc)
			}
			return nil
		})
		if err == nil && len(links) == 0 {
			// A file with no usable link is a bad answer, not an empty catalog.
			err = errors.New("no usable links in it")
		}
		if err != nil {
			if ctx.Err() != nil {
				return res, ctx.Err()
			}
			logging.Warning("Sitemap file %s could not be read, skipping it: %v", name, err)
			res.Failed = append(res.Failed, name)
			continue
		}
		res.Links += len(links)
		for len(links) > 0 {
			n := min(len(links), sitemapChunk)
			if err := emit(links[:n]); err != nil {
				return res, err
			}
			links = links[n:]
		}
		res.FilesRead++
	}
	res.Complete = res.FilesRead == res.Files
	return res, nil
}

// fetchSitemapDoc fetches a sitemap document and calls onLoc for the text of
// each <loc> element in it, in order, stopping at the first error. The body is
// read as a stream and refused past maxSitemapBytes. The document is requested
// up to sitemapAttempts times on an error, a 429 or a 503. begin is called
// before each attempt reads the body, so the caller can drop what an earlier
// attempt collected.
func fetchSitemapDoc(ctx context.Context, target string, begin func(), onLoc func(loc string) error) error {
	baseDelay := time.Second
	var lastErr error
	for attempt := 0; attempt < sitemapAttempts; attempt++ {
		begin()
		resp, epoch, err := doGetCtx(ctx, target)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			lastErr = err
		} else {
			switch {
			case resp.StatusCode == http.StatusOK:
				err := readLocs(&limitedBody{r: resp.Body, remaining: maxSitemapBytes}, onLoc)
				resp.Body.Close()
				if err == nil {
					return nil
				}
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if errors.Is(err, errSitemapStop) {
					return err
				}
				lastErr = err
			case resp.StatusCode == http.StatusTooManyRequests:
				handleTooManyRequests(resp, epoch, attempt, sitemapAttempts, baseDelay, "sitemap "+target)
				if ctx.Err() != nil {
					return ctx.Err()
				}
				lastErr = errors.New("429 from the server")
			case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone || resp.StatusCode == http.StatusForbidden:
				resp.Body.Close()
				return fmt.Errorf("status %d", resp.StatusCode)
			default:
				resp.Body.Close()
				lastErr = fmt.Errorf("status %d", resp.StatusCode)
			}
		}
		if attempt < sitemapAttempts-1 {
			if sleepCtx(ctx, calculateBackoff(attempt, baseDelay)) != nil {
				return ctx.Err()
			}
		}
	}
	return lastErr
}

// errSitemapStop wraps an error from onLoc, which a retry would only repeat.
var errSitemapStop = errors.New("stopped by the reader")

// readLocs calls onLoc for the text of every <loc> element of a sitemap or
// sitemap index. It reads tokens one at a time, so a file never sits in memory
// whole.
func readLocs(r io.Reader, onLoc func(loc string) error) error {
	d := xml.NewDecoder(r)
	for {
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		se, ok := tok.(xml.StartElement)
		if !ok || se.Name.Local != "loc" {
			continue
		}
		var loc string
		if err := d.DecodeElement(&loc, &se); err != nil {
			return err
		}
		loc = strings.TrimSpace(loc)
		if loc == "" || len(loc) > maxSitemapLoc {
			continue
		}
		if err := onLoc(loc); err != nil {
			return fmt.Errorf("%w: %v", errSitemapStop, err)
		}
	}
}
