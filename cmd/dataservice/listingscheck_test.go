package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"itchgrep/internal/listings"
	"itchgrep/internal/logging"
	"itchgrep/internal/storage"
	"itchgrep/pkg/models"
	"itchgrep/pkg/money"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func publishedAssets(n int) []models.Asset {
	out := make([]models.Asset, n)
	for i := range out {
		out[i] = models.Asset{GameId: fmt.Sprint(100 + i), Title: "Thing", Author: "ana", InvPopularity: int64(i + 1)}
	}
	return out
}

// published puts a full publish (index with listings.dat, then assets.json) in a
// fresh data directory, and counts the index publishes the checks make from now on.
func published(t *testing.T, assets []models.Asset) *atomic.Int32 {
	t.Helper()
	t.Setenv("DATA_DIR", t.TempDir())
	listingsCheckNotBefore = time.Time{}
	require.NoError(t, storage.PutAssets(assets))
	require.NoError(t, storage.PutRates(money.Fallback()))
	_, err := storage.BuildIndex(assets, money.Fallback())
	require.NoError(t, err)
	require.NoError(t, storage.PublishIndex())
	var n atomic.Int32
	old := publishRebuiltIndex
	publishRebuiltIndex = func() error { n.Add(1); return old() }
	t.Cleanup(func() { publishRebuiltIndex = old })
	return &n
}

func listingsPath() string { return filepath.Join(storage.IndexPath(), listings.FileName) }

func TestAHealthyListingsFileIsLeftAlone(t *testing.T) {
	rebuilds := published(t, publishedAssets(30))
	assert.Empty(t, listingsProblem(storage.IndexPath()))

	require.NoError(t, checkListings(0))

	assert.Zero(t, rebuilds.Load())
}

func TestAFreshVolumeHasNothingToCheck(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	require.NoError(t, checkListings(0))
	assert.NoDirExists(t, storage.IndexPath())
}

func TestAPreFeatureDataDirectoryGetsAListingsFile(t *testing.T) {
	rebuilds := published(t, publishedAssets(30))
	require.NoError(t, os.Remove(listingsPath()))
	require.NoError(t, os.Remove(filepath.Join(storage.IndexPath(), storage.ListingsBuildFileName)))
	assert.Contains(t, listingsProblem(storage.IndexPath()), "no listings.dat")

	require.NoError(t, checkListings(0))

	assert.EqualValues(t, 1, rebuilds.Load())
	assert.Empty(t, listingsProblem(storage.IndexPath()))
}

func TestADamagedListingsFileIsRebuiltWhereverTheByteIs(t *testing.T) {
	for name, at := range map[string]func(size int64) int64{
		"the header":  func(int64) int64 { return 20 },
		"the middle":  func(size int64) int64 { return size / 2 },
		"the records": func(size int64) int64 { return size - 40 },
	} {
		t.Run(name, func(t *testing.T) {
			rebuilds := published(t, publishedAssets(30))
			b, err := os.ReadFile(listingsPath())
			require.NoError(t, err)
			b[at(int64(len(b)))] ^= 0xff
			require.NoError(t, os.WriteFile(listingsPath(), b, 0o644))
			assert.NotEmpty(t, listingsProblem(storage.IndexPath()))

			require.NoError(t, checkListings(0))

			assert.EqualValues(t, 1, rebuilds.Load())
			assert.Empty(t, listingsProblem(storage.IndexPath()))
		})
	}
}

func TestTheListingsRepairCleansAnEmailAddressOutOfAnAuthorNameInAssetsJSONAndTheListings(t *testing.T) {
	assets := publishedAssets(30)
	assets[4].Author = "kid@school.net"
	assets[4].Link = "https://kidstudio.itch.io/game"
	assets[5].Author = "Ann, ann@example.com"
	assets[5].Link = "https://annsgames.itch.io/game"
	published(t, assets)
	require.NoError(t, os.Remove(listingsPath()))
	require.NoError(t, os.Remove(filepath.Join(storage.IndexPath(), storage.ListingsBuildFileName)))

	require.NoError(t, repairListings(storage.IndexPath(), 0))

	got, err := storage.GetAssets()
	require.NoError(t, err)
	assert.Equal(t, "kidstudio", got[4].Author, "assets.json holds the subdomain, not the address")
	assert.Equal(t, "annsgames", got[5].Author)
	raw, err := os.ReadFile(filepath.Join(storage.Dir(), storage.DataFileName))
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "@")
	f, _, err := listings.Open(listingsPath())
	require.NoError(t, err)
	defer f.Close()
	rec, err := f.Get([]int32{4, 5})
	require.NoError(t, err)
	assert.Equal(t, "kidstudio", rec[0].Author, "and so does the listings file")
	assert.Equal(t, "annsgames", rec[1].Author)
}

