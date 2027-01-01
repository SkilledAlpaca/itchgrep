package listings

import (
	"cmp"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"itchgrep/pkg/models"
)

// DetailsFileName is the file beside listings.dat that holds the details columns
// (ADR 0022). It is a file of its own, and listings.dat stays at Version 2, so a
// build from before the details opens the same index and ignores the file. The
// two carry the same build id and listing count, which a reader checks, so an
// index never mixes the details of one publish with the listings of another. A
// file that is missing, damaged or of another build costs the site its detail
// filters and nothing else (File.DetailsProblem says why).
const DetailsFileName = "details.dat"

// DetailColumns are the details every listing has, one entry per listing in the
// order of Columns, as the engine reads them. A listing with none has zeros.
type DetailColumns struct {
	// Score is the average rating in tenths, 0 for none, and Ratings the count.
	Score   []uint8
	Ratings []uint32
	// Platforms, Inputs, Access and Languages hold one bit for each choice of the
	// vocabularies in package models, by position. Session is the position of the
	// session length plus one, zero for none.
	Platforms []uint8
	Inputs    []uint8
	Session   []uint8
	Access    []uint16
	Languages []uint64
	// Engine and License hold one bit for each name of Engines and Licenses, which
	// are the most common names in the dataset (at most models.MaxServedEngines and
	// MaxServedLicenses), the most common first. A listing whose names are all past
	// the cap has none.
	Engine   []uint32
	License  []uint16
	Engines  []string
	Licenses []string
	// Dated is the day of the listing's one known date, counted from 1970-01-01
	// UTC (models.Asset.Dated), 0 for none.
	Dated []uint16
}

const detailWidth = 26 // score, session, platforms, inputs, ratings, access, license, engine, languages, dated

var facetBits = func() (m [5]map[string]uint8) {
	for i, list := range [][]models.Facet{models.Platforms, models.Sessions, models.Inputs, models.Access, models.Languages} {
		m[i] = make(map[string]uint8, len(list))
		for p, f := range list {
			m[i][f.Slug] = uint8(p)
		}
	}
	return m
}()

const (
	vPlatform = iota
	vSession
	vInput
	vAccess
	vLanguage
)

func mask(which int, slugs []string) uint64 {
	var m uint64
	for _, s := range slugs {
		if p, ok := facetBits[which][s]; ok {
			m |= 1 << p
		}
	}
	return m
}

// detailBuilder collects the details columns of listings one at a time. Engines
// and licenses are met as names, counted, and given their bits when every listing
// has been seen, in order of how common they are.
type detailBuilder struct {
	n    int
	d    *DetailColumns
	next int

	eng, lic nameSet
}

// nameSet numbers the names met, keeps each listing's names as a run of those
// numbers (off[i]:off[i+1]) and counts them.
type nameSet struct {
	ids   map[string]uint32
	names []string
	count []int
	off   []int32
	list  []uint32
}

func (s *nameSet) add(i int, names []string) {
	if s.ids == nil {
		s.ids = map[string]uint32{}
	}
	for _, n := range names {
		id, ok := s.ids[n]
		if !ok {
			id = uint32(len(s.names))
			own := strings.Clone(n)
			s.ids[own] = id
			s.names = append(s.names, own)
			s.count = append(s.count, 0)
		}
		s.count[id]++
		s.list = append(s.list, id)
	}
	s.off[i+1] = int32(len(s.list))
}

// ranked returns the names in order of use, most used first and then by name, at
// most limit of them, and the bit each number maps to (-1 for a name past the cap).
func (s *nameSet) ranked(limit int) (names []string, bit []int) {
	order := make([]int, len(s.names))
	for i := range order {
		order[i] = i
	}
	slices.SortFunc(order, func(a, b int) int {
		return cmp.Or(cmp.Compare(s.count[b], s.count[a]), cmp.Compare(s.names[a], s.names[b]))
	})
	bit = make([]int, len(s.names))
	for i := range bit {
		bit[i] = -1
	}
	for r, id := range order {
		if r == limit {
			break
		}
		names = append(names, s.names[id])
		bit[id] = r
	}
	return names, bit
}

func (b *detailBuilder) add(i int, a *models.Asset) {
	b.next = i + 1
	if b.d == nil {
		if !a.HasDetails() {
			return
		}
		n := b.n
		b.d = &DetailColumns{
			Score: make([]uint8, n), Ratings: make([]uint32, n), Platforms: make([]uint8, n), Inputs: make([]uint8, n),
			Session: make([]uint8, n), Access: make([]uint16, n), Languages: make([]uint64, n), Dated: make([]uint16, n),
		}
		b.eng.off, b.lic.off = make([]int32, n+1), make([]int32, n+1)
	}
	d := b.d
	b.eng.add(i, a.Engines)
	b.lic.add(i, a.Licenses)
	if a.Score >= 1 && a.Score <= 50 {
		d.Score[i] = uint8(a.Score)
	}
	d.Ratings[i] = uint32(min(max(a.Ratings, 0), math.MaxUint32))
	d.Platforms[i] = uint8(mask(vPlatform, a.Platforms))
	d.Inputs[i] = uint8(mask(vInput, a.Inputs))
	if p, ok := facetBits[vSession][a.Session]; ok {
		d.Session[i] = p + 1
	}
	d.Access[i] = uint16(mask(vAccess, a.Access))
	d.Languages[i] = mask(vLanguage, a.Languages)
	if a.Dated > 0 && a.Dated <= models.MaxDatedDay {
		d.Dated[i] = uint16(a.Dated)
	}
}

