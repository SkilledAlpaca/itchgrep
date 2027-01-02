package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"itchgrep/internal/config"
	"itchgrep/internal/logging"
	"itchgrep/internal/storage"
)

// After a publish the pages Cloudflare holds are the old ones, so the dataservice
// asks Cloudflare to drop them once the webserver is serving the new data.
//
// It is off unless both CF_ZONE_ID and CF_PURGE_TOKEN are set (the token needs
// only the cache purge permission for that zone). It never blocks or fails a
// publish: the purge runs after the publish has finished, in its own goroutine,
// and its failures are logged and left for the cache's own lifetime to mend.
//
// The webserver loads a new dataset in the background, on the first request
// after assets.json changes (and its check is throttled), so a purge sent at
// once would let the next visitor re-cache the old page. Two ways to wait:
//
//   - CF_PURGE_ORIGIN_URL, the address of any cacheable page of the webserver as
//     the dataservice reaches it (for example http://webserver:8080/help). The
//     request itself makes the webserver notice the publish, and the purge is
//     sent once the page's Last-Modified, which is the time of the data it is
//     serving, is not before assets.json's own time.
//   - Without it, a fixed wait of CF_PURGE_DELAY (default 2m, far longer than the
//     webserver's 5 s check and the load that follows it), which assumes
//     something else makes a request in that time.
//
// CF_PURGE_MAX_WAIT (default 10m) bounds the first way; when it runs out the
// purge is sent anyway and the log says so.

const (
	cfAPIDefault       = "https://api.cloudflare.com"
	purgeDefaultDelay  = 2 * time.Minute
	purgeDefaultWait   = 10 * time.Minute
	purgeRequestLimit  = 15 * time.Second
	purgePollEvery     = 3 * time.Second
	purgeRetryAfter    = 10 * time.Second
	purgeErrorBodySize = 300
)

// purgeSettings are read from the environment once, at start.
type purgeSettings struct {
	zone, token, originURL string
	delay, maxWait         time.Duration
}

var (
	purgeConf   purgeSettings
	purgeOn     bool
	purgeAPI    = cfAPIDefault
	purgeClient = &http.Client{Timeout: purgeRequestLimit}
	// Variables so a test does not wait in real time.
	purgePoll  = purgePollEvery
	purgeRetry = purgeRetryAfter

	purgeMu      sync.Mutex
	purgeRunning bool
	purgeDirty   bool
	purgeWG      sync.WaitGroup
)

// initPurge reads the settings and says once whether purging is on. The token is
// never logged.
func initPurge() {
	purgeConf = purgeSettings{
		zone:      strings.TrimSpace(os.Getenv("CF_ZONE_ID")),
		token:     strings.TrimSpace(os.Getenv("CF_PURGE_TOKEN")),
		originURL: strings.TrimSpace(os.Getenv("CF_PURGE_ORIGIN_URL")),
		delay:     purgeDuration("CF_PURGE_DELAY", purgeDefaultDelay),
		maxWait:   purgeDuration("CF_PURGE_MAX_WAIT", purgeDefaultWait),
	}
	purgeOn = purgeConf.zone != "" && purgeConf.token != ""
	switch {
	case !purgeOn:
		logging.Info("Cloudflare purge after a publish is off: CF_ZONE_ID and CF_PURGE_TOKEN are not both set")
	case purgeConf.originURL != "":
		logging.Info("Cloudflare purge after a publish is on; it waits for %s to serve the new data, at most %v", purgeConf.originURL, purgeConf.maxWait)
	default:
		logging.Info("Cloudflare purge after a publish is on; it waits %v first (CF_PURGE_DELAY)", purgeConf.delay)
	}
}

func purgeDuration(name string, def time.Duration) time.Duration {
	v := strings.TrimSpace(os.Getenv(name))
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 {
		logging.Warning("%s=%q is not a duration; using %v", name, v, def)
		return def
	}
	return d
}

// purgeAfterPublish asks for a purge of the zone once the webserver is serving
// what was just published. It returns at once. Publishes that arrive while one
// purge is waiting share it: the wait looks at assets.json as it is then, and a
// publish that lands after the purge request started gets one more.
func purgeAfterPublish(what string) {
	if !purgeOn {
		return
	}
	purgeMu.Lock()
	purgeDirty = true
	if purgeRunning {
		purgeMu.Unlock()
		return
	}
	purgeRunning = true
	purgeWG.Add(1)
	purgeMu.Unlock()

	go func() {
		defer purgeWG.Done()
		for {
			purgeMu.Lock()
			if !purgeDirty {
				purgeRunning = false
				purgeMu.Unlock()
				return
			}
			purgeDirty = false
			purgeMu.Unlock()
			runPurge(what)
		}
	}()
}

