# 0013: A standby web server covers deploys

Status: Accepted (implemented)

## Context

A deploy stopped the `webserver` container, started the new one, and waited while it loaded its data before it listened. On the 271,114-listing fixture that was 3.4 seconds of loading and about 5 seconds with nothing listening. The full index has about 2.2 million listings, so the load could take about 30 seconds (an estimate, not yet measured). In that time `cloudflared` has no origin to connect to and visitors get an error.

The roughly two minutes of 503s after the launch on 2026-12-28 had a different cause: the index folder was missing while the data was replaced. This decision does not cover that.

## Decision

A second container, `webserver-standby`, runs the same image with the same data and stays loaded, but listens on the public port only while the main server is not serving. The process is the same binary, started as a standby by the `STANDBY_OF` environment variable, which holds the main server's health URL.

**One name, two containers.** The standby has the network alias `webserver`, which the main server answers to as well (it is the service name). `cloudflared` is a Go program that tries the next address when a connection is refused, so while the standby's port is closed, connections to it are refused at once and go to the main server. When the main server is gone, the standby answers. No proxy sits in between and nothing changes in the Cloudflare dashboard.

**When the standby opens.** The main server also has an alias only it answers to, `webserver-main`. The standby asks `http://webserver-main:8080/healthz` every 250 ms and opens port 8080 on the first failure, if its data is loaded. A failure is a refused connection, a name that does not resolve, no answer within 1 second, or any status other than 200.

**When it closes.** After the main server has answered 200 for 3 seconds in a row, the standby stops listening and lets requests in progress finish (up to 6 seconds). A failure in between starts the 3 seconds again, so a main server that flaps keeps the standby open. Opening builds a new `http.Server` each time, because a server cannot be used again after `Shutdown`.

**The main server stops gently.** On SIGTERM (or Ctrl-C) the main server answers `/healthz` with 503 for 2 seconds and serves everything else as usual, then runs the graceful shutdown with up to 6 seconds for requests in progress. The standby sees the 503 within 250 ms and is listening long before the main server closes. The total stays inside Docker's default 10-second stop timeout, so `stop_grace_period` is not set.

**Order of replacement.** An update builds the images, replaces `webserver` alone (`up -d --no-deps webserver`), waits until it is healthy, and only then runs `up -d` for the rest, the standby included. The main server loads its data before it listens, so healthy means loaded. The two steps are in `scripts/update.sh`, because Compose doesn't do this by itself: `depends_on` with `condition: service_healthy` orders the starts, but one `up -d` that changes both services stops and recreates both before it starts either. The first version of this record assumed otherwise, and the update on 2026-12-29 had a gap of about 6 to 10 seconds because of it.

**Fresh data.** The main server notices a publish when a request arrives. The standby gets no requests, so it checks every 30 seconds and reloads through the same refresh.

**Counters.** Only the main server restores and writes `traffic.json`. The standby counts in memory and never writes, so the requests it serves are missing from the Stats page and from the log export.

**Health.** The standby's public port is closed most of the time, so its Compose healthcheck asks a separate port, 8081, which answers 200 whenever the process is up.

**Profile.** The standby is in the `public` profile with `cloudflared`, the only thing that connects to the shared name. A plain local `docker compose up` has no tunnel and would hold a second copy of the data for nothing.

The code is in `internal/standby` (the open and close logic, with an injectable clock and probe), `cmd/webserver/standby.go` and `cmd/webserver/main.go`.

## Alternatives considered

- **Two servers sharing traffic.** Both would write the counters, and half the access log would be missing from the exported logs.
- **A proxy in front.** It needs its own restart on updates and adds a hop to every request.
- **Starting faster only.** Shortens the gap but does not remove it.

## Consequences

- The standby holds the data in memory all the time: about 0.4 GB at rest with 2.2 million listings, up to about 1 GB during a reload or a burst. It has the same `mem_limit` as the main server. Both processes open the index read-only, which takes a shared lock, so they can hold it together and a publish (a rename of the directory) still works while both do.
- Each publish is loaded twice, once by each server.
- The first deploy that adds the standby still has the short gap, because no standby is running yet to cover it. So does any update that recreates both servers with one `up -d`.
- A main server that dies without a SIGTERM (SIGKILL, an OOM kill) leaves a gap of about a second: the dead address does not refuse connections, so the probe waits out its 1-second timeout before the standby opens. Requests in progress on the dead server fail.
- The standby's requests are in its own Docker log buffer and not in `scripts/export-logs.sh`'s files, which follow `itchgrep-webserver` only.
- A machine that runs the stack without `cloudflared` gets no standby, and nothing else changes for it.
