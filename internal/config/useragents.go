package config

// PurgeCheckUserAgent is the User-Agent of the requests the dataservice's cache
// purge makes to the webserver to see whether it serves the new data. They poll
// every few seconds for up to minutes, so the webserver leaves them out of its
// request log, the counters and traffic.json: they are not visits.
const PurgeCheckUserAgent = "itchgrep-purge-check"