// waitForPurge lets a command that is about to exit see its purge through.
func waitForPurge() { purgeWG.Wait() }

// runPurge never panics and never returns an error: it is the tail of a publish
// that has already succeeded.
func runPurge(what string) {
	defer func() {
		if r := recover(); r != nil {
			logging.Error("Cloudflare purge after the %s panicked: %v", what, r)
		}
	}()
	waitForOrigin(what)
	_ = purgeWithRetries(what)
}

// purgeWithRetries sends the purge, twice at most, and returns the last error.
// It logs each attempt; the error never holds the token.
func purgeWithRetries(what string) error {
	var err error
	for attempt := 1; attempt <= 2; attempt++ {
		if err = purgeZone(); err == nil {
			logging.Info("Purged Cloudflare's cache after the %s", what)
			return nil
		}
		logging.Warning("Cloudflare purge after the %s failed (attempt %d of 2): %v", what, attempt, err)
		if attempt == 1 {
			time.Sleep(purgeRetry)
		}
	}
	return err
}

// purgeCacheCommand is "dataservice purge-cache": purge Cloudflare's cache now,
// without waiting for the origin, and exit. The server's gate runs it after a
// healthy deploy, a rollback or a data restore, when what the edge holds is
// stale but no publish ran to purge it. It is off, with a log line and a success
// exit, when CF_ZONE_ID and CF_PURGE_TOKEN are not both set. Only a purge that
// failed on both attempts is an error, which the caller turns into a non-zero
// exit.
func purgeCacheCommand() error {
	if !purgeOn {
		logging.Info("purge-cache: off, CF_ZONE_ID and CF_PURGE_TOKEN are not both set; nothing was purged")
		return nil
	}
	if err := purgeWithRetries("purge-cache command"); err != nil {
		return fmt.Errorf("the purge failed after its retries: %w", err)
	}
	return nil
}

// waitForOrigin returns when the webserver is serving the data just published,
// or when the wait runs out.
func waitForOrigin(what string) {
	if purgeConf.originURL == "" {
		time.Sleep(purgeConf.delay)
		return
	}
	want, err := storage.GetAssetsUpdateTime()
	if err != nil {
		time.Sleep(purgeConf.delay)
		return
	}
	// The header has a resolution of a second.
	want = want.Truncate(time.Second)
	deadline := time.Now().Add(purgeConf.maxWait)
	for {
		if lm, ok := originLastModified(); ok && !lm.Before(want) {
			return
		}
		if time.Now().After(deadline) {
			logging.Warning("The webserver did not serve the data of the %s within %v; purging anyway", what, purgeConf.maxWait)
			return
		}
		time.Sleep(purgePoll)
	}
}

// originLastModified is the Last-Modified of the webserver's page, which is the
// later of its data time and its own start.
func originLastModified() (time.Time, bool) {
	req, err := http.NewRequest(http.MethodGet, purgeConf.originURL, nil)
	if err != nil {
		return time.Time{}, false
	}
	// The webserver does not count or log requests with this User-Agent.
	req.Header.Set("User-Agent", config.PurgeCheckUserAgent)
	resp, err := purgeClient.Do(req)
	if err != nil {
		return time.Time{}, false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	lm, err := http.ParseTime(resp.Header.Get("Last-Modified"))
	if err != nil {
		return time.Time{}, false
	}
	return lm, true
}

// purgeZone sends one purge-everything request. The error never holds the token.
func purgeZone() error {
	body, _ := json.Marshal(map[string]bool{"purge_everything": true})
	url := fmt.Sprintf("%s/client/v4/zones/%s/purge_cache", purgeAPI, purgeConf.zone)
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("building the request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+purgeConf.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := purgeClient.Do(req)
	if err != nil {
		// A *url.Error holds the URL (the zone id) and the cause, not the headers.
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var answer struct {
		Success bool `json:"success"`
	}
	if resp.StatusCode == http.StatusOK && json.Unmarshal(raw, &answer) == nil && answer.Success {
		return nil
	}
	text := strings.TrimSpace(string(raw))
	if len(text) > purgeErrorBodySize {
		text = text[:purgeErrorBodySize]
	}
	return fmt.Errorf("the Cloudflare API answered %d: %s", resp.StatusCode, text)
}
