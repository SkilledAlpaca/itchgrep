package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"itchgrep/internal/storage"
	"itchgrep/pkg/models"

	"github.com/stretchr/testify/require"
)

// TestMergeMemory measures what a games publish holds in memory, up to the point
// where the index build starts, with a full catalog scan behind it: a published
// dataset that already holds N scanned games and a catalog that holds N records
// (ADR 0017). It runs only when ITCHGREP_MERGE_MEMORY is set to N, for example
// 2200000, and takes minutes and several GB of disk. The data is built in one
// child process and measured in another, so the numbers are the publish's own and
// not the generator's. MERGE_MEM_DIR names the data directory (kept between runs).
func TestMergeMemory(t *testing.T) {
	n, _ := strconv.Atoi(os.Getenv("ITCHGREP_MERGE_MEMORY"))
	if n <= 0 {
		t.Skip("set ITCHGREP_MERGE_MEMORY to the number of scanned games to measure")
	}
	dir := os.Getenv("MERGE_MEM_DIR")
	if dir == "" {
		dir = filepath.Join(os.TempDir(), "merge-mem-data")
	}
	switch os.Getenv("MERGE_MEM_PHASE") {
	case "gen":
		generateMergeData(t, dir, n)
		return
	case "measure":
		measureMerge(t, dir)
		return
	case "details":
		measureDetails(t, dir)
		return
	case "getassets":
		os.Setenv("DATA_DIR", dir)
		all, err := storage.GetAssets()
		require.NoError(t, err)
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		fmt.Printf("MERGE-MEMORY storage.GetAssets alone: %d assets, peak RSS %d MiB, live after GC %d MiB, heap in use %d MiB\n", len(all), peakRSSKiB()>>10, m.HeapAlloc>>20, m.HeapInuse>>20)
		return
	}
	run := func(phase string) string {
		cmd := exec.Command(os.Args[0], "-test.run=^TestMergeMemory$", "-test.v", "-test.timeout=90m")
		cmd.Env = append(os.Environ(), "MERGE_MEM_PHASE="+phase, "MERGE_MEM_DIR="+dir)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
		return string(out)
	}
	if _, err := os.Stat(filepath.Join(dir, "generated")); errors.Is(err, os.ErrNotExist) {
		run("gen")
	}
	for _, phase := range []string{"getassets", "details", "measure"} {
		for _, line := range strings.Split(run(phase), "\n") {
			if strings.HasPrefix(line, "MERGE-MEMORY") {
				t.Log(line)
			}
		}
	}
}

func generateMergeData(t *testing.T, dir string, scanned int) {
	require.NoError(t, os.MkdirAll(dir, 0o755))
	old, err := os.ReadDir(dir)
	require.NoError(t, err)
	for _, e := range old {
		require.NoError(t, os.RemoveAll(filepath.Join(dir, e.Name())))
	}
	os.Setenv("DATA_DIR", dir)
	storage.CatalogMinFirstGenLinks = 1

	f, err := os.Create(filepath.Join(dir, storage.DataFileName))
	require.NoError(t, err)
	w := bufio.NewWriterSize(f, 1<<20)
	w.WriteString("[")
	first := true
	put := func(a models.Asset) {
		raw, err := json.Marshal(a)
		require.NoError(t, err)
		if !first {
			w.WriteString(",")
		}
		first = false
		w.Write(raw)
	}
	for i := 0; i < 30000; i++ {
		put(models.Asset{GameId: strconv.Itoa(10_000_000 + i), Title: "Asset " + strconv.Itoa(i), Author: "author" + strconv.Itoa(i%900), Link: fmt.Sprintf("https://a%d.itch.io/asset-%d", i%900, i), InvPopularity: int64(i + 1), Price: "$5.00"})
	}
	for i := 0; i < 92000; i++ {
		put(models.Asset{GameId: strconv.Itoa(20_000_000 + i), Title: "Game " + strconv.Itoa(i), Author: "dev" + strconv.Itoa(i%900), Link: fmt.Sprintf("https://dev%d.itch.io/game-%d", i%900, i), Kind: models.KindGames, InvPopularity: int64(i + 1), Tags: []string{"action", "pixel-art", "puzzle"}})
	}
	for i := 0; i < scanned; i++ {
		put(scannedAsset(i))
	}
	w.WriteString("]")
	require.NoError(t, w.Flush())
	require.NoError(t, f.Close())

	const chunk = 20000
	for from := 0; from < scanned; from += chunk {
		to := min(from+chunk, scanned)
		links := make([]string, 0, to-from)
		for i := from; i < to; i++ {
			links = append(links, scannedLink(i))
		}
		require.NoError(t, storage.WithCatalog(func(c *storage.Catalog) error {
			if _, err := c.AddLinks(links, 1); err != nil {
				return err
			}
			results := make([]storage.CatalogResult, 0, len(links))
			for i := from; i < to; i++ {
				results = append(results, storage.CatalogResult{Link: scannedLink(i), Rec: scannedRecord(i)})
			}
			return c.SaveResults(results)
		}))
	}
	require.NoError(t, storage.WithCatalog(func(c *storage.Catalog) error {
		_, err := c.FinishSitemap(1, scanned, true, time.Now())
		return err
	}))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "generated"), []byte("x"), 0o644))
}

