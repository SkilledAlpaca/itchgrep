package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"itchgrep/internal/web/templates"
	"itchgrep/pkg/money"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func parsed(raw string) templates.Filters {
	q, _ := url.ParseQuery(raw)
	return parseFilterValues(q, money.Fallback())
}

func TestRangeParametersAreParsedAndCanonicalized(t *testing.T) {
	f := parsed("min=5.00&max=20.0")
	assert.Equal(t, "5", f.Min)
	assert.Equal(t, "20", f.Max)
	assert.Equal(t, "/?max=20&min=5", f.ShareURL())

	f = parsed("min=20&max=5")
	assert.Equal(t, "5", f.Min, "swapped")
	assert.Equal(t, "20", f.Max)

	f = parsed("min=5")
	assert.Equal(t, "5", f.Min)
	assert.Empty(t, f.Max)
	assert.Equal(t, "$5 and up", f.RangeLabel())

	f = parsed("max=20")
	assert.Equal(t, "Up to $20", f.RangeLabel())
	assert.Equal(t, "$5 to $20", parsed("min=5&max=20").RangeLabel())
	assert.Equal(t, "€5 to €20", parsed("min=5&max=20&cur=EUR").RangeLabel())
	assert.Equal(t, "$4.50 and up", parsed("min=4.5").RangeLabel())

	assert.True(t, parsed("min=0").Bare(), "a minimum of zero is no range")
	assert.Equal(t, "0", parsed("max=0").Max)
}

func TestRangeHostileInputIsIgnored(t *testing.T) {
	for _, raw := range []string{"min=-1", "min=NaN", "min=Inf", "min=1e3", "min=abc", "min=%20", "max=0x10", "min=5,5", "max=--5", "min=" + strings.Repeat("9", 500)} {
		f := parsed(raw)
		if strings.Contains(raw, "9999") {
			assert.Empty(t, f.Min, raw)
			continue
		}
		assert.False(t, f.HasRange(), raw)
	}
	assert.Equal(t, "1000000", parsed("max=99999999999").Max, "capped")
	assert.Equal(t, "5", parsed("min=5&max=NaN").Min, "one end survives the other")
	assert.Empty(t, parsed("min=5&max=NaN").Max)
}

func TestARangeReplacesThePresetAndTheCanonicalAddressDropsIt(t *testing.T) {
	f := parsed("price=free&min=5&max=20")
	assert.Empty(t, f.Price)
	assert.Equal(t, "/?max=20&min=5", f.ShareURL())
	assert.Equal(t, "/?price=free", parsed("price=free").ShareURL())
	assert.Equal(t, "/?max=20&min=5", templates.Filters{Price: "free"}.WithRange("5", "20").ShareURL())

	r := hashRouter(t)
	w := get(t, r, "/?price=free&min=5.0&max=20")
	require.Equal(t, http.StatusFound, w.Code)
	assert.Equal(t, "/?max=20&min=5", w.Header().Get("Location"))
	assert.Equal(t, http.StatusOK, get(t, r, "/?max=20&min=5").Code, "and the canonical address is stable")
}

func TestARangeIsCarriedByEveryLink(t *testing.T) {
	f := parsed("min=5&max=20&q=x&cur=EUR")
	assert.Contains(t, f.FragmentURL(2), "min=5")
	assert.Contains(t, f.FragmentURL(2), "max=20")
	assert.Contains(t, f.PageURL(2), "min=5")
	assert.Contains(t, f.WithTag("2d").ShareURL(), "min=5")
	assert.Contains(t, f.WithKindSet("games").ShareURL(), "max=20")
	assert.Contains(t, f.WithLike("1", "games").ShareURL(), "min=5")
	assert.Contains(t, f.FeedURL(), "min=5")
	cleared := f.ChipsCleared()
	assert.False(t, cleared.HasRange(), "Clear all removes the range as it removes the other active filters")
	assert.False(t, f.Cleared().HasRange())
	assert.True(t, f.HasChips(""))
	assert.Equal(t, 1, f.ChipCount())
}

func TestARangeCountsAsASearch(t *testing.T) {
	req := func(target string) *http.Request { return httptest.NewRequest(http.MethodGet, target, nil) }
	assert.True(t, isSearchRequest(req("/?min=5"), "/"))
	assert.True(t, isSearchRequest(req("/results?max=20&page=1"), "/results"))
	assert.False(t, isSearchRequest(req("/?min=abc"), "/"), "junk is not a narrowing")
	assert.False(t, isSearchRequest(req("/results?min=5&page=2"), "/results"), "later pages are the same search")

	same := req("/results?min=5&max=20&cur=EUR&page=1")
	same.Header.Set("HX-Request", "true")
	same.Header.Set("HX-Current-URL", "http://x/?max=20.0&min=5")
	assert.False(t, isSearchRequest(same, "/results"), "a currency change over the same range is the same search")

	changed := req("/results?min=6&max=20&page=1")
	changed.Header.Set("HX-Request", "true")
	changed.Header.Set("HX-Current-URL", "http://x/?max=20&min=5")
	assert.True(t, isSearchRequest(changed, "/results"))
}

func TestRangeFilterReachesTheResultsAndTheForms(t *testing.T) {
	r := hashRouter(t)
	body := get(t, r, "/?max=1000").Body.String()
	assert.Contains(t, body, `name="max" value="1000"`)
	assert.Contains(t, body, "Up to $1,000")
	assert.Contains(t, body, `<option value="range" selected>Custom range</option>`)

	frag := get(t, r, "/results?min=0.5&page=1")
	assert.Equal(t, "/?min=0.5", frag.Header().Get("HX-Push-Url"))
}
