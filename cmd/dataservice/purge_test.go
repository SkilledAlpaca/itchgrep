package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"itchgrep/internal/storage"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testToken = "tok-secret-123"

// purgeSetup points the purge at an httptest server and restores everything
// after the test.
func purgeSetup(t *testing.T, h http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	oldConf, oldOn, oldAPI, oldClient, oldPoll, oldRetry := purgeConf, purgeOn, purgeAPI, purgeClient, purgePoll, purgeRetry
	t.Cleanup(func() {
		waitForPurge()
		purgeConf, purgeOn, purgeAPI, purgeClient, purgePoll, purgeRetry = oldConf, oldOn, oldAPI, oldClient, oldPoll, oldRetry
	})
	purgeAPI = srv.URL
	purgeConf = purgeSettings{zone: "zone123", token: testToken, delay: 0, maxWait: 2 * time.Second}
	purgeOn = true
	purgeClient = &http.Client{Timeout: 2 * time.Second}
	purgePoll, purgeRetry = 5*time.Millisecond, 5*time.Millisecond
	return srv
}

func TestAPurgeIsOneAuthorizedPostForTheWholeZone(t *testing.T) {
	var got struct {
		method, path, auth, ctype string
		body                      map[string]bool
	}
	var n atomic.Int64
	purgeSetup(t, func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		got.method, got.path, got.auth, got.ctype = r.Method, r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("Content-Type")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &got.body)
		_, _ = io.WriteString(w, `{"success":true,"errors":[],"result":{"id":"x"}}`)
	})

	purgeAfterPublish("test")
	waitForPurge()

	assert.EqualValues(t, 1, n.Load())
	assert.Equal(t, http.MethodPost, got.method)
	assert.Equal(t, "/client/v4/zones/zone123/purge_cache", got.path)
	assert.Equal(t, "Bearer "+testToken, got.auth)
	assert.Equal(t, "application/json", got.ctype)
	assert.Equal(t, map[string]bool{"purge_everything": true}, got.body)
}

func TestNothingIsSentWithoutBothSettings(t *testing.T) {
	var n atomic.Int64
	purgeSetup(t, func(w http.ResponseWriter, r *http.Request) { n.Add(1) })
	for _, env := range []map[string]string{{"CF_ZONE_ID": "z"}, {"CF_PURGE_TOKEN": "t"}, {}} {
		t.Setenv("CF_ZONE_ID", env["CF_ZONE_ID"])
		t.Setenv("CF_PURGE_TOKEN", env["CF_PURGE_TOKEN"])
		initPurge()
		assert.False(t, purgeOn)
		purgeAfterPublish("test")
		waitForPurge()
	}
	assert.Zero(t, n.Load())
}

func TestAFailedPurgeIsRetriedOnceAndNeverFailsTheCaller(t *testing.T) {
	var n atomic.Int64
	purgeSetup(t, func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"success":false,"errors":[{"code":10000,"message":"Authentication error"}]}`)
	})

	require.NotPanics(t, func() {
		purgeAfterPublish("test")
		waitForPurge()
	})
	assert.EqualValues(t, 2, n.Load(), "one try and one retry")
}

func TestTheRetryCanSucceed(t *testing.T) {
	var n atomic.Int64
	purgeSetup(t, func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = io.WriteString(w, `{"success":true}`)
	})
	purgeAfterPublish("test")
	waitForPurge()
	assert.EqualValues(t, 2, n.Load())
}

func TestASlowCloudflareIsGivenUpOnAndTheTokenIsNotInTheError(t *testing.T) {
	srv := purgeSetup(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
		}
	})
	purgeClient = &http.Client{Timeout: 50 * time.Millisecond}
	_ = srv

	start := time.Now()
	err := purgeZone()
	require.Error(t, err)
	assert.Less(t, time.Since(start), time.Second, "the request has a timeout")
	assert.NotContains(t, err.Error(), testToken)
}

func TestAnErrorAnswerDoesNotCarryTheToken(t *testing.T) {
	purgeSetup(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"success":false}`)
	})
	err := purgeZone()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "400")
	assert.NotContains(t, err.Error(), testToken)
}

func TestPublishesThatArriveWhileOneIsWaitingShareIt(t *testing.T) {
	var n atomic.Int64
	purgeSetup(t, func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		_, _ = io.WriteString(w, `{"success":true}`)
	})
	purgeConf.delay = 150 * time.Millisecond

	purgeAfterPublish("first")
	purgeAfterPublish("second")
	purgeAfterPublish("third")
	waitForPurge()
	assert.EqualValues(t, 1, n.Load())

	purgeConf.delay = 0
	purgeAfterPublish("later")
	waitForPurge()
	assert.EqualValues(t, 2, n.Load(), "a publish after that is purged too")
}

func TestThePurgeWaitsUntilTheWebserverServesTheNewData(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	require.NoError(t, os.WriteFile(filepath.Join(storage.Dir(), storage.DataFileName), []byte("[]"), 0o644))
	published := time.Now().Add(-time.Minute).Truncate(time.Second)
	require.NoError(t, os.Chtimes(filepath.Join(storage.Dir(), storage.DataFileName), published, published))

	var mu sync.Mutex
	var events []string
	var originAsks atomic.Int64
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The first answers are the old data, as a webserver that has not noticed yet.
		lm := published.Add(-time.Hour)
		if originAsks.Add(1) > 3 {
			lm = published
		}
		w.Header().Set("Last-Modified", lm.UTC().Format(http.TimeFormat))
		mu.Lock()
		events = append(events, "origin")
		mu.Unlock()
	}))
	t.Cleanup(origin.Close)
	purgeSetup(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		events = append(events, "purge")
		mu.Unlock()
		_, _ = io.WriteString(w, `{"success":true}`)
	})
	purgeConf.originURL = origin.URL

	purgeAfterPublish("test")
	waitForPurge()

	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, []string{"origin", "origin", "origin", "origin", "purge"}, events)
}

