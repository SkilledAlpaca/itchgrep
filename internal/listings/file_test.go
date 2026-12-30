package listings

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"math"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"itchgrep/pkg/models"
	"itchgrep/pkg/money"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var testBuild = BuildID{1, 2, 3}

// fixedKey makes every Compute in the test use one author key.
func fixedKey(t *testing.T) {
	t.Helper()
	old := newAuthorKey
	newAuthorKey = func() AuthorKey { return AuthorKey{7} }
	t.Cleanup(func() { newAuthorKey = old })
}

func sample(n int) []models.Asset {
	out := make([]models.Asset, n)
	for i := range out {
		out[i] = models.Asset{
			GameId: fmt.Sprint(1000 + i*3), Title: fmt.Sprintf("Title <%d> & \u2028", n-i), Author: []string{"Ann", "ann ", ""}[i%3],
			Description: "d" + fmt.Sprint(i), Link: "https://a.itch.io/" + fmt.Sprint(i), Tags: []string{"b", fmt.Sprint("t", i%4)},
			InvPopularity: int64(i / 2), Price: []string{"", "$2.00"}[i%2], FirstSeen: time.Unix(int64(i), 0).UTC(),
		}
		if i%5 == 0 {
			out[i].Tags = nil
		}
		if i%7 == 0 {
			out[i].Kind = models.KindGames
		}
	}
	return out
}

func writeSample(t *testing.T, assets []models.Asset) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), FileName)
	require.NoError(t, Write(path, len(assets), func(i int) *models.Asset { return &assets[i] }, money.Fallback(), testBuild))
	return path
}

func TestWhatIsWrittenReadsBackListingForListingAndColumnForColumn(t *testing.T) {
	fixedKey(t)
	assets := sample(50)
	path := writeSample(t, assets)

	f, cols, err := Open(path)
	require.NoError(t, err)
	defer f.Close()

	want := Compute(len(assets), func(i int) *models.Asset { return &assets[i] }, money.Fallback())
	assert.Equal(t, want, cols, "the columns the engine is built from are the ones computed from the listings")
	assert.Equal(t, 50, f.Len())
	all := make([]int32, 50)
	for i := range all {
		all[i] = int32(i)
	}
	got, err := f.Get(all)
	require.NoError(t, err)
	for i := range assets {
		w, _ := json.Marshal(assets[i])
		g, _ := json.Marshal(got[i])
		assert.Equal(t, string(w), string(g))
		assert.Equal(t, assets[i].Tags == nil, got[i].Tags == nil)
		assert.Equal(t, assets[i].GameId, f.ID(i))
		p, ok := f.Pos(assets[i].GameId)
		assert.True(t, ok)
		assert.Equal(t, i, p)
	}
	for _, id := range []string{"", "0", "1001", "x", "01000", "-1", "99999999999999999999999"} {
		_, ok := f.Pos(id)
		assert.False(t, ok, "%q", id)
	}
	rng, err := f.Range(10, 14)
	require.NoError(t, err)
	assert.Equal(t, got[10:14], rng)
	_, err = f.Range(10, 51)
	assert.Error(t, err)
	_, err = f.Get([]int32{50})
	assert.Error(t, err)
}

func TestAnEmptyListWritesAndOpens(t *testing.T) {
	path := writeSample(t, nil)
	f, cols, err := Open(path)
	require.NoError(t, err)
	defer f.Close()
	assert.Zero(t, f.Len())
	assert.Zero(t, cols.N)
	_, ok := f.Pos("1")
	assert.False(t, ok)
}

func TestAListTheFormatCannotHoldIsRefusedAndLeavesNoFile(t *testing.T) {
	for name, assets := range map[string][]models.Asset{
		"an id with letters":         {{GameId: "g1"}},
		"an id with a zero in front": {{GameId: "007"}},
		"an empty id":                {{GameId: ""}},
		"an id twice":                {{GameId: "5"}, {GameId: "6"}, {GameId: "5"}},
		"an id too large":            {{GameId: "99999999999999999999"}},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), FileName)
			err := Write(path, len(assets), func(i int) *models.Asset { return &assets[i] }, money.Fallback(), testBuild)
			assert.ErrorIs(t, err, ErrUnsupported)
			assert.NoFileExists(t, path)
		})
	}
}

