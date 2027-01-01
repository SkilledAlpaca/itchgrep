package listings

import (
	"bufio"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync/atomic"

	"itchgrep/internal/spool"
	"itchgrep/pkg/models"
	"itchgrep/pkg/money"
)

// FileName is listings.dat's name inside the index directory. It is written
// into the staging index, so publishing the index by a rename publishes the
// listings with it, and an index and its listings can never disagree about which
// publish they belong to.
const FileName = "listings.dat"

// Version is the format this build writes and the newest it reads. A file with
// a larger number was written by a newer build; it is not guessed at.
const Version = 2

// ErrNewerVersion is returned for a file of a format this build does not know.
var ErrNewerVersion = errors.New("listings: the file is a newer format than this build reads")

// ErrCorrupt is returned, wrapped, for a file that is damaged or cut short.
var ErrCorrupt = errors.New("listings: the file is damaged")

// ErrUnsupported is returned by Write for a list it cannot represent: one with
// an id that is not a plain number, or with an id twice. The caller then
// publishes without listings.dat and the webserver reads assets.json, which
// handles every list.
var ErrUnsupported = errors.New("listings: the list cannot be written as listings.dat")

// The file is a header and fourteen sections, each of them a run of fixed-width
// little-endian values except the tag vocabulary and the records:
//
//	ids       n x uint64   the numeric GameId of each listing, in popularity order
//	byID      n x int32    positions in ascending order of id, to look an id up
//	pop       n x int64    InvPopularity
//	recency   n x int64    RecencyRank
//	firstSeen n x int64    FirstSeenUnix
//	usd       n x float64  PriceUSD
//	flags     n x uint8    FlagFree, FlagGames, and in bits 2-4 the more category (see KindOfFlags)
//	title     n x int32    TitleGroup
//	author    n x uint64   the keyed hash of the author (AuthorID)
//	vocab     tags: uint32 count, then for each a uint16 length and the bytes
//	tagOff    (n+1) x int32
//	tagList   uint32 each, tagOff[n] of them
//	recOff    (n+1) x uint64 offsets into records
//	records   per listing: a uint32 CRC-32 of the JSON, then the JSON of the
//	          listing exactly as assets.json holds it
//
// The header has the magic, the version, the count and, for each section, where
// it is, how long it is and its CRC-32, then a CRC-32 of the header itself. The
// columns are checked as they are read when the file is opened. The records are
// not read until a page shows them, so each carries its own CRC-32 and is
// checked then: a damaged listing fails the request that shows it, and nothing
// else.
const (
	secIDs = iota
	secByID
	secPop
	secRecency
	secFirstSeen
	secUSD
	secFlags
	secTitle
	secAuthor
	secVocab
	secTagOff
	secTagList
	secRecOff
	secRecords
	numSections
)

const (
	magic      = "ITCHLIST"
	headerSize = 8 + 4 + 4 + 8 + 16 + 16 + numSections*24 + 4
	sectionsAt = 56
	// fixedWidth is the bytes a listing takes in the columns of fixed width: the
	// id (8), its place in the id order (4), popularity, recency and first seen
	// (8 each), the price (8), the flags (1), the title number (4) and the
	// author (8).
	fixedWidth = 8 + 4 + 8 + 8 + 8 + 8 + 1 + 4 + 8
)

type section struct {
	off, length uint64
	crc         uint32
}

// numberOf is the id as a number, and false for anything that is not the plain
// decimal form of one (so that turning it back into text gives the same text).
func numberOf(id string) (uint64, bool) {
	n, err := strconv.ParseUint(id, 10, 64)
	if err != nil || strconv.FormatUint(n, 10) != id {
		return 0, false
	}
	return n, true
}

