package storage

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"itchgrep/internal/listings"
	"itchgrep/internal/spool"
	"itchgrep/pkg/models"
	"itchgrep/pkg/money"

	"github.com/blevesearch/bleve/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// varied is a list with what the old, in-memory code had to get right: ties in
// popularity, a tag repeated, ids that are odd (leading zeros, very large),
// text in other scripts and very long, bytes that are not UTF-8, empty fields,
// games with and without a Kind, and a nil tag list beside an empty one.
func varied(n int) []models.Asset {
	out := make([]models.Asset, n)
	for i := range out {
		out[i] = models.Asset{
			GameId:        fmt.Sprint(100 + i*13),
			Title:         []string{"Zebra", "zebra ", "Ärger", "日本語のゲーム", "", "a\xffb", strings.Repeat("long ", 300)}[i%7],
			Author:        []string{"Ann", "ann ", "Δημήτρης", "", "bad\xfe"}[i%5],
			Description:   strings.Repeat("é日\u2028<&>", i%40),
			Link:          fmt.Sprintf("https://a%d.itch.io/g-%d", i%9, i),
			ThumbUrl:      []string{"", "https://img.itch.zone/x.png"}[i%2],
			Price:         []string{"", "$2.00", "9.97€"}[i%3],
			Tags:          []string{"b", "a", "b", fmt.Sprint("t", i%6)},
			InvPopularity: int64((i / 3) % 5),
			Genre:         []string{"", "Action", "Puzzle"}[i%3],
			FirstSeen:     time.Date(2024, 1, 1+i%28, 3, 4, 5, 6, time.UTC),
		}
		switch i % 6 {
		case 0:
			out[i].Tags = nil
		case 1:
			out[i].Tags = []string{}
		}
		if i%2 == 0 {
			out[i].Kind = models.KindGames
		}
		if i%11 == 0 {
			out[i].PayWhatYouWant = true
			out[i].InvRecency = 77
		}
	}
	out[3].GameId = "0099"
	out[4].GameId = "99999999999999999999"
	return out
}

func TestEveryFieldOfAnAssetSurvivesTheSpoolCodec(t *testing.T) {
	filled := models.Asset{}
	v := reflect.ValueOf(&filled).Elem()
	for i := 0; i < v.NumField(); i++ {
		f := v.Field(i)
		switch f.Kind() {
		case reflect.String:
			f.SetString("s" + v.Type().Field(i).Name + "\xff")
		case reflect.Int, reflect.Int32, reflect.Int64:
			f.SetInt(int64(i + 1))
		case reflect.Uint, reflect.Uint32, reflect.Uint64:
			f.SetUint(uint64(i + 1))
		case reflect.Float32, reflect.Float64:
			f.SetFloat(float64(i) + 0.5)
		case reflect.Bool:
			f.SetBool(true)
		case reflect.Slice:
			if f.Type().Elem().Kind() == reflect.String {
				f.Set(reflect.ValueOf([]string{"x", "", "y\xff"}))
			} else {
				t.Fatalf("field %s of type %s is not covered by the spool codec test; add it here and to the codec", v.Type().Field(i).Name, f.Type())
			}
		case reflect.Struct:
			if f.Type() == reflect.TypeOf(time.Time{}) {
				f.Set(reflect.ValueOf(time.Date(2025, 5, 6, 7, 8, 9, 10, time.UTC)))
			} else {
				t.Fatalf("field %s of type %s is not covered by the spool codec test", v.Type().Field(i).Name, f.Type())
			}
		default:
			t.Fatalf("field %s of kind %s is not covered by the spool codec test", v.Type().Field(i).Name, f.Kind())
		}
	}
	for _, a := range []models.Asset{filled, {}, {Tags: []string{}}, {Tags: nil, Title: "t"}} {
		var got models.Asset
		require.NoError(t, DecodeAsset(EncodeAsset(nil, &a), &got))
		assert.Equal(t, a, got)
	}
}

