package storage

import (
	"encoding/binary"
	"math"
	"math/bits"
	"sort"

	"itchgrep/pkg/models"
)

// DetailTable holds the details of listings by id, packed, for a publish to put
// on the listings it writes (ADR 0022). It is built from what the previous publish
// already holds and from the catalog, and a listing is looked up in it as the
// list is written, so a publish never holds more than the details themselves: some
// thirty bytes for each listing that has any, not its text.
//
// Entries are merged as they arrive. The table is a hash table of ids whose slots
// point into an arena of small records, so an entry that replaces an older one of
// its id is written over it when it fits, and costs nothing else: there are never
// two full copies of the entries, as there were when they were collected, sorted
// and then packed again. A record is compact: the choices of the fixed
// vocabularies are bit masks, and engine and license names are numbers into a
// list of the names the table has seen. A value outside the vocabularies is not
// kept, as the publish does not keep one.
//
// When two entries have the same id the one with the later read time wins, and of
// two with the same time the one added last. The previous publish goes in with time
// zero, so any read in the catalog replaces it.
type DetailTable struct {
	// Slot i is free when keys[i] is zero (no listing has id zero), else it holds
	// the listing keys[i]: its details start at offs[i]-1 in the arena (offs[i] is
	// zero when it has none) and have room for caps[i] bytes, read at at[i]; and
	// its day, when a record gave one without details (AddDate), is days[i], read
	// at dayAt[i]. A read time is in Unix seconds and is held in 32 bits, which
	// reach into the year 2106.
	keys  []uint64
	offs  []uint32
	caps  []uint8
	at    []uint32
	days  []uint16
	dayAt []uint32

	// chunks is the arena: a record never crosses a chunk, and a chunk is never
	// copied, so growing the arena does not hold it twice.
	chunks [][]byte

	// names are the engine and license names, numbered in the order they came.
	names   []string
	nameIDs map[string]uint16

	scratch     []byte
	used        int // slots in use
	withDetails int // slots that hold details
	done        bool
}

const (
	chunkBits = 20
	chunkSize = 1 << chunkBits
	// slotBytes is what a slot costs, outside the arena.
	slotBytes = 8 + 4 + 1 + 4 + 2 + 4
	// The slots are let fill to maxLoadNum/maxLoadDen before the table grows.
	maxLoadNum, maxLoadDen = 4, 5
	// maxNamesPerRecord is how many engine or license names a record holds (a
	// count of one byte, and the models limits are far below it).
	maxNamesPerRecord = 15
)

// NewDetailTable returns an empty table.
func NewDetailTable() *DetailTable { return &DetailTable{nameIDs: map[string]uint16{}} }

func clock(at int64) uint32 {
	switch {
	case at <= 0:
		return 0
	case at > math.MaxUint32:
		return math.MaxUint32
	}
	return uint32(at)
}

func (t *DetailTable) place(id uint64) int {
	return int(((id * 0x9E3779B97F4A7C15) >> 20) & uint64(len(t.keys)-1))
}

// find is the slot of id and whether it holds id; when it does not, it is the
// free slot id would take. The table must not be empty or full.
func (t *DetailTable) find(id uint64) (int, bool) {
	m := len(t.keys) - 1
	for i := t.place(id); ; i = (i + 1) & m {
		switch t.keys[i] {
		case id:
			return i, true
		case 0:
			return i, false
		}
	}
}

// slotFor is the slot of id, which it takes if the listing has none yet.
func (t *DetailTable) slotFor(id uint64) int {
	if (t.used+1)*maxLoadDen > len(t.keys)*maxLoadNum {
		t.grow()
	}
	i, ok := t.find(id)
	if !ok {
		t.keys[i] = id
		t.used++
	}
	return i
}

func (t *DetailTable) grow() {
	old := *t
	n := max(2*len(old.keys), 1024)
	t.keys, t.offs, t.caps, t.at = make([]uint64, n), make([]uint32, n), make([]uint8, n), make([]uint32, n)
	t.days, t.dayAt = make([]uint16, n), make([]uint32, n)
	for i, id := range old.keys {
		if id == 0 {
			continue
		}
		j, _ := t.find(id)
		t.keys[j], t.offs[j], t.caps[j], t.at[j], t.days[j], t.dayAt[j] = id, old.offs[i], old.caps[i], old.at[i], old.days[i], old.dayAt[i]
	}
}