// Write makes the file at path from n listings in popularity order, given by at
// (the listings as assets.json holds them: genre tags and page readings merged),
// priced with rates. It refuses, with ErrUnsupported, a list the format cannot
// hold, and leaves no file behind when it fails.
func Write(path string, n int, at func(i int) *models.Asset, rates money.Rates, build BuildID) error {
	parent, err := os.MkdirTemp(filepath.Dir(path), ".listings-write-")
	if err != nil {
		return fmt.Errorf("listings: %w", err)
	}
	defer os.RemoveAll(parent)
	run, err := spool.NewRunAt(parent)
	if err != nil {
		return err
	}
	defer run.Close()
	return WriteStream(path, funcSource{n: n, at: at}, rates, build, run)
}

// funcSource is a Source over listings given by position.
type funcSource struct {
	n  int
	at func(i int) *models.Asset
}

func (s funcSource) Len() int { return s.n }

func (s funcSource) Each(fn func(i int, a *models.Asset) error) error {
	for i := 0; i < s.n; i++ {
		if err := fn(i, s.at(i)); err != nil {
			return err
		}
	}
	return nil
}

// WriteStream is Write for listings that are read once, from start to end, as
// the source gives them. What it keeps in memory is a few numbers for each
// listing (the columns, the offsets and the ids, about 70 bytes) and the tag
// vocabulary; the titles, the authors' names and the records themselves go
// through files in run's folder, so memory does not grow with the length of the
// text. The file it makes holds what Write's does.
func WriteStream(path string, src Source, rates money.Rates, build BuildID, run *spool.Run) (err error) {
	n := src.Len()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("listings: %w", err)
	}
	defer func() {
		if cerr := f.Close(); err == nil && cerr != nil {
			err = cerr
		}
		if err != nil {
			os.Remove(path)
		}
	}()
	// The records are written in the one pass over the listings, and the
	// sections that depend on the whole list (the title numbers, the author
	// hashes, the id order) afterwards, so room is kept after the header for the
	// columns of fixed width, which are written last, and the records start
	// after it. The header says where every section is, so the order of the
	// sections in the file does not matter to a reader.
	fixedLen := int64(n) * fixedWidth
	if _, err := f.Seek(headerSize+fixedLen, io.SeekStart); err != nil {
		return err
	}
	w := &sectionWriter{w: spool.Wrap(f), pos: uint64(headerSize + fixedLen)}
	ids := make([]uint64, n)
	recOff := make([]uint64, n+1)
	var secs [numSections]section
	titles := &fileTitles{s: spool.NewSorter(run, "titles", sortBudget, sortFanIn)}
	bld := newBuilder(n, rates, titles)
	authors, err := newAuthorStream(run, n)
	if err != nil {
		return err
	}
	secs[secRecords] = w.begin()
	var rec []byte
	seen := 0
	err = src.Each(func(i int, a *models.Asset) error {
		if i != seen || i >= n {
			return fmt.Errorf("listings: the source gave listing %d where %d was expected", i, seen)
		}
		seen++
		id, ok := numberOf(a.GameId)
		if !ok {
			return fmt.Errorf("%w: listing %d has the id %q, which is not a plain number", ErrUnsupported, i, a.GameId)
		}
		ids[i] = id
		if err := bld.add(a); err != nil {
			return err
		}
		if err := authors.add(models.AuthorKey(a.Author)); err != nil {
			return err
		}
		recOff[i] = w.length()
		j, err := json.Marshal(a)
		if err != nil {
			return fmt.Errorf("listings: json.Marshal: %w", err)
		}
		rec = binary.LittleEndian.AppendUint32(rec[:0], crc32.ChecksumIEEE(j))
		rec = append(rec, j...)
		return w.write(rec)
	})
	if err != nil {
		authors.names.Abort()
		return err
	}
	if seen != n {
		authors.names.Abort()
		return fmt.Errorf("listings: the source has %d listings, not the %d it announced", seen, n)
	}
	recOff[n] = w.length()
	secs[secRecords] = w.end(secs[secRecords])

	byID := make([]int32, n)
	for i := range byID {
		byID[i] = int32(i)
	}
	slices.SortFunc(byID, func(a, b int32) int {
		if ids[a] != ids[b] {
			if ids[a] < ids[b] {
				return -1
			}
			return 1
		}
		return int(a - b)
	})
	for k := 1; k < n; k++ {
		if ids[byID[k]] == ids[byID[k-1]] {
			authors.names.Abort()
			return fmt.Errorf("%w: the id %d is listed twice", ErrUnsupported, ids[byID[k]])
		}
	}
	cols, err := bld.finish()
	if err != nil {
		authors.names.Abort()
		return err
	}
	collided, err := authors.settle(cols)
	if err != nil {
		return err
	}
	if collided {
		return fmt.Errorf("%w: two authors share a hash under every key tried", ErrUnsupported)
	}

	u64 := func(get func(i int) uint64) func(b []byte, i int) []byte {
		return func(b []byte, i int) []byte { return binary.LittleEndian.AppendUint64(b, get(i)) }
	}
	put := func(w *sectionWriter, k int, count int, enc func(b []byte, i int) []byte) error {
		secs[k] = w.begin()
		var buf []byte
		for i := 0; i < count; i++ {
			buf = enc(buf, i)
			if len(buf) >= 1<<16 {
				if err := w.write(buf); err != nil {
					return err
				}
				buf = buf[:0]
			}
		}
		if err := w.write(buf); err != nil {
			return err
		}
		secs[k] = w.end(secs[k])
		return nil
	}
	steps := []struct {
		k     int
		count int
		enc   func(b []byte, i int) []byte
	}{
		{secIDs, n, u64(func(i int) uint64 { return ids[i] })},
		{secByID, n, func(b []byte, i int) []byte { return binary.LittleEndian.AppendUint32(b, uint32(byID[i])) }},
		{secPop, n, u64(func(i int) uint64 { return uint64(cols.Pop[i]) })},
		{secRecency, n, u64(func(i int) uint64 { return uint64(cols.Recency[i]) })},
		{secFirstSeen, n, u64(func(i int) uint64 { return uint64(cols.FirstSeen[i]) })},
		{secUSD, n, u64(func(i int) uint64 { return math.Float64bits(cols.USD[i]) })},
		{secFlags, n, func(b []byte, i int) []byte { return append(b, cols.Flags[i]) }},
		{secTitle, n, func(b []byte, i int) []byte { return binary.LittleEndian.AppendUint32(b, uint32(cols.TitleGroup[i])) }},
		{secAuthor, n, u64(func(i int) uint64 { return cols.Author[i] })},
	}

	secs[secVocab] = w.begin()
	vocab := binary.LittleEndian.AppendUint32(nil, uint32(len(cols.TagSlugs)))
	for _, t := range cols.TagSlugs {
		if len(t) > math.MaxUint16 {
			return fmt.Errorf("%w: a tag is %d bytes long", ErrUnsupported, len(t))
		}
		vocab = binary.LittleEndian.AppendUint16(vocab, uint16(len(t)))
		vocab = append(vocab, t...)
	}
	if err := w.write(vocab); err != nil {
		return err
	}
	secs[secVocab] = w.end(secs[secVocab])

	if err := put(w, secTagOff, n+1, func(b []byte, i int) []byte { return binary.LittleEndian.AppendUint32(b, uint32(cols.TagOff[i])) }); err != nil {
		return err
	}
	if err := put(w, secTagList, len(cols.TagList), func(b []byte, i int) []byte { return binary.LittleEndian.AppendUint32(b, cols.TagList[i]) }); err != nil {
		return err
	}
	if err := put(w, secRecOff, n+1, u64(func(i int) uint64 { return recOff[i] })); err != nil {
		return err
	}
	if err := w.w.Flush(); err != nil {
		return err
	}

	// The columns of fixed width go in the room kept for them after the header.
	fixed := &sectionWriter{w: spool.WrapAt(f, headerSize), pos: headerSize}
	for _, s := range steps {
		if err := put(fixed, s.k, s.count, s.enc); err != nil {
			return err
		}
	}
	if err := fixed.w.Flush(); err != nil {
		return err
	}
	hdr := make([]byte, 0, headerSize)
	hdr = append(hdr, magic...)
	hdr = binary.LittleEndian.AppendUint32(hdr, Version)
	hdr = binary.LittleEndian.AppendUint32(hdr, 0)
	hdr = binary.LittleEndian.AppendUint64(hdr, uint64(n))
	hdr = append(hdr, cols.AuthorKey[:]...)
	hdr = append(hdr, build[:]...)
	for _, s := range secs {
		hdr = binary.LittleEndian.AppendUint64(hdr, s.off)
		hdr = binary.LittleEndian.AppendUint64(hdr, s.length)
		hdr = binary.LittleEndian.AppendUint32(hdr, s.crc)
		hdr = binary.LittleEndian.AppendUint32(hdr, 0)
	}
	hdr = binary.LittleEndian.AppendUint32(hdr, crc32.ChecksumIEEE(hdr))
	if _, err := f.WriteAt(hdr, 0); err != nil {
		return err
	}
	if err := fsync(f); err != nil {
		return err
	}
	return writeDetailsFile(detailsPathBeside(path), n, build, cols.Details)
}