func TestATruncatedListingsFileIsRebuilt(t *testing.T) {
	rebuilds := published(t, publishedAssets(30))
	require.NoError(t, os.Truncate(listingsPath(), 100))

	require.NoError(t, checkListings(0))

	assert.EqualValues(t, 1, rebuilds.Load())
	assert.Empty(t, listingsProblem(storage.IndexPath()))
}

func TestAListingsFileOfAnotherBuildIsRebuiltEvenWithTheRightCount(t *testing.T) {
	assets := publishedAssets(30)
	rebuilds := published(t, assets)
	require.NoError(t, os.Remove(listingsPath()))
	require.NoError(t, listings.Write(listingsPath(), len(assets), func(i int) *models.Asset { return &assets[i] }, money.Fallback(), listings.NewBuildID()))
	assert.Contains(t, listingsProblem(storage.IndexPath()), "build")

	require.NoError(t, checkListings(0))

	assert.EqualValues(t, 1, rebuilds.Load())
	assert.Empty(t, listingsProblem(storage.IndexPath()))
}

func TestAListTheFormatCannotHoldIsNotDamageAndCostsNoRebuild(t *testing.T) {
	assets := publishedAssets(30)
	assets[3].GameId = "not-a-number"
	rebuilds := published(t, assets)

	assert.Empty(t, listingsProblem(storage.IndexPath()))
	require.NoError(t, checkListings(0))

	assert.Zero(t, rebuilds.Load())
}

func TestARebuildThatStillLeavesNoUsableFileIsNotRepeatedUntilTheDataChangesOrADayPasses(t *testing.T) {
	var logs syncLog
	t.Cleanup(logging.SetOutput(&logs))
	assets := publishedAssets(30)
	rebuilds := published(t, assets)
	require.NoError(t, os.Remove(listingsPath()))
	// Every rebuild publishes an index whose listings.dat is gone again.
	old := publishRebuiltIndex
	t.Cleanup(func() { publishRebuiltIndex = old })
	publishRebuiltIndex = func() error {
		if err := old(); err != nil {
			return err
		}
		return os.Remove(listingsPath())
	}

	require.NoError(t, checkListings(0))
	assert.EqualValues(t, 1, rebuilds.Load())
	assert.Contains(t, logs.String(), "ERRO")
	assert.Contains(t, logs.String(), "still has no usable listings.dat")

	for i := 0; i < 3; i++ {
		require.NoError(t, checkListings(0))
	}
	assert.EqualValues(t, 1, rebuilds.Load(), "no rebuild loop")

	assets = append(assets, models.Asset{GameId: "9999", Title: "New", InvPopularity: 99})
	require.NoError(t, storage.PutAssets(assets))
	require.NoError(t, checkListings(0))
	assert.EqualValues(t, 2, rebuilds.Load(), "new data is tried once")

	oldAfter := listingsRetryAfter
	listingsRetryAfter = time.Millisecond
	t.Cleanup(func() { listingsRetryAfter = oldAfter })
	time.Sleep(5 * time.Millisecond)
	require.NoError(t, checkListings(0))
	assert.EqualValues(t, 3, rebuilds.Load(), "and again once the retry time has passed")
}