func TestPutAssetsFromWritesTheFileThatTheInMemoryFormWrites(t *testing.T) {
	assets := varied(300)
	t.Setenv("DATA_DIR", t.TempDir())

	// What PutAssets wrote before it was streamed: the genre as a tag, the page
	// readings merged, and the whole list marshaled at once.
	want := append([]models.Asset(nil), assets...)
	for i := range want {
		want[i] = want[i].WithGenreTag()
	}
	models.MergeGameTags(want, GetGameTags(), GamesVocabulary())
	wantBytes, err := json.Marshal(want)
	require.NoError(t, err)

	require.NoError(t, PutAssets(assets))
	got, err := os.ReadFile(filepath.Join(Dir(), DataFileName))
	require.NoError(t, err)
	assert.Equal(t, string(wantBytes), string(got), "PutAssets")

	file := spooled(t, assets)
	require.NoError(t, PutAssetsFrom(file))
	got, err = os.ReadFile(filepath.Join(Dir(), DataFileName))
	require.NoError(t, err)
	assert.Equal(t, string(wantBytes), string(got), "PutAssetsFrom a spool file")
}

func TestPutAssetsFromMergesTheStoredPageReadingsAsThePutAssetsDoes(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	require.NoError(t, PutTags([]models.Tag{{Slug: "pixel-art", Catalog: models.KindGames}, {Slug: "b", Catalog: models.KindGames}}))
	f := models.NewGameTagFile()
	for i := 0; i < 40; i += 3 {
		f.Games[fmt.Sprint(100+i*13)] = models.GameTagReading{Slugs: "pixel-art b", Outcome: models.GameTagOK}
	}
	require.NoError(t, PutGameTags(f))
	assets := varied(60)

	require.NoError(t, PutAssets(assets))
	want, err := os.ReadFile(filepath.Join(Dir(), DataFileName))
	require.NoError(t, err)
	require.Contains(t, string(want), "pixel-art")

	require.NoError(t, PutAssetsFrom(spooled(t, assets)))
	got, err := os.ReadFile(filepath.Join(Dir(), DataFileName))
	require.NoError(t, err)
	assert.Equal(t, string(want), string(got))
}

func spooled(t *testing.T, assets []models.Asset) *AssetFile {
	t.Helper()
	w, err := NewAssetFileWriter(filepath.Join(t.TempDir(), "list"))
	require.NoError(t, err)
	for i := range assets {
		require.NoError(t, w.Add(&assets[i]))
	}
	f, err := w.Finish()
	require.NoError(t, err)
	t.Cleanup(func() { f.Close() })
	return f
}

func TestStreamAssetsGivesWhatGetAssetsGives(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	require.NoError(t, PutAssets(varied(120)))
	want, err := GetAssets()
	require.NoError(t, err)
	var got []models.Asset
	require.NoError(t, StreamAssets(func(a *models.Asset) error { got = append(got, *a); return nil }))
	assert.Equal(t, want, got)

	stop := errors.New("stop")
	n := 0
	err = StreamAssets(func(*models.Asset) error { n++; return stop })
	assert.ErrorIs(t, err, stop)
	assert.Equal(t, 1, n)
}

// indexContent is what an index and its listings hold, without what is chosen at
// random for each build (the build id, the author key).
func indexContent(t *testing.T, dir string) (docs map[string]string, cols listings.Columns, records []string) {
	t.Helper()
	idx, err := bleve.Open(dir)
	require.NoError(t, err)
	defer idx.Close()
	docs = map[string]string{}
	q := bleve.NewMatchAllQuery()
	req := bleve.NewSearchRequestOptions(q, 100000, 0, false)
	req.Fields = []string{"*"}
	res, err := idx.Search(req)
	require.NoError(t, err)
	for _, h := range res.Hits {
		b, _ := json.Marshal(h.Fields)
		docs[h.ID] = string(b)
	}
	f, c, err := listings.Open(filepath.Join(dir, listings.FileName))
	require.NoError(t, err)
	defer f.Close()
	cols = *c
	cols.AuthorKey = listings.AuthorKey{}
	cols.Author = nil
	all := make([]int32, f.Len())
	for i := range all {
		all[i] = int32(i)
	}
	got, err := f.Get(all)
	require.NoError(t, err)
	for _, a := range got {
		b, _ := json.Marshal(a)
		records = append(records, string(b))
	}
	return docs, cols, records
}