// fsync is a variable so that a test can make the last step of a write fail.
var fsync = func(f *os.File) error { return f.Sync() }

// sectionWriter writes sections one after another and tracks where each starts,
// how long it is and its checksum.
type sectionWriter struct {
	w     *spool.File
	pos   uint64
	start uint64
	crc   uint32
}

func (s *sectionWriter) begin() section {
	s.start, s.crc = s.pos, 0
	return section{off: s.pos}
}

func (s *sectionWriter) length() uint64 { return s.pos - s.start }

func (s *sectionWriter) write(b []byte) error {
	if _, err := s.w.Write(b); err != nil {
		return err
	}
	s.pos += uint64(len(b))
	s.crc = crc32.Update(s.crc, crc32.IEEETable, b)
	return nil
}

func (s *sectionWriter) end(sec section) section {
	sec.length = s.pos - s.start
	sec.crc = s.crc
	return sec
}

// File is an open listings.dat: the listings' ids and where each one is, and
// the file itself to read them from. It is safe for concurrent use.
type File struct {
	f    *os.File
	n    int
	ids  []uint64
	byID []int32
	// recOff are offsets of the records inside the records section, which
	// starts at recBase.
	recOff  []uint64
	recBase int64
	build   BuildID
	// OnDamage, when set before the file is used, is told of every record Get
	// or Range left out because it is damaged. It may be called from many
	// requests at once.
	OnDamage func(pos int, err error)
	// DetailsProblem is why the details file beside listings.dat was not used,
	// nil when it was used or there is none. The listings themselves are fine.
	DetailsProblem error
}