// collideUnder makes authors collide under keys that start with a byte below
// good, and hash as they should under the others.
func collideUnder(t *testing.T, good byte) *int {
	t.Helper()
	oldHash, oldKey := authorHasher, newAuthorKey
	tries := 0
	newAuthorKey = func() AuthorKey { tries++; return AuthorKey{byte(tries)} }
	authorHasher = func(key AuthorKey) func(string) uint64 {
		if key[0] >= good {
			return oldHash(key)
		}
		return func(name string) uint64 { return uint64(len(name)) }
	}
	t.Cleanup(func() { authorHasher, newAuthorKey = oldHash, oldKey })
	return &tries
}

func TestAnAuthorCollisionPicksANewKeyAndTheFileIsStillWritten(t *testing.T) {
	tries := collideUnder(t, 3)
	assets := []models.Asset{{GameId: "1", Author: "aa"}, {GameId: "2", Author: "bb"}, {GameId: "3", Author: "aa"}}
	at := func(i int) *models.Asset { return &assets[i] }

	cols := Compute(3, at, money.Fallback())

	assert.False(t, cols.Collided)
	assert.Equal(t, AuthorKey{3}, cols.AuthorKey, "two keys collided, the third did not")
	assert.Equal(t, 3, *tries)
	assert.Equal(t, cols.Author[0], cols.Author[2], "one author, one id")
	assert.NotEqual(t, cols.Author[0], cols.Author[1], "two authors, two ids")
	assert.Equal(t, cols.Author[1], AuthorID(cols.AuthorKey, "bb"))

	path := filepath.Join(t.TempDir(), FileName)
	require.NoError(t, Write(path, 3, at, money.Fallback(), testBuild))
	f, got, err := Open(path)
	require.NoError(t, err)
	defer f.Close()
	assert.Equal(t, AuthorKey{4}, got.AuthorKey, "the file holds the key it was written with")
	assert.Equal(t, AuthorID(got.AuthorKey, "bb"), got.Author[1])
	assert.Equal(t, testBuild, f.Build())
}

func TestAuthorsWhoCollideUnderEveryKeyRefuseTheFile(t *testing.T) {
	collideUnder(t, 255)
	assets := []models.Asset{{GameId: "1", Author: "aa"}, {GameId: "2", Author: "bb"}}
	path := filepath.Join(t.TempDir(), FileName)

	err := Write(path, 2, func(i int) *models.Asset { return &assets[i] }, money.Fallback(), testBuild)

	assert.ErrorIs(t, err, ErrUnsupported)
	assert.NoFileExists(t, path)
}

// The two printable names that share an FNV-1a hash, which switched the file off
// for the whole site when that was the hash. Under a random key they are two
// authors.
func TestTwoNamesThatCollidedUnderFNVAreTwoAuthors(t *testing.T) {
	assets := []models.Asset{{GameId: "1", Author: "5dhukzzwu10td"}, {GameId: "2", Author: "3tzrcpgv4xx0c"}}
	cols := Compute(2, func(i int) *models.Asset { return &assets[i] }, money.Fallback())
	assert.False(t, cols.Collided)
	assert.NotEqual(t, cols.Author[0], cols.Author[1])
	path := writeSample(t, assets)
	f, _, err := Open(path)
	require.NoError(t, err)
	f.Close()
}

func TestTwoFilesOfTheSameListingsHaveDifferentKeys(t *testing.T) {
	assets := []models.Asset{{GameId: "1", Author: "aa"}}
	a := Compute(1, func(i int) *models.Asset { return &assets[i] }, money.Fallback())
	b := Compute(1, func(i int) *models.Asset { return &assets[i] }, money.Fallback())
	assert.NotEqual(t, a.AuthorKey, b.AuthorKey)
	assert.NotEqual(t, a.Author[0], b.Author[0])
}

// sectionBounds reads where each section is out of the header.
func sectionBounds(t *testing.T, b []byte) [numSections][2]int {
	t.Helper()
	var out [numSections][2]int
	for k := range out {
		p := b[sectionsAt+k*24:]
		out[k] = [2]int{int(binary.LittleEndian.Uint64(p)), int(binary.LittleEndian.Uint64(p[8:]))}
	}
	return out
}

