package templates

import (
	"net/url"
	"strings"
)

// FaviconSVG is the site icon: a G and the block caret of the wordmark, in the
// FleeceForge peach on the band's dark brown. layout.templ inlines it as a
// data: URI, /favicon.ico serves it for anything that never renders our head
// (Cloudflare challenge pages, bots, feed readers), and the 180 px
// apple-touch-icon.png is a rendering of the same drawing.
const FaviconSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 32 32"><rect width="32" height="32" rx="7" fill="#1f1612"/><path d="M18.4 11.5A7 7 0 1 0 18.4 20.5V16H14" fill="none" stroke="#ffb27a" stroke-width="3" stroke-linecap="square"/><rect x="22.5" y="15" width="5" height="8" fill="#ffb27a"/></svg>`

// FaviconHref is FaviconSVG as a data: URI. Percent-encoded rather than base64
// so the markup stays readable in the page source, with spaces as %20 because
// QueryEscape's plus sign is not a space in a data: URI.
var FaviconHref = "data:image/svg+xml," + strings.ReplaceAll(url.QueryEscape(FaviconSVG), "+", "%20")