// Open reads listings.dat at path, checks everything but the records, and
// returns the file and the columns it holds. Any problem with the file (it is
// missing, cut short, newer than this build, or has a byte that does not match
// its checksum) is an error, and the caller loads from assets.json instead. It
// reads with ReadAt and does not map the file, so a file that is damaged after
// this returns fails the read that meets it rather than the process.
func Open(path string) (*File, *Columns, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	lf, cols, err := open(f, false)
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	opened.Add(1)
	return lf, cols, nil
}

func corrupt(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrCorrupt, fmt.Sprintf(format, args...))
}

// header is what the first bytes of the file say.
type header struct {
	n     int
	key   AuthorKey
	build BuildID
	secs  [numSections]section
}

// readHeader reads and checks the header of f, and that every section lies
// inside the file.
func readHeader(f *os.File) (header, error) {
	var h header
	st, err := f.Stat()
	if err != nil {
		return h, err
	}
	size := uint64(st.Size())
	hdr := make([]byte, headerSize)
	if err := readFull(f, hdr, 0); err != nil {
		return h, corrupt("the header cannot be read: %v", err)
	}
	if string(hdr[:8]) != magic {
		return h, corrupt("not a listings file")
	}
	if v := binary.LittleEndian.Uint32(hdr[8:]); v > Version {
		return h, fmt.Errorf("%w (version %d)", ErrNewerVersion, v)
	} else if v < Version {
		return h, corrupt("version %d, an older format than this build reads", v)
	}
	if crc32.ChecksumIEEE(hdr[:headerSize-4]) != binary.LittleEndian.Uint32(hdr[headerSize-4:]) {
		return h, corrupt("the header does not match its checksum")
	}
	count := binary.LittleEndian.Uint64(hdr[16:])
	if count > math.MaxInt32-1 {
		return h, corrupt("%d listings", count)
	}
	h.n = int(count)
	copy(h.key[:], hdr[24:40])
	copy(h.build[:], hdr[40:56])
	for k := range h.secs {
		p := hdr[sectionsAt+k*24:]
		h.secs[k] = section{off: binary.LittleEndian.Uint64(p), length: binary.LittleEndian.Uint64(p[8:]), crc: binary.LittleEndian.Uint32(p[16:])}
		if h.secs[k].off > size || h.secs[k].length > size-h.secs[k].off {
			return h, corrupt("section %d is past the end of the file", k)
		}
	}
	return h, nil
}