// finish gives the engines and licenses their bits and returns the columns, or nil
// when no listing has any detail.
func (b *detailBuilder) finish() *DetailColumns {
	d := b.d
	if d == nil {
		return nil
	}
	var engBit, licBit []int
	d.Engines, engBit = b.eng.ranked(models.MaxServedEngines)
	d.Licenses, licBit = b.lic.ranked(models.MaxServedLicenses)
	d.Engine, d.License = make([]uint32, b.n), make([]uint16, b.n)
	for i := 0; i < b.n; i++ {
		for _, id := range b.eng.list[b.eng.off[i]:b.eng.off[i+1]] {
			if bit := engBit[id]; bit >= 0 {
				d.Engine[i] |= 1 << uint(bit)
			}
		}
		for _, id := range b.lic.list[b.lic.off[i]:b.lic.off[i+1]] {
			if bit := licBit[id]; bit >= 0 {
				d.License[i] |= 1 << uint(bit)
			}
		}
	}
	return d
}

// The details file: a header, the records (detailWidth bytes a listing) and the
// vocabulary of engine and license names.
//
//	header   magic, version uint32, pad uint32, count uint64, build id, two sections (offset, length, CRC-32), CRC-32 of the header
//	records  per listing: score u8, session u8, platforms u8, inputs u8, ratings u32, access u16, license u16, engine u32, languages u64, dated u16
//	vocab    uint16 count of engines, each a uint16 length and bytes; the same for licenses
const (
	detailsMagic      = "ITCHDETL"
	detailsVersion    = 1
	detailsHeaderSize = 8 + 4 + 4 + 8 + 16 + 2*24 + 4
)

func writeDetailsFile(path string, n int, build BuildID, d *DetailColumns) error {
	if d == nil {
		return nil
	}
	rec := make([]byte, 0, n*detailWidth)
	for i := 0; i < n; i++ {
		rec = append(rec, d.Score[i], d.Session[i], d.Platforms[i], d.Inputs[i])
		rec = binary.LittleEndian.AppendUint32(rec, d.Ratings[i])
		rec = binary.LittleEndian.AppendUint16(rec, d.Access[i])
		rec = binary.LittleEndian.AppendUint16(rec, d.License[i])
		rec = binary.LittleEndian.AppendUint32(rec, d.Engine[i])
		rec = binary.LittleEndian.AppendUint64(rec, d.Languages[i])
		rec = binary.LittleEndian.AppendUint16(rec, d.Dated[i])
	}
	var vocab []byte
	for _, list := range [][]string{d.Engines, d.Licenses} {
		vocab = binary.LittleEndian.AppendUint16(vocab, uint16(len(list)))
		for _, s := range list {
			vocab = binary.LittleEndian.AppendUint16(vocab, uint16(len(s)))
			vocab = append(vocab, s...)
		}
	}
	hdr := make([]byte, 0, detailsHeaderSize)
	hdr = append(hdr, detailsMagic...)
	hdr = binary.LittleEndian.AppendUint32(hdr, detailsVersion)
	hdr = binary.LittleEndian.AppendUint32(hdr, 0)
	hdr = binary.LittleEndian.AppendUint64(hdr, uint64(n))
	hdr = append(hdr, build[:]...)
	for _, s := range []struct {
		off uint64
		b   []byte
	}{{detailsHeaderSize, rec}, {detailsHeaderSize + uint64(len(rec)), vocab}} {
		hdr = binary.LittleEndian.AppendUint64(hdr, s.off)
		hdr = binary.LittleEndian.AppendUint64(hdr, uint64(len(s.b)))
		hdr = binary.LittleEndian.AppendUint32(hdr, crc32.ChecksumIEEE(s.b))
		hdr = binary.LittleEndian.AppendUint32(hdr, 0)
	}
	hdr = binary.LittleEndian.AppendUint32(hdr, crc32.ChecksumIEEE(hdr))
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("listings: %w", err)
	}
	for _, b := range [][]byte{hdr, rec, vocab} {
		if _, err = f.Write(b); err != nil {
			break
		}
	}
	if err == nil {
		err = fsync(f)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(path)
		return fmt.Errorf("listings: writing %s: %w", DetailsFileName, err)
	}
	return nil
}