func scannedLink(i int) string {
	return fmt.Sprintf("https://maker%d.itch.io/scanned-game-%d", i%40000, i)
}

func scannedEngine(i int) string { return fmt.Sprintf("Engine %d", i%90) }

func scannedRecord(i int) storage.CatalogRecord {
	r := storage.CatalogRecord{
		ID: strconv.Itoa(100_000_000 + i), Title: "Scanned game number " + strconv.Itoa(i),
		Author: "maker" + strconv.Itoa(i%40000), Description: "A short description of scanned game number " + strconv.Itoa(i) + ", about two hundred characters of text so the record is a realistic size. Lorem ipsum dolor sit amet, consectetur adipiscing elit, sed do eiusmod tempor incididunt ut labore.",
		Thumb: "https://img.itch.zone/aW1nLzEyMzQ1Ng==/508x254%23b/AbCdEf" + strconv.Itoa(i%97) + ".png", Price: []string{"", "$2.00", "$5.00", "$9.99"}[i%4],
		Category: "games", Genre: []string{"Action", "Puzzle", "Platformer", "Role Playing"}[i%4],
		Slugs:   strings.Join([]string{"tag-" + strconv.Itoa(i%300), "tag-" + strconv.Itoa((i/7)%300), "tag-" + strconv.Itoa((i/13)%300), "pixel-art", "action", "2d"}, " "),
		Ratings: (i * 7919) % 400, At: 1_700_000_000, Outcome: storage.CatalogOK, Source: storage.CatalogSourcePage,
	}
	// Every record has page details, as a full details scan leaves them, so the
	// measurement includes the details table of a publish (ADR 0022).
	r.Details, r.Score, r.Platforms, r.Engine = storage.CatalogDetailsVersion, 10+(i*7)%41, "Windows,Linux,HTML5", scannedEngine(i)
	r.License, r.Session, r.Languages = []string{"", "MIT License", "Creative Commons Zero v1.0 Universal"}[i%3], "A few minutes", "English,French"
	r.Inputs, r.Accessibility, r.Published = "Keyboard,Mouse", "Subtitles", 1_600_000_000+int64(i%1000)*86400
	return r
}

func scannedAsset(i int) models.Asset {
	r := scannedRecord(i)
	return models.Asset{
		GameId: r.ID, Title: r.Title, Author: r.Author, Description: r.Description, Link: scannedLink(i), ThumbUrl: r.Thumb, Price: r.Price,
		Tags: strings.Fields(r.Slugs), Kind: models.KindGames, Genre: r.Genre, InvPopularity: unrankedPopularityFor(r.Ratings),
		// The details the published list already holds, as an earlier publish put
		// them: the same listing is in the catalog as well.
		Score: r.Score, Ratings: r.Ratings, Session: "minutes", Platforms: []string{"windows", "linux", "web"},
		Engines: []string{scannedEngine(i)}, Inputs: []string{"keyboard", "mouse"}, Languages: []string{"en", "fr"}, Access: []string{"subtitles"},
		Dated: models.DatedDay(r.Published, time.Now()),
	}
}