// open reads the file's header and columns and checks their structure. With
// light set it keeps only what the checks need (ids, their order, tag and record
// offsets), not the columns the engine is built from, so that Check can run
// beside a large webserver; the checksums of every section are still checked.
func open(f *os.File, light bool) (*File, *Columns, error) {
	h, err := readHeader(f)
	if err != nil {
		return nil, nil, err
	}
	n, key, build, secs := h.n, h.key, h.build, h.secs
	for _, c := range []struct {
		k, width, count int
	}{
		{secIDs, 8, n}, {secByID, 4, n}, {secPop, 8, n}, {secRecency, 8, n}, {secFirstSeen, 8, n},
		{secUSD, 8, n}, {secFlags, 1, n}, {secTitle, 4, n}, {secAuthor, 8, n}, {secTagOff, 4, n + 1}, {secRecOff, 8, n + 1},
	} {
		if secs[c.k].length != uint64(c.width)*uint64(c.count) {
			return nil, nil, corrupt("section %d is %d bytes, not %d", c.k, secs[c.k].length, c.width*c.count)
		}
	}

	lf := &File{f: f, n: n, recBase: int64(secs[secRecords].off), build: build}
	cols := &Columns{N: n, AuthorKey: key}
	var rerr error
	read := func(k, width int, each func(i int, b []byte)) {
		if rerr != nil {
			return
		}
		rerr = scan(f, secs[k], width, each)
		if rerr != nil {
			rerr = fmt.Errorf("section %d: %w", k, rerr)
		}
	}
	// size and heavy leave the columns only the engine needs unread, but still
	// checksummed, when the caller is checking and not loading.
	size := func(n int) int {
		if light {
			return 0
		}
		return n
	}
	heavy := func(k, width int, each func(i int, b []byte)) {
		if light {
			each = func(int, []byte) {}
		}
		read(k, width, each)
	}
	lf.ids = make([]uint64, n)
	read(secIDs, 8, func(i int, b []byte) { lf.ids[i] = binary.LittleEndian.Uint64(b) })
	lf.byID = make([]int32, n)
	read(secByID, 4, func(i int, b []byte) { lf.byID[i] = int32(binary.LittleEndian.Uint32(b)) })
	cols.Pop = make([]int64, size(n))
	heavy(secPop, 8, func(i int, b []byte) { cols.Pop[i] = int64(binary.LittleEndian.Uint64(b)) })
	cols.Recency = make([]int64, size(n))
	heavy(secRecency, 8, func(i int, b []byte) { cols.Recency[i] = int64(binary.LittleEndian.Uint64(b)) })
	cols.FirstSeen = make([]int64, size(n))
	heavy(secFirstSeen, 8, func(i int, b []byte) { cols.FirstSeen[i] = int64(binary.LittleEndian.Uint64(b)) })
	cols.USD = make([]float64, size(n))
	heavy(secUSD, 8, func(i int, b []byte) { cols.USD[i] = math.Float64frombits(binary.LittleEndian.Uint64(b)) })
	cols.Flags = make([]uint8, size(n))
	heavy(secFlags, 1, func(i int, b []byte) { cols.Flags[i] = b[0] })
	cols.TitleGroup = make([]int32, size(n))
	heavy(secTitle, 4, func(i int, b []byte) { cols.TitleGroup[i] = int32(binary.LittleEndian.Uint32(b)) })
	cols.Author = make([]uint64, size(n))
	heavy(secAuthor, 8, func(i int, b []byte) { cols.Author[i] = binary.LittleEndian.Uint64(b) })
	cols.TagOff = make([]int32, n+1)
	read(secTagOff, 4, func(i int, b []byte) { cols.TagOff[i] = int32(binary.LittleEndian.Uint32(b)) })
	lf.recOff = make([]uint64, n+1)
	read(secRecOff, 8, func(i int, b []byte) { lf.recOff[i] = binary.LittleEndian.Uint64(b) })
	if rerr != nil {
		return nil, nil, rerr
	}

	tags := int(cols.TagOff[n])
	if cols.TagOff[0] != 0 || tags < 0 || secs[secTagList].length != uint64(tags)*4 {
		return nil, nil, corrupt("the tag lists do not add up")
	}
	for i := 0; i < n; i++ {
		if cols.TagOff[i+1] < cols.TagOff[i] {
			return nil, nil, corrupt("the tag offsets go backwards at listing %d", i)
		}
	}
	var maxTag uint32
	if light {
		read(secTagList, 4, func(i int, b []byte) { maxTag = max(maxTag, binary.LittleEndian.Uint32(b)) })
	} else {
		cols.TagList = make([]uint32, tags)
		read(secTagList, 4, func(i int, b []byte) { cols.TagList[i] = binary.LittleEndian.Uint32(b) })
	}
	vocab := make([]byte, secs[secVocab].length)
	if rerr == nil {
		if err := readFull(f, vocab, int64(secs[secVocab].off)); err != nil {
			rerr = corrupt("the tag vocabulary cannot be read: %v", err)
		} else if crc32.ChecksumIEEE(vocab) != secs[secVocab].crc {
			rerr = corrupt("the tag vocabulary does not match its checksum")
		}
	}
	if rerr != nil {
		return nil, nil, rerr
	}
	if len(vocab) < 4 {
		return nil, nil, corrupt("the tag vocabulary is empty")
	}
	vn := int(binary.LittleEndian.Uint32(vocab))
	p := 4
	cols.TagSlugs = make([]string, 0, min(vn, len(vocab)))
	for t := 0; t < vn; t++ {
		if p+2 > len(vocab) {
			return nil, nil, corrupt("the tag vocabulary ends early")
		}
		l := int(binary.LittleEndian.Uint16(vocab[p:]))
		p += 2
		if p+l > len(vocab) {
			return nil, nil, corrupt("the tag vocabulary ends early")
		}
		cols.TagSlugs = append(cols.TagSlugs, string(vocab[p:p+l]))
		p += l
	}
	if p != len(vocab) {
		return nil, nil, corrupt("the tag vocabulary has trailing bytes")
	}
	for _, t := range cols.TagList {
		if int(t) >= len(cols.TagSlugs) {
			return nil, nil, corrupt("a tag id is past the vocabulary")
		}
	}
	if tags > 0 && int(maxTag) >= len(cols.TagSlugs) {
		return nil, nil, corrupt("a tag id is past the vocabulary")
	}

	if lf.recOff[0] != 0 || lf.recOff[n] != secs[secRecords].length {
		return nil, nil, corrupt("the record offsets do not match the records")
	}
	for i := 0; i < n; i++ {
		if lf.recOff[i+1] < lf.recOff[i] || lf.recOff[i+1]-lf.recOff[i] < 4 {
			return nil, nil, corrupt("record %d is too short", i)
		}
	}
	for _, p := range lf.byID {
		if p < 0 || int(p) >= n {
			return nil, nil, corrupt("the id order has a position outside the listings")
		}
	}
	for k := 1; k < n; k++ {
		if lf.ids[lf.byID[k]] <= lf.ids[lf.byID[k-1]] {
			return nil, nil, corrupt("the id order is wrong at %d", k)
		}
	}
	d, derr := readDetails(detailsPathBeside(f.Name()), n, build, light)
	if derr != nil {
		lf.DetailsProblem = derr
	} else {
		cols.Details = d
	}
	return lf, cols, nil
}