// readDetails reads the details file that sits beside listings.dat. A missing file
// is no details and no problem. A file that is damaged, from another build or
// for another count of listings is an error wrapping ErrCorrupt. With light set
// it is only checked.
func readDetails(path string, n int, build BuildID, light bool) (*DetailColumns, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	hdr := make([]byte, detailsHeaderSize)
	if err := readFull(f, hdr, 0); err != nil {
		return nil, corrupt("%s: the header cannot be read: %v", DetailsFileName, err)
	}
	switch {
	case string(hdr[:8]) != detailsMagic:
		return nil, corrupt("%s: not a details file", DetailsFileName)
	case binary.LittleEndian.Uint32(hdr[8:]) != detailsVersion:
		return nil, corrupt("%s: version %d", DetailsFileName, binary.LittleEndian.Uint32(hdr[8:]))
	case crc32.ChecksumIEEE(hdr[:detailsHeaderSize-4]) != binary.LittleEndian.Uint32(hdr[detailsHeaderSize-4:]):
		return nil, corrupt("%s: the header does not match its checksum", DetailsFileName)
	case binary.LittleEndian.Uint64(hdr[16:]) != uint64(n):
		return nil, corrupt("%s: it holds %d listings, not %d", DetailsFileName, binary.LittleEndian.Uint64(hdr[16:]), n)
	case string(hdr[24:40]) != string(build[:]):
		return nil, corrupt("%s: it belongs to another build of the index", DetailsFileName)
	}
	var secs [2]section
	for k := range secs {
		p := hdr[40+k*24:]
		secs[k] = section{off: binary.LittleEndian.Uint64(p), length: binary.LittleEndian.Uint64(p[8:]), crc: binary.LittleEndian.Uint32(p[16:])}
		if secs[k].off > uint64(st.Size()) || secs[k].length > uint64(st.Size())-secs[k].off {
			return nil, corrupt("%s: a section is past the end of the file", DetailsFileName)
		}
	}
	if secs[0].length != uint64(n)*detailWidth {
		return nil, corrupt("%s: the records are %d bytes, not %d", DetailsFileName, secs[0].length, n*detailWidth)
	}
	var d *DetailColumns
	each := func(int, []byte) {}
	if !light {
		d = &DetailColumns{
			Score: make([]uint8, n), Ratings: make([]uint32, n), Platforms: make([]uint8, n), Inputs: make([]uint8, n),
			Session: make([]uint8, n), Access: make([]uint16, n), Languages: make([]uint64, n),
			Engine: make([]uint32, n), License: make([]uint16, n), Dated: make([]uint16, n),
		}
		each = func(i int, b []byte) {
			d.Score[i], d.Session[i], d.Platforms[i], d.Inputs[i] = b[0], b[1], b[2], b[3]
			d.Ratings[i] = binary.LittleEndian.Uint32(b[4:])
			d.Access[i] = binary.LittleEndian.Uint16(b[8:])
			d.License[i] = binary.LittleEndian.Uint16(b[10:])
			d.Engine[i] = binary.LittleEndian.Uint32(b[12:])
			d.Languages[i] = binary.LittleEndian.Uint64(b[16:])
			d.Dated[i] = binary.LittleEndian.Uint16(b[24:])
		}
	}
	if err := scan(f, secs[0], detailWidth, each); err != nil {
		return nil, fmt.Errorf("%s: %w", DetailsFileName, err)
	}
	vocab := make([]byte, secs[1].length)
	if err := readFull(f, vocab, int64(secs[1].off)); err != nil {
		return nil, corrupt("%s: the vocabulary cannot be read: %v", DetailsFileName, err)
	}
	if crc32.ChecksumIEEE(vocab) != secs[1].crc {
		return nil, corrupt("%s: the vocabulary does not match its checksum", DetailsFileName)
	}
	var lists [2][]string
	p := 0
	for k := range lists {
		if p+2 > len(vocab) {
			return nil, corrupt("%s: the vocabulary ends early", DetailsFileName)
		}
		count := int(binary.LittleEndian.Uint16(vocab[p:]))
		p += 2
		for i := 0; i < count; i++ {
			if p+2 > len(vocab) {
				return nil, corrupt("%s: the vocabulary ends early", DetailsFileName)
			}
			l := int(binary.LittleEndian.Uint16(vocab[p:]))
			p += 2
			if p+l > len(vocab) {
				return nil, corrupt("%s: the vocabulary ends early", DetailsFileName)
			}
			lists[k] = append(lists[k], string(vocab[p:p+l]))
			p += l
		}
	}
	if p != len(vocab) || len(lists[0]) > 32 || len(lists[1]) > 16 {
		return nil, corrupt("%s: the vocabulary is not what a build writes", DetailsFileName)
	}
	if d != nil {
		d.Engines, d.Licenses = lists[0], lists[1]
	}
	return d, nil
}

func detailsPathBeside(listingsPath string) string {
	return filepath.Join(filepath.Dir(listingsPath), DetailsFileName)
}