// nameID is the number of an engine or license name, a new one taking the next
// number; false when the table already holds as many names as it can number.
func (t *DetailTable) nameID(name string) (uint16, bool) {
	if id, ok := t.nameIDs[name]; ok {
		return id, true
	}
	if len(t.names) >= math.MaxUint16 {
		return 0, false
	}
	id := uint16(len(t.names))
	t.names = append(t.names, name)
	t.nameIDs[name] = id
	return id, true
}

func maskOf(list []models.Facet, slugs []string) uint64 {
	var m uint64
	for _, s := range slugs {
		if i := models.FacetIndex(list, s); i >= 0 {
			m |= 1 << uint(i)
		}
	}
	return m
}

func slugsOf(list []models.Facet, m uint64) []string {
	var out []string
	for m != 0 {
		i := bits.TrailingZeros64(m)
		m &= m - 1
		if i < len(list) {
			out = append(out, list[i].Slug)
		}
	}
	return out
}

// encode appends the record of a to b.
func (t *DetailTable) encode(b []byte, a *models.Asset) []byte {
	b = binary.AppendUvarint(b, uint64(max(a.Score, 0)))
	b = binary.AppendUvarint(b, uint64(max(a.Ratings, 0)))
	b = binary.AppendUvarint(b, uint64(max(a.Dated, 0)))
	session := byte(0)
	if i := models.FacetIndex(models.Sessions, a.Session); i >= 0 {
		session = byte(i + 1)
	}
	b = append(b, session)
	b = binary.AppendUvarint(b, maskOf(models.Platforms, a.Platforms))
	b = binary.AppendUvarint(b, maskOf(models.Inputs, a.Inputs))
	b = binary.AppendUvarint(b, maskOf(models.Access, a.Access))
	b = binary.AppendUvarint(b, maskOf(models.Languages, a.Languages))
	for _, names := range [][]string{a.Engines, a.Licenses} {
		countAt := len(b)
		b = append(b, 0)
		n := 0
		for _, name := range names {
			if n == maxNamesPerRecord {
				break
			}
			if id, ok := t.nameID(name); ok {
				b = binary.AppendUvarint(b, uint64(id))
				n++
			}
		}
		b[countAt] = byte(n)
	}
	return b
}

// decode reads one record from the start of b, which may go on with others, and
// reports whether it was whole.
func (t *DetailTable) decode(b []byte, a *models.Asset) bool {
	bad := false
	uv := func() uint64 {
		v, n := binary.Uvarint(b)
		if n <= 0 {
			bad = true
			return 0
		}
		b = b[n:]
		return v
	}
	by := func() byte {
		if len(b) == 0 {
			bad = true
			return 0
		}
		c := b[0]
		b = b[1:]
		return c
	}
	a.Score, a.Ratings, a.Dated = int(uv()), int(uv()), int(uv())
	if s := int(by()); s > 0 && s <= len(models.Sessions) {
		a.Session = models.Sessions[s-1].Slug
	}
	a.Platforms = slugsOf(models.Platforms, uv())
	a.Inputs = slugsOf(models.Inputs, uv())
	a.Access = slugsOf(models.Access, uv())
	a.Languages = slugsOf(models.Languages, uv())
	for _, list := range []*[]string{&a.Engines, &a.Licenses} {
		for n := int(by()); n > 0 && !bad; n-- {
			if id := uv(); id < uint64(len(t.names)) {
				*list = append(*list, t.names[id])
			}
		}
	}
	return !bad
}

// put writes rec into the arena and returns its offset plus one.
func (t *DetailTable) put(rec []byte) (off uint32, ok bool) {
	if len(t.chunks) == 0 || len(t.chunks[len(t.chunks)-1])+len(rec) > chunkSize {
		if len(t.chunks) >= 1<<(32-chunkBits)-1 {
			return 0, false
		}
		t.chunks = append(t.chunks, make([]byte, 0, chunkSize))
	}
	c := len(t.chunks) - 1
	pos := len(t.chunks[c])
	t.chunks[c] = append(t.chunks[c], rec...)
	return (uint32(c)<<chunkBits | uint32(pos)) + 1, true
}