// readFull fills b from offset off, and says plainly when the file ends first.
func readFull(f io.ReaderAt, b []byte, off int64) error {
	n, err := f.ReadAt(b, off)
	if n == len(b) {
		return nil
	}
	if err == nil || err == io.EOF {
		err = io.ErrUnexpectedEOF
	}
	return err
}

// scan reads section s, calls each with every value of the given width, and
// checks the section's checksum.
func scan(f io.ReaderAt, s section, width int, each func(i int, b []byte)) error {
	const chunk = 1 << 20
	buf := make([]byte, chunk-chunk%width)
	var crc uint32
	var done uint64
	i := 0
	for done < s.length {
		want := min(uint64(len(buf)), s.length-done)
		b := buf[:want]
		if err := readFull(f, b, int64(s.off+done)); err != nil {
			return corrupt("read at %d: %v", s.off+done, err)
		}
		crc = crc32.Update(crc, crc32.IEEETable, b)
		for o := 0; o < len(b); o += width {
			each(i, b[o:o+width])
			i++
		}
		done += want
	}
	if crc != s.crc {
		return corrupt("the section does not match its checksum")
	}
	return nil
}

// Close closes the file. Reads after it fail.
func (f *File) Close() error {
	closed.Add(1)
	return f.f.Close()
}