func TestBuildIndexFromASpoolFileHoldsWhatBuildIndexOfTheSliceHolds(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	assets := varied(400)
	// Ids the listings file cannot hold leave it out (a test of its own); here
	// the ids are ones it holds, large and small.
	assets[3].GameId, assets[4].GameId = "1", "4294967295"

	_, err := BuildIndex(assets, money.Fallback())
	require.NoError(t, err)
	wantDocs, wantCols, wantRecords := indexContent(t, StagingIndexPath())

	_, err = BuildIndexFrom(spooled(t, assets), money.Fallback())
	require.NoError(t, err)
	gotDocs, gotCols, gotRecords := indexContent(t, StagingIndexPath())

	assert.Equal(t, wantDocs, gotDocs)
	assert.Equal(t, wantCols, gotCols)
	assert.Equal(t, wantRecords, gotRecords)
	assert.Len(t, gotRecords, 400)
}

func TestTheSpoolFolderIsEmptyAfterABuildAndAfterAFailedOne(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	_, err := BuildIndex(varied(50), money.Fallback())
	require.NoError(t, err)
	assertSpoolEmpty(t)

	bad := varied(50)
	bad[7].GameId = "not-a-number"
	_, err = BuildIndex(bad, money.Fallback())
	require.NoError(t, err, "a list the listings file cannot hold is still indexed")
	assertSpoolEmpty(t)

	_, err = BuildIndexFrom(failingSource{SliceSource(varied(50)), 20}, money.Fallback())
	require.Error(t, err)
	assertSpoolEmpty(t)
}

type failingSource struct {
	AssetSource
	at int
}

func (f failingSource) Each(fn func(int, *models.Asset) error) error {
	return f.AssetSource.Each(func(i int, a *models.Asset) error {
		if i == f.at {
			return errors.New("the source failed")
		}
		return fn(i, a)
	})
}

func assertSpoolEmpty(t *testing.T) {
	t.Helper()
	entries, err := os.ReadDir(spool.Root(Dir()))
	if os.IsNotExist(err) {
		return
	}
	require.NoError(t, err)
	var names []string
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".lock") {
			names = append(names, e.Name())
		}
	}
	assert.Empty(t, names, "the temporary files were removed")
}

func TestCleanSpoolRemovesTheFilesOfADeadRunAndKeepsThoseOfALiveOne(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	live, err := NewSpoolRun()
	require.NoError(t, err)
	defer live.Close()
	require.NoError(t, os.WriteFile(live.Path("x"), []byte("live"), 0o644))

	dead := filepath.Join(spool.Root(Dir()), "run-999999-1")
	require.NoError(t, os.MkdirAll(dead, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dead, "junk"), make([]byte, 1000), 0o644))
	require.NoError(t, os.WriteFile(dead+".lock", nil, 0o644))

	assert.Equal(t, 1, CleanSpool())
	assert.NoDirExists(t, dead)
	assert.FileExists(t, live.Path("x"), "a run that is still going is left alone")
}

func TestABuildWithTooLittleFreeSpaceRefusesBeforeItTouchesAnything(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	require.NoError(t, PutAssets(varied(10)))
	restore := spool.SetFreeBytesForTest(func(string) (uint64, error) { return 1 << 20, nil })
	defer restore()

	err := CheckSpoolSpace(1<<30, "the test")
	require.ErrorIs(t, err, spool.ErrNoSpace)
	assert.Contains(t, err.Error(), "the test")
	err = CheckBuildSpace(1<<30, "the test")
	require.ErrorIs(t, err, spool.ErrNoSpace)

	restore()
	restore = spool.SetFreeBytesForTest(func(string) (uint64, error) { return 1 << 40, nil })
	defer restore()
	assert.NoError(t, CheckSpoolSpace(1<<30, "the test"))
	assert.NoError(t, CheckBuildSpace(1<<30, "the test"))
}
