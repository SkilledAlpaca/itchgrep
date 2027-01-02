// Developer and CI tools, kept out of the application module so their
// dependencies never join the app's module graph or raise its versions.
// Run from the repo root as: (cd tools && go tool govulncheck -C .. ./...)
// esbuild is run by Dockerfile.webserver to strip comments and whitespace from
// the served CSS and JS: (cd tools && go tool esbuild --version)
module itchgrep/tools

go 1.27.3

tool (
	github.com/evanw/esbuild/cmd/esbuild
	golang.org/x/vuln/cmd/govulncheck
)

require (
	github.com/evanw/esbuild v0.28.2 // indirect
	golang.org/x/mod v0.44.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
	golang.org/x/telemetry v0.0.0-20261209163622-71384a4e5764 // indirect
	golang.org/x/tools v0.54.0 // indirect
	golang.org/x/vuln v1.11.0 // indirect
)