// measureMerge runs the games publish up to the index build and prints the
// numbers a deployment cares about: the largest the Go heap got, the largest the
// process got (VmHWM, the peak resident size), and what stayed live.
func measureMerge(t *testing.T, dir string) {
	os.Setenv("DATA_DIR", dir)
	var mu sync.Mutex
	var peakInuse, peakAlloc uint64
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		var m runtime.MemStats
		for {
			runtime.ReadMemStats(&m)
			mu.Lock()
			peakInuse, peakAlloc = max(peakInuse, m.HeapInuse), max(peakAlloc, m.HeapAlloc)
			mu.Unlock()
			select {
			case <-stop:
				return
			case <-time.After(20 * time.Millisecond):
			}
		}
	}()

	stopBuild := errors.New("stopped before the index build")
	beforeBuildIndex = func() error {
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		mu.Lock()
		peakInuse, peakAlloc = max(peakInuse, m.HeapInuse), max(peakAlloc, m.HeapAlloc)
		mu.Unlock()
		runtime.GC()
		var live runtime.MemStats
		runtime.ReadMemStats(&live)
		fmt.Printf("MERGE-MEMORY peak heap in use %d MiB, peak heap allocated %d MiB, live after GC at the build %d MiB, peak RSS %d MiB\n",
			peakInuse>>20, peakAlloc>>20, live.HeapAlloc>>20, peakRSSKiB()>>10)
		return stopBuild
	}
	defer func() { beforeBuildIndex = nil }()

	fresh := make([]models.Asset, 0, 90000)
	for i := 0; i < 90000; i++ {
		fresh = append(fresh, models.Asset{GameId: strconv.Itoa(20_000_000 + i), Title: "Game " + strconv.Itoa(i), Kind: models.KindGames, InvPopularity: int64(i + 1)})
	}
	_, err := publishGames(gamesResult{games: fresh, totalGames: 100000, pages: 100})
	close(stop)
	<-done
	if !errors.Is(err, stopBuild) {
		t.Fatalf("expected the publish to stop at the hook, got %v", err)
	}
}

// measureDetails builds the details table of a publish alone, from the published
// list and the catalog, and prints the largest the Go heap got while it was built,
// what the table keeps live, and the peak size of the process.
func measureDetails(t *testing.T, dir string) {
	os.Setenv("DATA_DIR", dir)
	runtime.GC()
	var base runtime.MemStats
	runtime.ReadMemStats(&base)
	var mu sync.Mutex
	var peak uint64
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		var m runtime.MemStats
		for {
			runtime.ReadMemStats(&m)
			mu.Lock()
			peak = max(peak, m.HeapInuse)
			mu.Unlock()
			select {
			case <-stop:
				return
			case <-time.After(10 * time.Millisecond):
			}
		}
	}()
	table, err := buildDetailTable()
	close(stop)
	<-done
	require.NoError(t, err)
	runtime.GC()
	var live runtime.MemStats
	runtime.ReadMemStats(&live)
	fmt.Printf("MERGE-MEMORY details table of %d listings: peak heap in use %d MiB (before it %d MiB), live after GC %d MiB, peak RSS %d MiB\n",
		table.Len(), peak>>20, base.HeapInuse>>20, live.HeapAlloc>>20, peakRSSKiB()>>10)
}

// peakRSSKiB is the process's peak resident set size, from /proc.
func peakRSSKiB() uint64 {
	raw, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "VmHWM:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				n, _ := strconv.ParseUint(fields[1], 10, 64)
				return n
			}
		}
	}
	return 0
}