func TestEachKindOfPublishPurgesOnceItHasSucceeded(t *testing.T) {
	fakePhases(t, nil, nil)
	seedPublished(t, assetEntries("7", 2), append(gameEntries("old", 3), scannedEntries("8", 4)...))
	seedCatalog(t, catSeed{id: "1000", ratings: 5}, catSeed{id: "1001"})
	var n atomic.Int64
	purgeSetup(t, func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		_, _ = io.WriteString(w, `{"success":true}`)
	})

	_, err := publishGames(gamesResult{games: gameEntries("n", 4), totalGames: 100, pages: 2})
	require.NoError(t, err)
	waitForPurge()
	assert.EqualValues(t, 1, n.Load(), "games publish")

	require.NoError(t, catalogPublishCommand(nil, context.Background()))
	waitForPurge()
	assert.EqualValues(t, 2, n.Load(), "catalog publish")

	require.NoError(t, catalogPublishCommand([]string{"-remove-scanned"}, context.Background()))
	waitForPurge()
	assert.EqualValues(t, 3, n.Load(), "remove-scanned")

	require.NoError(t, rebuildIndexOffline())
	waitForPurge()
	assert.EqualValues(t, 4, n.Load(), "rebuild-index")

	// A publish that is refused purges nothing.
	require.Error(t, catalogPublishCommand([]string{"-nonsense"}, context.Background()))
	waitForPurge()
	assert.EqualValues(t, 4, n.Load())
}

func TestThePurgeGoesAheadWhenTheWebserverNeverCatchesUp(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	require.NoError(t, os.WriteFile(filepath.Join(storage.Dir(), storage.DataFileName), []byte("[]"), 0o644))
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Last-Modified", time.Unix(1000, 0).UTC().Format(http.TimeFormat))
	}))
	t.Cleanup(origin.Close)
	var n atomic.Int64
	purgeSetup(t, func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		_, _ = io.WriteString(w, `{"success":true}`)
	})
	purgeConf.originURL = origin.URL
	purgeConf.maxWait = 100 * time.Millisecond

	purgeAfterPublish("test")
	waitForPurge()
	assert.EqualValues(t, 1, n.Load())
}

func TestPurgeCacheSendsOnePurgeAtOnceWithoutWaitingForTheOrigin(t *testing.T) {
	var n atomic.Int64
	purgeSetup(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/help" {
			t.Error("the command must not wait for the origin")
		}
		n.Add(1)
		_, _ = io.WriteString(w, `{"success":true}`)
	})
	purgeConf.originURL = purgeAPI + "/help"
	purgeConf.delay = time.Hour

	start := time.Now()
	require.NoError(t, purgeCacheCommand())
	assert.EqualValues(t, 1, n.Load())
	assert.Less(t, time.Since(start), 5*time.Second)
}

func TestPurgeCacheIsOffWithoutBothSettingsAndSucceeds(t *testing.T) {
	var n atomic.Int64
	purgeSetup(t, func(w http.ResponseWriter, r *http.Request) { n.Add(1) })
	purgeOn = false
	require.NoError(t, purgeCacheCommand())
	assert.Zero(t, n.Load())
}

func TestPurgeCacheFailsOnlyAfterItsRetriesAndNeverNamesTheToken(t *testing.T) {
	var n atomic.Int64
	purgeSetup(t, func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"success":false,"errors":[{"code":10000,"message":"Authentication error"}]}`)
	})
	err := purgeCacheCommand()
	require.Error(t, err)
	assert.EqualValues(t, 2, n.Load(), "one retry")
	assert.NotContains(t, err.Error(), testToken)
	assert.Contains(t, err.Error(), "403")
}

func TestPurgeCacheSucceedsOnTheRetry(t *testing.T) {
	var n atomic.Int64
	purgeSetup(t, func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = io.WriteString(w, `{"success":true}`)
	})
	require.NoError(t, purgeCacheCommand())
	assert.EqualValues(t, 2, n.Load())
}

func TestTheOriginCheckSendsTheFixedPurgeUserAgent(t *testing.T) {
	var ua atomic.Value
	purgeSetup(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/help" {
			ua.Store(r.Header.Get("User-Agent"))
			w.Header().Set("Last-Modified", time.Now().Add(time.Hour).UTC().Format(http.TimeFormat))
			return
		}
		_, _ = io.WriteString(w, `{"success":true}`)
	})
	dir := t.TempDir()
	t.Setenv("DATA_DIR", dir)
	require.NoError(t, os.WriteFile(filepath.Join(dir, storage.DataFileName), []byte("[]"), 0o644))
	purgeConf.originURL = purgeAPI + "/help"

	purgeAfterPublish("test")
	waitForPurge()

	assert.Equal(t, "itchgrep-purge-check", ua.Load())
}
