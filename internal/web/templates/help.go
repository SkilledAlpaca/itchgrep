package templates

import "fmt"

// AboutSearchHref is the Search section of About, where the "?" button leads
// without scripting and where the popup's "More about itchgrep" link ends up.
const AboutSearchHref = "/about#about-search"

// HelpShortcutKey is the localStorage key that remembers the "Use both keyboard
// shortcuts" choice (Shift + / and Ctrl + F). It is spelled out here and in
// app.js, and a test keeps the two the same.
const HelpShortcutKey = "itchgrep-shortcut"

// helpExample is one row of the How to search popup: the text a button puts in
// the search box, how it is drawn, and what it does. Marks flags the "#" and
// "-#" prefixes, which are drawn in the accent color.
type helpExample struct {
	Query string
	Parts []helpPart
	Text  string
}

type helpPart struct {
	Text string
	Mark bool
}

// helpExamples are the five rows. Each one is parsed by the real search in
// TestHelpExamplesDoWhatTheyClaim, so the words cannot drift from the code.
func helpExamples() []helpExample {
	return []helpExample{
		{"knight", []helpPart{{"knight", false}}, "Matches titles, authors, descriptions, and tags. Small typos are fine."},
		{`"dark fantasy"`, []helpPart{{`"dark fantasy"`, false}}, "Finds that exact phrase."},
		{"#pixel art", []helpPart{{"#", true}, {"pixel art", false}}, "Shows only listings with that tag. Pick from the list as you type."},
		{"-#horror", []helpPart{{"-#", true}, {"horror", false}}, "Hides listings with that tag."},
		{"knight #pixel art -#horror", []helpPart{{"knight ", false}, {"#", true}, {"pixel art ", false}, {"-#", true}, {"horror", false}}, "Combines them. " + helpLimitSentence()},
	}
}

// helpLimitSentence is the tag limits, from the constants the filters enforce.
func helpLimitSentence() string {
	if MaxTags == MaxNotTags {
		return fmt.Sprintf("You can use up to %s of each kind of tag.", numberWord(MaxTags))
	}
	return fmt.Sprintf("You can show up to %s tags and hide up to %s.", numberWord(MaxTags), numberWord(MaxNotTags))
}
