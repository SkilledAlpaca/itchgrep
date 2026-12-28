package web

import (
	"fmt"
	"itchgrep/internal/web/templates"
	"itchgrep/pkg/models"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

// The search box finds tags as well as text: "knight #low poly -#horror" is the
// text "knight", the tag Low-poly required, and the tag Horror hidden. The
// browser helps while typing, but this is the one parser, so the same words do
// the same thing with scripting off, in a pasted link, and in the htmx path.

// maxTagWords is the longest tag name, in words, that "#" will try to match.
// Real names run to three words; a few more costs nothing, and a bound keeps a
// pathological query from becoming a quadratic scan.
const maxTagWords = 6

// maxNoteName bounds how much of a mistyped tag a message repeats.
const maxNoteName = 40

// vocabulary maps the keys people type onto slugs. A slug's own key beats
// another tag's readable-name key, so "#3d" can never resolve to something that
// merely reads like it.
type vocabulary struct {
	slugs map[string]string
}

func newVocabulary(slugs []string) *vocabulary {
	v := &vocabulary{slugs: make(map[string]string, 2*len(slugs))}
	add := func(key, slug string) {
		if key == "" {
			return
		}
		if _, taken := v.slugs[key]; !taken {
			v.slugs[key] = slug
		}
	}
	for _, slug := range slugs {
		add(templates.TagKey(slug), slug)
	}
	for _, slug := range slugs {
		add(templates.TagKey(templates.TagName(slug)), slug)
	}
	return v
}

// resolve is the slug a typed name stands for.
func (v *vocabulary) resolve(name string) (string, bool) {
	slug, ok := v.slugs[templates.TagKey(name)]
	return slug, ok
}

// vocabState is the handler's cached vocabulary, rebuilt only when a publish
// changes the tag list. The data time is the cheap, already-trusted signal.
type vocabState struct {
	vocabMu sync.Mutex
	vocab   *vocabulary
	vocabAt time.Time
}

func (h *handler) vocabularyFor() *vocabulary {
	stamp := h.cache.DataUpdatedTime()
	h.vocabMu.Lock()
	defer h.vocabMu.Unlock()
	if h.vocab == nil || !h.vocabAt.Equal(stamp) {
		h.vocab = newVocabulary(h.cache.TagVocabulary())
		h.vocabAt = stamp
	}
	return h.vocab
}

// word is one run of non-space characters, with whether it touches a quoted
// phrase. Words in a phrase are never tags: "c# #unity" in quotation marks asks
// for the phrase.
type word struct {
	text   string
	quoted bool
}

// splitWords cuts a query into words and marks the ones that belong to a
// closed pair of straight quotes, which is what the search itself treats as a
// phrase. An unclosed quote is ordinary text, as it is there.
func splitWords(q string) []word {
	quotes := strings.Count(q, `"`)
	paired := quotes - quotes%2

	var words []word
	var cur strings.Builder
	inPhrase, quoted, seen := false, false, 0
	flush := func() {
		if cur.Len() > 0 {
			words = append(words, word{text: cur.String(), quoted: quoted})
			cur.Reset()
		}
		quoted = false
	}
	for _, r := range q {
		switch {
		case unicode.IsSpace(r):
			flush()
		case r == '"' && seen < paired:
			seen++
			inPhrase = !inPhrase
			quoted = true
			cur.WriteRune(r)
		default:
			if inPhrase {
				quoted = true
			}
			cur.WriteRune(r)
		}
	}
	flush()
	return words
}

// tokenStart reports whether a word opens a tag token, and whether it hides.
// The rest of the word is the first piece of the name. A "#" inside the name
// ("C#", "#c#", "##") means the word is plain text, not a tag.
func tokenStart(w word) (rest string, hide, ok bool) {
	if w.quoted {
		return "", false, false
	}
	t := w.text
	if strings.HasPrefix(t, "-") {
		hide = true
		t = t[1:]
	}
	if !strings.HasPrefix(t, "#") {
		return "", false, false
	}
	rest = t[1:]
	if strings.ContainsRune(rest, '#') {
		return "", false, false
	}
	return rest, hide, true
}

// hashToken is one "#" token: a known tag, or the name of an unknown one.
type hashToken struct {
	slug    string
	hide    bool
	unknown string
}

// hashParse is what one search text turns into.
type hashParse struct {
	// Text is the search text with every token taken out; the input itself,
	// untouched, when there was none.
	Text string
	// Tokens are the tokens in the order typed. A bare "#" is not one: it names
	// nothing, so it is dropped without a message.
	Tokens []hashToken
	// Found reports whether the text held any "#" token, bare ones included.
	Found bool
}

// parseHashTags takes the "#tag" and "-#tag" tokens out of a search text. A
// token runs to the next token, a phrase, or the end of the text, and the
// longest run of its words that names a tag wins, so "#low poly knight" is
// Low-poly and the text "knight". An unknown name is reported and its first
// word is dropped; the words after it stay in the text.
//
// The result is a fixed point: its Text holds no token, so parsing it again
// changes nothing, which is what keeps the redirect to the canonical address
// from looping.
func parseHashTags(q string, v *vocabulary) hashParse {
	if !strings.Contains(q, "#") {
		return hashParse{Text: q}
	}
	words := splitWords(q)
	out := hashParse{}
	var keep []string
	for i := 0; i < len(words); {
		rest, hide, ok := tokenStart(words[i])
		if !ok {
			keep = append(keep, words[i].text)
			i++
			continue
		}
		out.Found = true
		body := []string{rest}
		for j := i + 1; j < len(words) && len(body) < maxTagWords; j++ {
			if _, _, starts := tokenStart(words[j]); starts || words[j].quoted || strings.Contains(words[j].text, "#") {
				break
			}
			body = append(body, words[j].text)
		}
		if body[0] == "" {
			i++
			continue
		}
		used := 0
		for n := len(body); n > 0 && used == 0; n-- {
			if slug, found := v.resolve(strings.Join(body[:n], " ")); found {
				out.Tokens = append(out.Tokens, hashToken{slug: slug, hide: hide})
				used = n
			}
		}
		if used == 0 {
			out.Tokens = append(out.Tokens, hashToken{hide: hide, unknown: clipName(body[0])})
			used = 1
		}
		i += used
	}
	if !out.Found {
		out.Text = q
		return out
	}
	out.Text = strings.Join(keep, " ")
	return out
}

func clipName(s string) string {
	if utf8.RuneCountInString(s) <= maxNoteName {
		return s
	}
	return string([]rune(s)[:maxNoteName]) + "…"
}

// searchNotes are the plain sentences a "#" search owes the visitor: tags that
// do not exist, and tags left out because a limit was reached.
type searchNotes struct {
	Lines []string
}

// applyHashTags folds the tokens in the filters' text into the filters. Tags
// already applied are left alone, a tag asked for both ways follows the last
// instruction (the rule the URL parameters use), and the limits on shown and
// hidden tags hold: when one is hit the visitor is told once per kind, and the
// tag that did not fit is not left in the text as a search word.
// The second result says whether the text held any token at all.
func applyHashTags(f templates.Filters, v *vocabulary) (templates.Filters, searchNotes, bool) {
	p := parseHashTags(f.Query, v)
	if !p.Found {
		return f, searchNotes{}, false
	}
	var notes searchNotes
	var unknown []string
	said := map[string]bool{}
	var showFull, hideFull bool
	for _, t := range p.Tokens {
		switch {
		case t.unknown != "":
			if !said[t.unknown] {
				said[t.unknown] = true
				unknown = append(unknown, fmt.Sprintf("No tag is called “#%s”.", t.unknown))
			}
		case t.hide && f.HasNotTag(t.slug), !t.hide && f.HasTag(t.slug):
		case t.hide && f.AtNotTagLimit():
			hideFull = true
		case !t.hide && f.AtTagLimit():
			showFull = true
		case t.hide:
			f = f.WithNotTag(t.slug)
		default:
			f = f.WithTag(t.slug)
		}
	}
	notes.Lines = unknown
	if showFull {
		notes.Lines = append(notes.Lines, templates.ShowLimitNote())
	}
	if hideFull {
		notes.Lines = append(notes.Lines, templates.HideLimitNote())
	}
	if len(notes.Lines) > 0 {
		f.Typed = f.Query
	}
	f.Query = clampQuery(p.Text)
	if f.Sort == models.SortRelevance && f.Query == "" {
		f.Sort = ""
	}
	return f, notes, true
}
