package standby

import (
	"context"
	"fmt"
	"io"
	"net/http"
)

// HTTPProbe returns a Probe that GETs url and wants 200. Every call dials anew
// and looks the name up again, so a main server that is gone, or whose name no
// longer resolves, fails the probe as it would fail a visitor.
func HTTPProbe(url string) func(ctx context.Context) error {
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	return func(ctx context.Context) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<10))
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("health check returned %d", resp.StatusCode)
		}
		return nil
	}
}

// HealthHandler answers the standby's own health port. It reports that the
// process is up, whatever the state of the public port, and names the state in
// the body for an operator.
func HealthHandler(c *Controller) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		if c.Open() {
			w.Write([]byte("ok open"))
			return
		}
		w.Write([]byte("ok closed"))
	})
}