func TestAByteFlippedInAnySectionIsFoundWhenTheFileIsOpenedOrTheListingRead(t *testing.T) {
	path := writeSample(t, sample(40))
	good, err := os.ReadFile(path)
	require.NoError(t, err)
	bounds := sectionBounds(t, good)

	for k, b := range bounds {
		if b[1] == 0 {
			continue
		}
		t.Run(fmt.Sprintf("section %d", k), func(t *testing.T) {
			bad := append([]byte(nil), good...)
			bad[b[0]+b[1]/2] ^= 0x01
			damaged := filepath.Join(t.TempDir(), FileName)
			require.NoError(t, os.WriteFile(damaged, bad, 0o644))

			f, _, err := Open(damaged)
			if k == secRecords {
				require.NoError(t, err, "the records are checked as they are read")
				defer f.Close()
				hit := 0
				f.OnDamage = func(int, error) { hit++ }
				for p := 0; p < 40; p++ {
					got, err := f.Get([]int32{int32(p)})
					require.NoError(t, err)
					assert.LessOrEqual(t, len(got), 1)
				}
				assert.Equal(t, 1, hit, "exactly the listing with the flipped byte")
				return
			}
			require.Error(t, err)
			assert.ErrorIs(t, err, ErrCorrupt)
		})
	}
	t.Run("the header", func(t *testing.T) {
		for _, at := range []int{0, 7, 16, 30, 45, sectionsAt + 5, headerSize - 1} {
			bad := append([]byte(nil), good...)
			bad[at] ^= 0x01
			damaged := filepath.Join(t.TempDir(), FileName)
			require.NoError(t, os.WriteFile(damaged, bad, 0o644))
			_, _, err := Open(damaged)
			assert.Error(t, err, "byte %d", at)
		}
	})
}

func TestAFileCutShortAnywhereIsAnError(t *testing.T) {
	path := writeSample(t, sample(40))
	good, err := os.ReadFile(path)
	require.NoError(t, err)

	for _, keep := range []int{0, 1, 8, headerSize - 1, headerSize, headerSize + 5, len(good) / 3, len(good) / 2, len(good) - 1} {
		cut := filepath.Join(t.TempDir(), FileName)
		require.NoError(t, os.WriteFile(cut, good[:keep], 0o644))
		f, _, err := Open(cut)
		if err == nil {
			f.Close()
		}
		assert.Error(t, err, "%d of %d bytes", keep, len(good))
	}
}

func TestAFileWithMoreAfterItsLastSectionStillOpens(t *testing.T) {
	path := writeSample(t, sample(10))
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	require.NoError(t, err)
	_, err = f.WriteString("trailing")
	require.NoError(t, err)
	require.NoError(t, f.Close())

	lf, _, err := Open(path)
	require.NoError(t, err, "the header says where every section is, and the records are checked one by one")
	lf.Close()
}

func TestANewerVersionIsNamedAsSuch(t *testing.T) {
	path := writeSample(t, sample(10))
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	binary.LittleEndian.PutUint32(b[8:], Version+1)
	binary.LittleEndian.PutUint32(b[headerSize-4:], crc32.ChecksumIEEE(b[:headerSize-4]))
	require.NoError(t, os.WriteFile(path, b, 0o644))

	_, _, err = Open(path)

	assert.ErrorIs(t, err, ErrNewerVersion)
}

func TestAMissingFileIsNotExist(t *testing.T) {
	_, _, err := Open(filepath.Join(t.TempDir(), FileName))
	assert.ErrorIs(t, err, os.ErrNotExist)
}

func TestAnExistingFileIsNeverOverwritten(t *testing.T) {
	path := writeSample(t, sample(3))
	assets := sample(3)
	err := Write(path, 3, func(i int) *models.Asset { return &assets[i] }, money.Fallback(), testBuild)
	assert.Error(t, err)
	assert.FileExists(t, path, "the failed write must not remove the file that was there")
}

// patched is a good file with edit applied to it, then every section's checksum
// and the header's made right again, so that what Open finds is the structural
// check and not a checksum.
func patched(t *testing.T, edit func(b []byte, sec [numSections][2]int)) string {
	t.Helper()
	path := writeSample(t, sample(40))
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	edit(b, sectionBounds(t, b))
	refix(b)
	out := filepath.Join(t.TempDir(), FileName)
	require.NoError(t, os.WriteFile(out, b, 0o644))
	return out
}