// record is the room of the slot's record in the arena.
func (t *DetailTable) record(i int) []byte {
	off := t.offs[i] - 1
	c, pos := off>>chunkBits, off&(chunkSize-1)
	return t.chunks[c][pos : pos+uint32(t.caps[i])]
}

// Add records the details of a for the listing with this id, read at the given
// time (Unix seconds, zero when unknown). A listing with no details is ignored.
func (t *DetailTable) Add(id uint64, at int64, a *models.Asset) {
	if id == 0 || t.done || !a.HasDetails() {
		return
	}
	i := t.slotFor(id)
	c := clock(at)
	if t.offs[i] != 0 && c < t.at[i] {
		return
	}
	rec := t.encode(t.scratch[:0], a)
	t.scratch = rec
	if len(rec) > math.MaxUint8 {
		return // not a record this code writes; the older entry, if any, stays
	}
	if t.offs[i] != 0 && len(rec) <= int(t.caps[i]) {
		room := t.record(i)
		copy(room, rec)
		clear(room[len(rec):])
		t.at[i] = c
		return
	}
	off, ok := t.put(rec)
	if !ok {
		return // the arena is full: keep what the table has
	}
	if t.offs[i] == 0 {
		t.withDetails++
	}
	t.offs[i], t.caps[i], t.at[i] = off, uint8(len(rec)), c
}

// Finish ends the adding. Add must not be called after it.
func (t *DetailTable) Finish() {
	t.scratch = nil
	t.done = true
}

// Len is how many listings the table holds details for.
func (t *DetailTable) Len() int {
	if t == nil {
		return 0
	}
	return t.withDetails
}

// arenaBytes is how much of the arena is written.
func (t *DetailTable) arenaBytes() int {
	n := 0
	for _, c := range t.chunks {
		n += len(c)
	}
	return n
}

// Bytes is about how much memory the table holds.
func (t *DetailTable) Bytes() int64 {
	if t == nil {
		return 0
	}
	return int64(len(t.chunks))*chunkSize + int64(len(t.keys))*slotBytes
}

// Apply replaces the details of a with the table's for this id and reports
// whether the table had any. A nil table has none.
func (t *DetailTable) Apply(id uint64, a *models.Asset) bool {
	if t == nil || !t.done || len(t.keys) == 0 || id == 0 {
		return false
	}
	i, ok := t.find(id)
	if !ok {
		return false
	}
	if t.offs[i] == 0 {
		if t.days[i] == 0 {
			return false
		}
		a.Dated = int(t.days[i])
		return true
	}
	var d models.Asset
	if !t.decode(t.record(i), &d) {
		return false
	}
	if d.Dated == 0 {
		d.Dated = int(t.days[i])
	}
	a.CopyDetails(d)
	return true
}

// Each calls fn with the id and details of every entry in id order.
func (t *DetailTable) Each(fn func(id uint64, d *models.Asset)) {
	if t == nil {
		return
	}
	var slots []int
	for i := range t.keys {
		if t.keys[i] != 0 && t.offs[i] != 0 {
			slots = append(slots, i)
		}
	}
	sort.Slice(slots, func(x, y int) bool { return t.keys[slots[x]] < t.keys[slots[y]] })
	for _, i := range slots {
		var d models.Asset
		if t.decode(t.record(i), &d) {
			fn(t.keys[i], &d)
		}
	}
}

// AddDate records the day of a listing that has no page details to put with it,
// read at the given time. A listing the table also has details for keeps those
// and takes the day from here only when its details give none, so a record that
// knows a date and nothing else never removes what an earlier read found.
func (t *DetailTable) AddDate(id uint64, at int64, day int) {
	if id == 0 || t.done || day <= 0 || day > models.MaxDatedDay {
		return
	}
	i := t.slotFor(id)
	c := clock(at)
	if t.days[i] != 0 && c < t.dayAt[i] {
		return
	}
	t.days[i], t.dayAt[i] = uint16(day), c
}
