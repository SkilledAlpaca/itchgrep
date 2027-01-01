package templates

import (
	"net/url"
	"strings"

	"itchgrep/pkg/models"
)

// The search guide at /help is the long form of the How to search popup: the
// same syntax with more examples, a list of what each filter does, and answers
// to the questions people ask. Every example is a link that runs that search,
// and TestGuideExamplesDoWhatTheyClaim (in internal/web) parses each one with
// the real search, so the words cannot drift from the code.

// GuidePath is where the guide lives.
const GuidePath = "/help"

// GuideTitle and GuideDescription are the page's title and meta description.
const (
	GuideTitle       = "How to Search itch.io Games and Assets — itchgrep"
	GuideDescription = "How to search itchgrep: words, exact phrases, tags, filters, and answers to common questions, with examples you can run."
)

// GuideExample is one row of the Examples list: the search a link runs, how the
// search is drawn, and what it does.
type GuideExample struct {
	Query string
	Parts []helpPart
	Text  string
}

// Href is the link that runs the search.
func (e GuideExample) Href() string { return "/?q=" + url.QueryEscape(e.Query) }

// GuideExamples are the rows of the Examples list.
func GuideExamples() []GuideExample {
	return []GuideExample{
		{"knight", []helpPart{{"knight", false}}, "Matches titles, authors, descriptions, and tags. Every word must match. Small typos are fine."},
		{`"dark fantasy"`, []helpPart{{`"dark fantasy"`, false}}, "Finds that exact phrase in titles, descriptions, and tags."},
		{"#pixel art", []helpPart{{"#", true}, {"pixel art", false}}, "Shows only listings with that tag. Tags can have more than one word."},
		{"-#horror", []helpPart{{"-#", true}, {"horror", false}}, "Hides listings with that tag."},
		{"knight #pixel art -#horror", []helpPart{{"knight ", false}, {"#", true}, {"pixel art ", false}, {"-#", true}, {"horror", false}}, "Combines words and tags. " + helpLimitSentence()},
		{"tilset", []helpPart{{"tilset", false}}, "A misspelled word still finds tilesets."},
	}
}

// GuideTerm is one entry of the filter list: the control and what it does.
type GuideTerm struct {
	Term string
	Text string
}

// GuideData is what the loaded data offers, so the guide describes only the
// controls the site shows. The zero value is data with none of them.
type GuideData struct {
	// MoreKinds are the more categories the data holds (models.MoreKinds order).
	MoreKinds []string
	// HasGems is set when the Hidden gems sort is offered.
	HasGems bool
	// Details are the More filters choices the data offers, nil for none.
	Details *DetailChoices
}

// GuideFilters is the list under "What Each Filter Does", in the order the
// controls appear. A feature that adds a control adds a line here, and shows it
// only when the data has what the control needs, as the page does.
func GuideFilters(d GuideData) []GuideTerm {
	terms := []GuideTerm{{"All, Assets, Games", "Choose what to search. All searches both."}}
	if len(d.MoreKinds) > 0 {
		terms[0] = GuideTerm{"All, Assets, Games", "Choose what to search. All searches every category."}
		terms = append(terms, GuideTerm{"More", "Opens the other categories: " + kindList(d.MoreKinds) + ". Choose one to search only that category."})
	}
	terms = append(terms,
		GuideTerm{"Price", "Shows only free, under $5, under $20, paid, or a price range you set."},
		GuideTerm{"Currency", "Shows prices in another currency, and sets the currency of a price range. Converted prices use the rate shown beside them."},
		GuideTerm{"Sort", "Popular follows itch.io’s own order. Recently added lists what itchgrep found most recently, for assets only. Cheapest and A–Z are what they say. With a search, Best match comes first."},
	)
	if d.HasGems {
		terms = append(terms, GuideTerm{"Hidden gems", "A choice in Sort. It shows only listings with " + models.GemsRule() + ", best first."})
	}
	terms = append(terms,
		GuideTerm{"Tags", "Choose a tag to show only listings with it. Choose Hide to leave them out. Selected tags appear next to “Showing”."},
		GuideTerm{"Author", "Select an author’s name on a card to see only their listings."},
		GuideTerm{"Similar", "Select Similar on a card to see listings that share its tags."},
		GuideTerm{"Explicit listings", "Hidden until you choose Show beside the result count. A search for an explicit tag shows them."},
	)
	if names := d.Details.names(); len(names) > 0 {
		terms = append(terms, GuideTerm{"More filters", "Narrows the results by " + joinWords(names) + ". Each list holds only choices that some listing has. A listing without these details is left out when you choose one."})
	}
	return terms
}

// kindList is the labels of the kinds as a sentence list.
func kindList(kinds []string) string {
	names := make([]string, len(kinds))
	for i, k := range kinds {
		names[i] = models.KindLabel(k)
	}
	return joinWords(names)
}

// joinWords is "a", "a and b", "a, b, and c".
func joinWords(words []string) string {
	switch len(words) {
	case 0:
		return ""
	case 1:
		return words[0]
	case 2:
		return words[0] + " and " + words[1]
	}
	return strings.Join(words[:len(words)-1], ", ") + ", and " + words[len(words)-1]
}

// names is what the More filters panel has a choice of, in the panel's order, in
// words.
func (d *DetailChoices) names() []string {
	if d == nil {
		return nil
	}
	var out []string
	for _, g := range []struct {
		name string
		n    int
	}{{"platform", len(d.Platforms)}, {"engine", len(d.Engines)}, {"license", len(d.Licenses)}, {"session length", len(d.Sessions)},
		{"input", len(d.Inputs)}, {"language", len(d.Languages)}, {"accessibility", len(d.Access)}} {
		if g.n > 0 {
			out = append(out, g.name)
		}
	}
	return out
}