func refix(b []byte) {
	for k := 0; k < numSections; k++ {
		p := b[sectionsAt+k*24:]
		off, n := binary.LittleEndian.Uint64(p), binary.LittleEndian.Uint64(p[8:])
		if off <= uint64(len(b)) && n <= uint64(len(b))-off {
			binary.LittleEndian.PutUint32(p[16:], crc32.ChecksumIEEE(b[off:off+n]))
		}
	}
	binary.LittleEndian.PutUint32(b[headerSize-4:], crc32.ChecksumIEEE(b[:headerSize-4]))
}

func TestEveryStructuralCheckInOpenCatchesItsOwnDamage(t *testing.T) {
	put64 := func(b []byte, at int, v uint64) { binary.LittleEndian.PutUint64(b[at:], v) }
	put32 := func(b []byte, at int, v uint32) { binary.LittleEndian.PutUint32(b[at:], v) }
	for name, c := range map[string]struct {
		edit func(b []byte, sec [numSections][2]int)
		want string
	}{
		"a section past the end of the file": {func(b []byte, sec [numSections][2]int) {
			put64(b, sectionsAt+secPop*24, uint64(len(b)))
		}, "past the end"},
		"a section whose length is not its count": {func(b []byte, sec [numSections][2]int) {
			put64(b, sectionsAt+secIDs*24+8, uint64(sec[secIDs][1]-8))
		}, "bytes, not"},
		"tag offsets that go backwards": {func(b []byte, sec [numSections][2]int) {
			put32(b, sec[secTagOff][0]+4*3, 0)
			put32(b, sec[secTagOff][0]+4*2, 5)
		}, "go backwards"},
		"tag offsets that do not start at zero": {func(b []byte, sec [numSections][2]int) {
			put32(b, sec[secTagOff][0], 1)
		}, "do not add up"},
		"a tag list shorter than its offsets say": {func(b []byte, sec [numSections][2]int) {
			put64(b, sectionsAt+secTagList*24+8, uint64(sec[secTagList][1]-4))
		}, "do not add up"},
		"a tag id past the vocabulary": {func(b []byte, sec [numSections][2]int) {
			put32(b, sec[secTagList][0], 99999)
		}, "past the vocabulary"},
		"record offsets that end short of the records": {func(b []byte, sec [numSections][2]int) {
			put64(b, sec[secRecOff][0]+8*40, 5)
		}, "do not match the records"},
		"a record too short for its checksum": {func(b []byte, sec [numSections][2]int) {
			at := sec[secRecOff][0] + 8*10
			put64(b, at, binary.LittleEndian.Uint64(b[at+8:])-2)
		}, "too short"},
		"record offsets that go backwards": {func(b []byte, sec [numSections][2]int) {
			at := sec[secRecOff][0] + 8*10
			put64(b, at, binary.LittleEndian.Uint64(b[at+8:])+50)
		}, "too short"},
		"a record offset so large that adding to it wraps": {func(b []byte, sec [numSections][2]int) {
			put64(b, sec[secRecOff][0]+8*10, math.MaxUint64-1)
		}, "too short"},
		"ids that are not in order": {func(b []byte, sec [numSections][2]int) {
			at := sec[secByID][0]
			x, y := binary.LittleEndian.Uint32(b[at:]), binary.LittleEndian.Uint32(b[at+4:])
			put32(b, at, y)
			put32(b, at+4, x)
		}, "id order is wrong"},
		"an id position outside the listings": {func(b []byte, sec [numSections][2]int) {
			put32(b, sec[secByID][0], 4000)
		}, "outside the listings"},
	} {
		t.Run(name, func(t *testing.T) {
			f, _, err := Open(patched(t, c.edit))
			if err == nil {
				f.Close()
			}
			require.Error(t, err)
			assert.ErrorIs(t, err, ErrCorrupt)
			assert.Contains(t, err.Error(), c.want)
			_, _, cerr := Check(patched(t, c.edit))
			assert.Error(t, cerr, "the streaming check finds it too")
		})
	}
}

func TestACheckOfAGoodFileSaysWhichBuildAndHowMany(t *testing.T) {
	path := writeSample(t, sample(40))
	id, n, err := Check(path)
	require.NoError(t, err)
	assert.Equal(t, testBuild, id)
	assert.Equal(t, 40, n)
}