func TestTheScheduledCheckRunsOnItsOwnScheduleAndNotDuringACrawl(t *testing.T) {
	rebuilds := published(t, publishedAssets(30))
	require.NoError(t, os.Truncate(listingsPath(), 100))

	scrapeInProgress.Store(true)
	listingsCheckNotBefore = time.Time{}
	checkListingsIfDue()
	scrapeInProgress.Store(false)
	assert.Zero(t, rebuilds.Load(), "not while a crawl holds the guard")

	listingsCheckNotBefore = time.Time{} // the minute it waits has passed
	checkListingsIfDue()
	assert.EqualValues(t, 1, rebuilds.Load())
	assert.True(t, time.Now().Before(listingsCheckNotBefore), "the next look is scheduled")

	require.NoError(t, os.Truncate(listingsPath(), 100))
	checkListingsIfDue()
	assert.EqualValues(t, 1, rebuilds.Load(), "not before the next look is due")
}

func TestStartUpChecksTheListingsFileToo(t *testing.T) {
	rebuilds := published(t, publishedAssets(30))
	require.NoError(t, os.Remove(listingsPath()))

	require.NoError(t, selfHealIndexFormat())

	assert.EqualValues(t, 1, rebuilds.Load())
	assert.Empty(t, listingsProblem(storage.IndexPath()))
}

type syncLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *syncLog) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *syncLog) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

func TestACheckThatFindsNothingWrongNeverTakesTheCrawlGuardAndSchedulesTheNextLook(t *testing.T) {
	rebuilds := published(t, publishedAssets(30))
	require.NoError(t, storage.WriteListingsRepair(storage.ListingsRepair{Data: "x", Attempts: 1, Last: time.Now()}))
	scrapeInProgress.Store(true)
	t.Cleanup(func() { scrapeInProgress.Store(false) })
	listingsCheckNotBefore = time.Time{}

	checkListingsIfDue()

	assert.Equal(t, storage.ListingsRepair{}, storage.ReadListingsRepair(), "the look was made while the crawl ran, and found the file healthy")
	assert.True(t, scrapeInProgress.Load(), "a crawl's guard is not touched by a look")
	assert.Zero(t, rebuilds.Load())
	assert.True(t, listingsCheckNotBefore.After(time.Now().Add(listingsCheckEvery-time.Minute)), "the next look is a full interval away")
}

func TestARepairDuringACrawlWaitsAndTriesAgainSoon(t *testing.T) {
	rebuilds := published(t, publishedAssets(30))
	require.NoError(t, os.Truncate(listingsPath(), 100))
	scrapeInProgress.Store(true)
	t.Cleanup(func() { scrapeInProgress.Store(false) })
	listingsCheckNotBefore = time.Time{}

	checkListingsIfDue()

	assert.Zero(t, rebuilds.Load())
	assert.True(t, scrapeInProgress.Load())
	assert.True(t, listingsCheckNotBefore.Before(time.Now().Add(2*listingsBusyRetry)), "soon, not in six hours")
}

func TestARepairGivesTheCrawlGuardBackAndRestartsAGameDetailsStageThatStepAside(t *testing.T) {
	published(t, publishedAssets(30))
	require.NoError(t, os.Truncate(listingsPath(), 100))
	gameTagsDue.Store(true)
	t.Cleanup(func() { gameTagsDue.Store(false) })

	require.NoError(t, checkListings(0))

	assert.False(t, scrapeInProgress.Load())
	assert.False(t, gameTagsDue.Load(), "the request to start the stage again was taken up")
}

func TestStartUpDoesNotLetTheScheduledCheckLookAgain30SecondsLater(t *testing.T) {
	published(t, publishedAssets(30))
	listingsCheckNotBefore = time.Time{}

	require.NoError(t, selfHealIndexFormat())

	assert.True(t, listingsCheckNotBefore.After(time.Now().Add(listingsCheckEvery-time.Minute)))
}