var opened, closed atomic.Int64

// Counts is how many files Open has returned and how many Close calls there have
// been, for a test that checks every file opened is closed exactly once.
func Counts() (open, close int64) { return opened.Load(), closed.Load() }

// Len is the number of listings.
func (f *File) Len() int { return f.n }

// Pos is the position of the listing with this id, and false when there is none.
func (f *File) Pos(id string) (int, bool) {
	n, ok := numberOf(id)
	if !ok {
		return 0, false
	}
	k, found := slices.BinarySearchFunc(f.byID, n, func(p int32, target uint64) int { return cmp64(f.ids[p], target) })
	if !found {
		return 0, false
	}
	return int(f.byID[k]), true
}

func cmp64(a, b uint64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// ID is the id of the listing at position p.
func (f *File) ID(p int) string { return strconv.FormatUint(f.ids[p], 10) }

// RecordOffset is where the record of the listing at position p starts in the
// file. For tests that damage a chosen listing.
func (f *File) RecordOffset(p int) int64 { return f.recBase + int64(f.recOff[p]) }

// Get reads the listings at the given positions, in that order. A listing whose
// record is damaged (its bytes do not match their checksum, are not a listing,
// or the file ends inside them) is left out and reported to OnDamage, so one bad
// record costs the page one listing and not the whole page. A failure that is
// not about one record, such as a closed file or a disk that cannot be read, is
// an error.
func (f *File) Get(pos []int32) ([]models.Asset, error) {
	out := make([]models.Asset, 0, len(pos))
	for _, p := range pos {
		var a models.Asset
		if err := f.read(int(p), &a); err != nil {
			if f.skip(int(p), err) {
				continue
			}
			return nil, err
		}
		out = append(out, a)
	}
	return out, nil
}

// Range reads the listings from position start up to but not including end,
// leaving out damaged ones as Get does.
func (f *File) Range(start, end int64) ([]models.Asset, error) {
	if start < 0 || end > int64(f.n) || end < start {
		return nil, fmt.Errorf("listings: the range %d to %d is outside the %d listings", start, end, f.n)
	}
	out := make([]models.Asset, 0, end-start)
	for p := start; p < end; p++ {
		var a models.Asset
		if err := f.read(int(p), &a); err != nil {
			if f.skip(int(p), err) {
				continue
			}
			return nil, err
		}
		out = append(out, a)
	}
	return out, nil
}

// skip reports whether err is damage to one record, which the caller leaves out,
// and tells OnDamage about it.
func (f *File) skip(p int, err error) bool {
	if !errors.Is(err, ErrCorrupt) {
		return false
	}
	if f.OnDamage != nil {
		f.OnDamage(p, err)
	}
	return true
}

// read reads the record at p. A problem with the record itself wraps ErrCorrupt.
func (f *File) read(p int, a *models.Asset) error {
	if p < 0 || p >= f.n {
		return fmt.Errorf("listings: position %d is outside the %d listings", p, f.n)
	}
	buf := make([]byte, f.recOff[p+1]-f.recOff[p])
	if err := readFull(f.f, buf, f.recBase+int64(f.recOff[p])); err != nil {
		if errors.Is(err, io.ErrUnexpectedEOF) {
			return fmt.Errorf("listings: listing %d is cut short: %w", p, ErrCorrupt)
		}
		return fmt.Errorf("listings: reading listing %d: %w", p, err)
	}
	if crc32.ChecksumIEEE(buf[4:]) != binary.LittleEndian.Uint32(buf) {
		return fmt.Errorf("listings: listing %d does not match its checksum: %w", p, ErrCorrupt)
	}
	if err := json.Unmarshal(buf[4:], a); err != nil {
		return fmt.Errorf("listings: listing %d is not a listing (%v): %w", p, err, ErrCorrupt)
	}
	return nil
}

// Build is the build id the file was written with.
func (f *File) Build() BuildID { return f.build }

// BuildID names one build of an index and of its listings.dat. BuildIndex makes
// a random one, writes it into both, and a loader that finds the two differ knows
// the file is from some other build, whatever its count says.
type BuildID [16]byte

// NewBuildID makes a random build id.
func NewBuildID() BuildID {
	var b BuildID
	if _, err := rand.Read(b[:]); err != nil {
		panic("listings: no random numbers: " + err.Error())
	}
	return b
}

// String is the id in hexadecimal, the form the index stores it in.
func (b BuildID) String() string { return hex.EncodeToString(b[:]) }

// ParseBuildID is the reverse of String; false for anything else, and for the
// all-zero id, which no build has.
func ParseBuildID(s string) (BuildID, bool) {
	var b BuildID
	raw, err := hex.DecodeString(s)
	if err != nil || len(raw) != len(b) {
		return b, false
	}
	copy(b[:], raw)
	return b, b != BuildID{}
}

// Check reads the whole file once, from start to end, and says whether every
// section and every record matches its checksum, the structure is what Open
// requires, and the records add up. It keeps the ids, tag offsets and record
// offsets and drops the rest, so unlike Open it can run beside a large
// webserver or inside the data service. It returns the build id and the number
// of listings the header names.
func Check(path string) (BuildID, int, error) {
	f, err := os.Open(path)
	if err != nil {
		return BuildID{}, 0, fmt.Errorf("listings: %w", err)
	}
	defer f.Close()
	lf, _, err := open(f, true)
	if err != nil {
		return BuildID{}, 0, err
	}
	if lf.DetailsProblem != nil {
		return BuildID{}, 0, lf.DetailsProblem
	}
	h, err := readHeader(f)
	if err != nil {
		return BuildID{}, 0, err
	}
	recs := h.secs[secRecords]
	var buf []byte
	r := bufio.NewReaderSize(io.NewSectionReader(f, int64(recs.off), int64(recs.length)), 1<<20)
	for i := 0; i < h.n; i++ {
		size := lf.recOff[i+1] - lf.recOff[i]
		if uint64(cap(buf)) < size {
			buf = make([]byte, size)
		}
		b := buf[:size]
		if _, err := io.ReadFull(r, b); err != nil {
			return BuildID{}, 0, corrupt("record %d cannot be read: %v", i, err)
		}
		if crc32.ChecksumIEEE(b[4:]) != binary.LittleEndian.Uint32(b) {
			return BuildID{}, 0, corrupt("record %d does not match its checksum", i)
		}
	}
	return h.build, h.n, nil
}