func TestACheckFindsAFlippedByteInAnySectionAndAnyRecord(t *testing.T) {
	path := writeSample(t, sample(40))
	good, err := os.ReadFile(path)
	require.NoError(t, err)
	for k, b := range sectionBounds(t, good) {
		for _, at := range []int{b[0], b[0] + b[1]/2, b[0] + b[1] - 1} {
			if b[1] == 0 {
				continue
			}
			bad := append([]byte(nil), good...)
			bad[at] ^= 1
			damaged := filepath.Join(t.TempDir(), FileName)
			require.NoError(t, os.WriteFile(damaged, bad, 0o644))
			_, _, err := Check(damaged)
			assert.Error(t, err, "section %d byte %d", k, at)
		}
	}
	_, _, err = Check(filepath.Join(t.TempDir(), FileName))
	assert.ErrorIs(t, err, os.ErrNotExist)
	cut := filepath.Join(t.TempDir(), FileName)
	require.NoError(t, os.WriteFile(cut, good[:len(good)-3], 0o644))
	_, _, err = Check(cut)
	assert.Error(t, err)
}

func TestAVersionOneFileIsAnOlderFormatNotAGuess(t *testing.T) {
	path := writeSample(t, sample(10))
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	binary.LittleEndian.PutUint32(b[8:], 1)
	binary.LittleEndian.PutUint32(b[headerSize-4:], crc32.ChecksumIEEE(b[:headerSize-4]))
	require.NoError(t, os.WriteFile(path, b, 0o644))
	_, _, err = Open(path)
	assert.ErrorIs(t, err, ErrCorrupt)
}

func TestADamagedRecordIsLeftOutAndReportedAndTheRestIsServed(t *testing.T) {
	assets := sample(30)
	path := writeSample(t, assets)
	f, _, err := Open(path)
	require.NoError(t, err)
	var told []int
	f.OnDamage = func(pos int, err error) {
		assert.ErrorIs(t, err, ErrCorrupt)
		told = append(told, pos)
	}
	at := f.RecordOffset(7) + 10
	f.Close()
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	b[at] ^= 1
	require.NoError(t, os.WriteFile(path, b, 0o644))
	f, _, err = Open(path)
	require.NoError(t, err)
	defer f.Close()
	f.OnDamage = func(pos int, err error) { told = append(told, pos) }

	got, err := f.Range(5, 10)
	require.NoError(t, err)
	assert.Len(t, got, 4)
	for _, a := range got {
		assert.NotEqual(t, assets[7].GameId, a.GameId)
	}
	got, err = f.Get([]int32{6, 7, 8})
	require.NoError(t, err)
	assert.Len(t, got, 2)
	assert.Equal(t, []int{7, 7}, told)

	f.Close()
	_, err = f.Get([]int32{1})
	assert.Error(t, err, "a closed file is an error for the whole page, not a left-out listing")
	assert.False(t, errors.Is(err, ErrCorrupt))
}

func TestARecordCutShortByAFileThatShrankIsLeftOutToo(t *testing.T) {
	path := writeSample(t, sample(30))
	f, _, err := Open(path)
	require.NoError(t, err)
	defer f.Close()
	var told atomic.Int32
	f.OnDamage = func(int, error) { told.Add(1) }
	require.NoError(t, os.Truncate(path, f.RecordOffset(29)+2))

	got, err := f.Get([]int32{28, 29})
	require.NoError(t, err)
	assert.Len(t, got, 1)
	assert.EqualValues(t, 1, told.Load())
}

func TestAWriteThatFailsLastLeavesNoFileAndSaysSo(t *testing.T) {
	old := fsync
	fsync = func(*os.File) error { return errors.New("disk full") }
	t.Cleanup(func() { fsync = old })
	assets := sample(10)
	path := filepath.Join(t.TempDir(), FileName)

	err := Write(path, 10, func(i int) *models.Asset { return &assets[i] }, money.Fallback(), testBuild)

	require.ErrorContains(t, err, "disk full")
	assert.NoFileExists(t, path, "a partial listings.dat must not be left to be published")
}

func TestBuildIDsRoundTripAsText(t *testing.T) {
	b := NewBuildID()
	got, ok := ParseBuildID(b.String())
	assert.True(t, ok)
	assert.Equal(t, b, got)
	for _, bad := range []string{"", "zz", "00", b.String() + "00", "00000000000000000000000000000000"} {
		_, ok := ParseBuildID(bad)
		assert.False(t, ok, "%q", bad)
	}
}
