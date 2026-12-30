package storage

import (
	"context"
	"fmt"
	"hash/fnv"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"itchgrep/internal/spool"

	"github.com/stretchr/testify/require"
)

// ITCHGREP_SITEMAP_BENCH=old or new runs a first and a second sitemap read of
// ITCHGREP_SITEMAP_LINKS links (2,600,000 when unset) in DATA_DIR, which should
// be a folder on the volume whose writes are to be counted, and prints what each
// read wrote, how long it took, its peak memory, its temporary disk and the size
// of catalog.db:
//
//	ITCHGREP_SITEMAP_BENCH=new DATA_DIR=/data go test -run TestSitemapReadCost -timeout 1h -v ./internal/storage
//
// "old" hands each chunk of 20,000 links to AddLinks as it comes, "new" collects
// the read in a LinkSpool and commits it.
func TestSitemapReadCost(t *testing.T) {
	mode := os.Getenv("ITCHGREP_SITEMAP_BENCH")
	if mode == "" {
		t.Skip("set ITCHGREP_SITEMAP_BENCH=old or new to measure a sitemap read")
	}
	total := 2_600_000
	if v, err := strconv.Atoi(os.Getenv("ITCHGREP_SITEMAP_LINKS")); err == nil && v > 0 {
		total = v
	}
	require.NotEmpty(t, os.Getenv("DATA_DIR"))
	prev := CatalogMinFirstGenLinks
	CatalogMinFirstGenLinks = 1
	defer func() { CatalogMinFirstGenLinks = prev }()

	// The second read drops one link in 50 and lists total/50 links that are new,
	// each after every 50th known one, as a week of new listings are: at the end
	// of the old ones in a real sitemap, but spread here so the new links are
	// not a single block.
	second := func(emit func([]string) error) error {
		chunk := make([]string, 0, 20_000)
		push := func(l string) error {
			chunk = append(chunk, l)
			if len(chunk) == cap(chunk) {
				err := emit(chunk)
				chunk = chunk[:0]
				return err
			}
			return nil
		}
		for i := 0; i < total; i++ {
			if i%50 == 7 {
				continue
			}
			if err := push(benchLink(i)); err != nil {
				return err
			}
			if i%50 == 0 {
				if err := push(benchLink(total + i/50)); err != nil {
					return err
				}
			}
		}
		if len(chunk) > 0 {
			return emit(chunk)
		}
		return nil
	}
	first := func(emit func([]string) error) error {
		chunk := make([]string, 0, 20_000)
		for i := 0; i < total; i++ {
			chunk = append(chunk, benchLink(i))
			if len(chunk) == cap(chunk) {
				if err := emit(chunk); err != nil {
					return err
				}
				chunk = chunk[:0]
			}
		}
		if len(chunk) > 0 {
			return emit(chunk)
		}
		return nil
	}

	read := func(name string, gen int, produce func(func([]string) error) error) {
		var peakTmp atomic.Int64
		stop := make(chan struct{})
		done := make(chan struct{})
		go func() {
			defer close(done)
			for {
				select {
				case <-stop:
					return
				case <-time.After(50 * time.Millisecond):
					if u := spool.Used(Dir()); u > peakTmp.Load() {
						peakTmp.Store(u)
					}
				}
			}
		}()
		syscall.Sync()
		w0, c0 := writeBytes(t), cgroupWriteBytes()
		began := time.Now()
		var added int
		if mode == "new" {
			s, err := NewLinkSpool(0)
			require.NoError(t, err)
			require.NoError(t, produce(s.Add))
			added, err = s.Commit(context.Background(), gen)
			require.NoError(t, err)
			require.NoError(t, s.Close())
		} else {
			// ITCHGREP_SITEMAP_CHUNK groups the chunks into larger transactions, to see
			// what that alone would save.
			group, _ := strconv.Atoi(os.Getenv("ITCHGREP_SITEMAP_CHUNK"))
			var held []string
			write := func(links []string) error {
				return WithCatalog(func(c *Catalog) error {
					n, err := c.AddLinks(links, gen)
					added += n
					return err
				})
			}
			require.NoError(t, produce(func(links []string) error {
				if group <= 20_000 {
					return write(links)
				}
				held = append(held, links...)
				if len(held) < group {
					return nil
				}
				err := write(held)
				held = held[:0]
				return err
			}))
			require.NoError(t, write(held))
		}
		elapsed := time.Since(began)
		close(stop)
		<-done
		syscall.Sync()
		info, err := os.Stat(CatalogPath())
		require.NoError(t, err)
		fmt.Printf("RESULT mode=%s read=%s added=%d proc_written_MiB=%d cgroup_wbytes_MiB=%d seconds=%.1f peak_rss_MiB=%d tmp_peak_MiB=%d file_MiB=%d\n",
			mode, name, added, (writeBytes(t)-w0)>>20, (cgroupWriteBytes()-c0)>>20, elapsed.Seconds(), procStatusKB("VmHWM:")>>10, peakTmp.Load()>>20, info.Size()>>20)
	}
	read("first", 1, first)
	require.NoError(t, WithCatalog(func(c *Catalog) error {
		_, err := c.FinishSitemap(1, total, true, time.Now())
		return err
	}))
	read("second", 2, second)
}

// benchLink is the i-th link of a made-up sitemap: every link has a subdomain of
// its own, a hash of 6 to 12 characters, so that the links are spread over the
// alphabet in an order that has nothing to do with the order of the bucket.
func benchLink(i int) string {
	h := fnv.New64a()
	fmt.Fprintf(h, "seller-%d", i)
	seller := strconv.FormatUint(h.Sum64(), 36)
	seller = seller[:6+len(seller)%7]
	h2 := fnv.New64a()
	fmt.Fprintf(h2, "game-%d", i)
	slug := strconv.FormatUint(h2.Sum64(), 36)
	slug += "-" + strconv.FormatUint(h2.Sum64()*7919, 36) + "-" + strconv.FormatUint(h2.Sum64()*104729, 36)
	return "https://" + seller + ".itch.io/" + slug[:min(len(slug), 6+i%24)]
}

func writeBytes(t *testing.T) int64 {
	t.Helper()
	raw, err := os.ReadFile("/proc/self/io")
	require.NoError(t, err)
	for _, line := range strings.Split(string(raw), "\n") {
		if v, ok := strings.CutPrefix(line, "write_bytes: "); ok {
			n, _ := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
			return n
		}
	}
	return 0
}

// cgroupWriteBytes is what the container's cgroup has written to its devices, as
// the kernel counts it (io.stat), or zero when there is no such file.
func cgroupWriteBytes() int64 {
	raw, _ := os.ReadFile("/sys/fs/cgroup/io.stat")
	var total int64
	for _, field := range strings.Fields(string(raw)) {
		if v, ok := strings.CutPrefix(field, "wbytes="); ok {
			n, _ := strconv.ParseInt(v, 10, 64)
			total += n
		}
	}
	return total
}

func procStatusKB(key string) int64 {
	raw, _ := os.ReadFile("/proc/self/status")
	for _, line := range strings.Split(string(raw), "\n") {
		if v, ok := strings.CutPrefix(line, key); ok {
			f := strings.Fields(v)
			if len(f) > 0 {
				n, _ := strconv.ParseInt(f[0], 10, 64)
				return n
			}
		}
	}
	return 0
}
