package templates

// chromeStylesheets are the kit's stylesheets every page links, in the order
// LayoutHead links them, before app.css.
var chromeStylesheets = []string{
	"ff-tokens.css",
	"ff-tokens-product.css",
	"ff-base.css",
	"ff-header.css",
	"ff-toggle.css",
	"ff-footer.css",
}

// StylesheetURLs are the fingerprinted addresses of the stylesheets every page
// links, in link order. The server names them in a Link header so the browser
// can fetch them while it waits for the HTML (Early Hints); a test holds the
// list to what LayoutHead links.
func StylesheetURLs() []string {
	urls := make([]string, 0, len(chromeStylesheets)+1)
	for _, name := range chromeStylesheets {
		urls = append(urls, chromeAsset(name))
	}
	return append(urls, Asset("app.css"))
}

// ImageHost is where the covers come from, for the preconnect the layout and
// the Link header both name.
const ImageHost = "https://img.itch.zone"