func TestARebuildThatFailsCountsAndStopsAfterTheAttemptsEvenAcrossARestart(t *testing.T) {
	rebuilds := published(t, publishedAssets(30))
	require.NoError(t, os.Truncate(listingsPath(), 100))
	old := publishRebuiltIndex
	t.Cleanup(func() { publishRebuiltIndex = old })
	publishRebuiltIndex = func() error { rebuilds.Add(1); return errors.New("disk full") }

	for i := 0; i < maxIndexStaleAttempts; i++ {
		assert.Error(t, checkListings(0), "attempt %d", i+1)
	}
	assert.EqualValues(t, maxIndexStaleAttempts, rebuilds.Load())
	assert.Equal(t, maxIndexStaleAttempts, storage.ReadListingsRepair().Attempts, "kept on disk, where a restart finds it")

	for i := 0; i < 3; i++ {
		assert.NoError(t, checkListings(0), "the next looks leave it alone")
	}
	assert.EqualValues(t, maxIndexStaleAttempts, rebuilds.Load())

	assets := publishedAssets(31)
	require.NoError(t, storage.PutAssets(assets))
	assert.Error(t, checkListings(0), "new data is tried again")
	assert.EqualValues(t, maxIndexStaleAttempts+1, rebuilds.Load())
	assert.Equal(t, 1, storage.ReadListingsRepair().Attempts, "from the start")
}

func TestARepairKilledBeforeItFinishesStillCounts(t *testing.T) {
	published(t, publishedAssets(30))
	require.NoError(t, os.Truncate(listingsPath(), 100))
	old := publishRebuiltIndex
	t.Cleanup(func() { publishRebuiltIndex = old })
	publishRebuiltIndex = func() error {
		assert.Equal(t, 1, storage.ReadListingsRepair().Attempts, "written before the rebuild publishes")
		return errors.New("killed")
	}
	assert.Error(t, checkListings(0))
}

func TestAHealthyFileForgetsTheAttempts(t *testing.T) {
	published(t, publishedAssets(30))
	require.NoError(t, storage.WriteListingsRepair(storage.ListingsRepair{Data: "x", Attempts: 2, Last: time.Now()}))

	require.NoError(t, checkListings(0))

	assert.Equal(t, storage.ListingsRepair{}, storage.ReadListingsRepair())
}

func TestARepairLeavesTheStaleMarkerUntilAssetsJSONIsRewritten(t *testing.T) {
	rebuilds := published(t, publishedAssets(30))
	require.NoError(t, os.Truncate(listingsPath(), 100))
	before := publishedData()
	old := publishRebuiltIndex
	t.Cleanup(func() { publishRebuiltIndex = old })
	var markedAtPublish bool
	var dataAtPublish string
	publishRebuiltIndex = func() error {
		markedAtPublish = storage.IndexMarkedStale()
		err := old()
		dataAtPublish = publishedData()
		rebuilds.Add(1)
		return err
	}

	require.NoError(t, checkListings(0))

	assert.True(t, markedAtPublish, "a process killed after the index is published and before assets.json is written leaves a marker for the next start")
	assert.Equal(t, before, dataAtPublish, "assets.json is written after the index")
	assert.NotEqual(t, before, publishedData(), "and is rewritten, which is what tells a running webserver")
	assert.False(t, storage.IndexMarkedStale(), "the marker is cleared after that write")
}

func TestAProblemThatGoesAwayWhileTheRepairWaitsForThePublishLockIsNotRebuilt(t *testing.T) {
	assets := publishedAssets(30)
	rebuilds := published(t, assets)
	require.NoError(t, os.Truncate(listingsPath(), 100))
	unlock, err := storage.LockPublish("a publish", 0)
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() { done <- checkListings(10 * time.Second) }()
	time.Sleep(300 * time.Millisecond)

	// The publish that holds the lock replaces the index with a good one.
	_, err = storage.BuildIndex(assets, money.Fallback())
	require.NoError(t, err)
	require.NoError(t, storage.PublishIndex())
	unlock()

	require.NoError(t, <-done)
	assert.Zero(t, rebuilds.Load(), "the second look under the lock found nothing wrong")
	assert.Empty(t, listingsProblem(storage.IndexPath()))
}

func TestTheWatcherRunsTheListingsCheck(t *testing.T) {
	rebuilds := published(t, publishedAssets(30))
	require.NoError(t, os.Truncate(listingsPath(), 100))
	oldEvery := indexMarkerCheckEvery
	indexMarkerCheckEvery = 10 * time.Millisecond
	t.Cleanup(func() { indexMarkerCheckEvery = oldEvery })
	listingsCheckNotBefore = time.Time{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); watchIndexMarker(ctx) }()

	require.Eventually(t, func() bool { return rebuilds.Load() == 1 }, 20*time.Second, 20*time.Millisecond)
	cancel()
	<-done
}
