package storage

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"

	"itchgrep/internal/spool"

	bolt "go.etcd.io/bbolt"
)

// sitemapBatch is how many links one transaction of a sitemap read carries, the
// size of the chunks the sitemap reader hands over. A variable so a test can
// lower it.
var sitemapBatch = 20_000

// sitemapSpoolBytesPerLink bounds what a link costs in the temporary files: its
// text and position with the framing of both records, rounded up.
const sitemapSpoolBytesPerLink = 128

// LinkSpool holds the links of one sitemap read on disk until the read is over,
// and then writes them to the catalog in the order of the links bucket.
//
// A read lists its links in an order that has nothing to do with the order of
// the bucket, so stamping each chunk as it arrived made every transaction
// touch leaves all over the bucket, and bbolt rewrote them: about three times
// the writes at 2.6 million links (ADR 0016 has the measurements). Sorted by link, a batch of 20,000 touches
// the neighboring leaves only and the read writes the bucket about once. The
// result is the one AddLinks would have given the links in the order they were
// added: a link that is already known is stamped, and a new link gets the next
// sequence numbers in the order of its first appearance in the read, and a place
// in the queue unless a record already says its page needs no read.
type LinkSpool struct {
	run   *spool.Run
	links *spool.Sorter
	pos   uint64
}

// NewLinkSpool makes the spool for a read that may hold about expected links. It
// returns an error that wraps spool.ErrNoSpace when the data volume has no room
// for the temporary files; the caller then reads the way it did before, with
// AddLinks on each chunk.
func NewLinkSpool(expected int) (*LinkSpool, error) {
	expected = max(expected, CatalogMinFirstGenLinks)
	need := uint64(float64(expected)*sitemapSpoolBytesPerLink*spoolSortFactor) + spaceMargin
	if free, err := spool.FreeBytes(Dir()); err == nil && free < need {
		return nil, fmt.Errorf("%w: sorting the links of the sitemap read needs about %d MiB and %d MiB is free in %s", spool.ErrNoSpace, need>>20, free>>20, Dir())
	}
	run, err := NewSpoolRun()
	if err != nil {
		return nil, err
	}
	return &LinkSpool{run: run, links: spool.NewSorter(run, "links", 0, 0)}, nil
}

// Add collects the links of a chunk of the read, in the order the read lists
// them. A link that does not normalize is dropped, as AddLinks drops it.
func (s *LinkSpool) Add(links []string) error {
	var posKey [8]byte
	for _, raw := range links {
		link, ok := NormalizeLink(raw)
		if !ok {
			continue
		}
		binary.BigEndian.PutUint64(posKey[:], s.pos)
		s.pos++
		if err := s.links.Add([]byte(link), posKey[:]); err != nil {
			return err
		}
	}
	return nil
}

// Close removes the temporary files.
func (s *LinkSpool) Close() error { return s.run.Close() }

// Commit writes the collected links to the catalog with gen as AddLinks would
// have, and returns how many were new. It opens the catalog for one batch at a
// time, so that a publish or a scan save waits for one transaction at most, and
// stops between batches when ctx ends. A commit that stops, or fails, leaves a
// catalog that is valid (every transaction is whole) and that the next read of
// the same generation completes: a link that was stamped is skipped, and one
// that was not is stamped or added then. The spool is spent after Commit.
func (s *LinkSpool) Commit(ctx context.Context, gen int) (added int, err error) {
	it, err := s.links.Finish()
	if err != nil {
		return 0, err
	}
	defer it.Close()

	// Pass 1, in link order: stamp the links the catalog knows, and set aside
	// the ones it does not, by their position in the read.
	fresh := spool.NewSorter(s.run, "fresh", 0, 0)
	var batch []string
	var batchPos [][]byte
	var prev []byte
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		var unknown []bool
		err := WithCatalog(func(c *Catalog) (err error) {
			unknown, err = c.stampKnown(batch, gen)
			return err
		})
		if err != nil {
			return err
		}
		for i, isNew := range unknown {
			if isNew {
				if err := fresh.Add(batchPos[i], []byte(batch[i])); err != nil {
					return err
				}
			}
		}
		batch, batchPos = batch[:0], batchPos[:0]
		return nil
	}
	for {
		k, v, ok, err := it.Next()
		if err != nil {
			return 0, err
		}
		if !ok {
			break
		}
		// The pairs come out by link and then by position, so the first of a link
		// is the one the read met first.
		if prev != nil && bytes.Equal(prev, k) {
			continue
		}
		prev = append(prev[:0], k...)
		batch = append(batch, string(k))
		batchPos = append(batchPos, append([]byte(nil), v...))
		if len(batch) >= sitemapBatch {
			if err := flush(); err != nil {
				return 0, err
			}
		}
	}
	if err := flush(); err != nil {
		return 0, err
	}
	it.Close()

	// Pass 2, in the order of the read: add the new links as AddLinks does, so
	// that their sequence numbers follow the sitemap.
	nit, err := fresh.Finish()
	if err != nil {
		return 0, err
	}
	defer nit.Close()
	var group []string
	write := func() error {
		if len(group) == 0 {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		err := WithCatalog(func(c *Catalog) error {
			n, err := c.addLinks(group, gen, true)
			added += n
			return err
		})
		group = group[:0]
		return err
	}
	for {
		_, v, ok, err := nit.Next()
		if err != nil {
			return added, err
		}
		if !ok {
			break
		}
		group = append(group, string(v))
		if len(group) >= sitemapBatch {
			if err := write(); err != nil {
				return added, err
			}
		}
	}
	return added, write()
}

// stampKnown stamps the links of batch that the catalog holds with gen, and says
// for each link whether the catalog lacks it. The links are normalized and
// distinct, and sorted, so that the transaction reads and writes neighboring
// leaves.
func (c *Catalog) stampKnown(batch []string, gen int) (unknown []bool, err error) {
	unknown = make([]bool, len(batch))
	err = c.update(func(tx *bolt.Tx) error {
		bk, err := bucketsOf(tx)
		if err != nil {
			return err
		}
		for i, link := range batch {
			old := bk.links.Get([]byte(link))
			if old == nil {
				unknown[i] = true
				continue
			}
			seq, oldGen, ok := decodeLinkValue(old)
			if !ok {
				return fmt.Errorf("the catalog holds an unreadable entry for %s", link)
			}
			if oldGen == gen {
				continue
			}
			if err := bk.links.Put([]byte(link), encodeLinkValue(seq, gen)); err != nil {
				return err
			}
		}
		return nil
	})
	return unknown, err
}
