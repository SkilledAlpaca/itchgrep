# Accessibility statement

This statement describes the accessibility of [itchgrep.com](https://itchgrep.com/),
which this repository builds and serves.

## Commitment

itchgrep is meant to be usable by everyone, including people who use
keyboards, screen readers, magnification, or high-contrast settings. The
project treats an accessibility barrier as a bug and fixes it like one.

## Conformance status

itchgrep aims to conform to the
[Web Content Accessibility Guidelines (WCAG) 2.2](https://www.w3.org/TR/WCAG22/)
at Level AA. Conforming means every Level A and Level AA success criterion is
met, or doesn't apply to the content, on every page in scope.

The site was last evaluated on 2026-12-27, on the current design, with the
automated and manual checks listed under
[Evaluation method](#evaluation-method). That evaluation found and fixed a
number of failures, listed under [Fixed in the 2026-12-27 evaluation](#fixed-in-the-2026-12-27-evaluation).
It was done by the people who build the site, using emulation in browsers and
no real assistive technology (see [Known limitations](#known-limitations)), so
the claim stays an aim, not a certification.

The site doesn't claim Level AAA; see [Known limitations](#known-limitations).

## Scope

The statement covers every page of itchgrep.com that this repository's web
server renders: search results, tag pages, the New page, saved assets,
the about and stats pages, and the error pages.

It excludes third-party content that the site displays but doesn't author:
asset titles, descriptions, thumbnails, and author names, which come from
itch.io unchanged. Their alternative text, language, and wording are outside
the site's control. The site does hide decorative thumbnails from assistive
technology, because each card's title link already names the asset.

## Evaluation method

The 2026-12-27 evaluation checked the current design against the WCAG 2.2
Level A and Level AA success criteria. Everything below was run against a
build of the site in a container, with fixture data, in headless browsers.

Automated checks:

- axe-core, run with the `wcag2a`, `wcag2aa`, `wcag21a`, `wcag21aa`,
  `wcag22aa`, and best-practice rule sets, across every page type and in both
  the light and dark themes, at 1280 px and 320 px viewport widths, in
  Chromium.
- Overflow checks at seven widths from 320 px to 1920 px, with long and
  unbroken titles, author names, and queries.
- A page-by-page run with JavaScript turned off, at 390 px and 1280 px.
- A random-input run (four seeds of 300 steps each, half at 390 px) of clicks,
  keys, typing, history, and viewport changes, looking for script errors, lost
  focus, and layout failures.

Manual checks, with screenshots reviewed by a person:

- Keyboard-only walkthroughs of the search page and its controls, including
  focus order, focus visibility, and where focus lands after each in-page
  update: the Price, Sort, and Currency selects (arrow keys and the mouse), the
  catalog tabs, Clear all, the skip link, and Undo on Saved.
- Reflow at 320, 390, 768, and 1280 px, in both themes; text at 200% size;
  and the WCAG 1.4.12 text-spacing overrides.
- The same select, focus, and Currency checks in Chromium, Firefox, and
  WebKit.
- Forced-colors mode, rendered in Chromium's emulation: the selected tab, the
  current page in the header, the pressed buttons, and the selected theme icon
  in both color schemes.
- Print output, rendered with print media emulated while the dark theme is on.
- Motion: the 404 tumbleweed and the search box's typed hint.
- Contrast of the focus ring on light and dark cover images.
- Code review of the templates, stylesheet, and script for criteria that
  scripts can't test, such as timing, shortcuts, pointer handling, and motion.

Behavior worth knowing about:

- Changing Price, Sort, or Currency updates the results at once, and so does
  an arrow key on a closed select. Focus stays on that select, and a quick
  series of presses ends on the last choice. Choosing "Custom range" with the
  mouse moves the cursor to Min; with the keyboard, focus stays on the select
  so the next arrow key still works.
- Each catalog tab shows a rounded count after its label ("Assets 176K"). A
  screen reader hears the label first and then the exact number, as in
  "Assets, 175,834 results"; the rounded form is hidden from it so the figure
  is not read twice. The count is in the muted text color, which has at least
  5.5:1 contrast against the page and against a pressed tab in both themes.
- After you choose a catalog tab, focus stays on that tab. After other
  updates, such as Clear all, focus goes to the line above the results, which
  is shown while it has focus.
- On Saved, the Undo bar stays until the next removal, until you use it, or
  until you leave the page.
- The infinite scroll button, and the full width button in the header, show a
  tip on hover and on keyboard focus. Escape hides it, also while the pointer is
  on it. On a touch screen, a tap shows it for about two seconds. With infinite
  scroll on, each page that loads on its own is announced politely, for example
  "Showing 72 of 1,521".
- The 404 tumbleweed rolls in once, in under five seconds, and rests. It
  doesn't move when your system asks for reduced motion.
- The search box has a "How to search" button that opens a dialog, and the
  Shift + / shortcut opens it too. That shortcut is ignored while you type.
  Ctrl + F (Command + F on a Mac) moves focus to the search box, selects its
  text, and scrolls it into view. When the box already has focus, the key is
  left alone, so pressing it twice opens the browser's own find. Pages without a
  search box, and pages without JavaScript, keep the browser's find. The dialog
  lists both shortcuts, describes the infinite scroll and full width buttons, and
  has one "Use both keyboard shortcuts" checkbox that turns the shortcuts off
  (WCAG 2.1.4). The choice is kept in your browser's local storage, and the
  button always works. The search box carries `aria-keyshortcuts` while the
  shortcut is on. Without JavaScript the button is a link to the search section
  of the About page. On the home page the empty search box types an example as
  its hint for under five seconds. It stops the moment you focus or type, it
  doesn't run when your system asks for reduced motion, and screen readers
  aren't told about it.

### Fixed in the 2026-12-28 follow-up

- A busy or not-ready answer to Load more, infinite scroll, a filter, a menu, or
  a search used to replace the results (or the cards) with a notice, and left the
  menu and address on a choice that wasn't shown. The page now stays as it was,
  with a message and Try again (WCAG 3.2.2, 4.1.3).
- In Firefox, choosing a tag from the "#" finder with Enter moved focus out of
  the search box, so a second Enter removed the tag. Keyboard use is now read
  from the key press, not from the click's detail.
- In forced-colors mode with a light scheme, the selected sun or moon icon was
  nearly invisible.
- On the Stats page at 320 px with 200% text, the figures broke inside words.
  They stack in one column when there is little room.
- "Hide" in the tag list showed only under the pointer or on focus, while the
  help line said to choose it. It is now always visible, in the color of the
  counts.
- The status line said "Exclusion limit reached" where the page says "Hide limit
  reached".

### Fixed in the 2026-12-27 evaluation

- Changing Price, Sort, or Currency, with the keyboard or the mouse, moved focus
  to the results heading (WCAG 3.2.2, 2.4.3). Focus now stays on the select.
- Choosing a catalog tab moved focus to a hidden heading. Focus now stays on the
  tab, and the heading, when focus does land there, is visible.
- The save star's focus ring vanished on some cover images. It's now a white ring
  inside a dark one.
- In forced-colors mode, tabs that weren't selected looked selected, and the
  current page in the header disappeared. Both use system colors now.
- Changing "Currency" with the tag list open could leave the list spilled down
  the page, and the keyboard could reload the whole page. Both are fixed.
- Tag names were cut off at large text sizes, with text spacing, and on phones.
  Names now wrap, and the open list is one column on a narrow screen.
- The infinite scroll button could drop onto a line of its own.
- Printing from the dark theme gave pale text and banded rows.
- The 404 tumbleweed moved forever (WCAG 2.2.2).
- The Undo bar on Saved disappeared after about eight seconds.
- Several messages used tag slugs or odd phrases ("for by Author", "for not
  tag"). They use tag names and plain phrases now.
- The no-script "Show all tags" page listed the first ten tags twice, an unknown
  tag showed two messages, and the Stats chart tip was outside all landmarks.

## Known limitations

- No testing with real screen readers. Announcements were inferred from the
  accessibility tree and ARIA semantics, not heard.
- No testing on real phones or tablets. Touch behavior was checked with
  emulated touch in Chromium, and phone widths with emulated viewports.
- Chromium, Firefox, and WebKit (through Playwright) were used for the select,
  focus, and Currency checks. The rest was checked in Chromium only. Safari on
  a Mac and Firefox on a phone weren't tested.
- Zoom was emulated with viewport sizes and a doubled root font size, not real
  browser zoom or operating-system text scaling.
- Forced-colors mode was rendered through Chromium's emulation, not Windows
  High Contrast. Print was rendered by emulating print media, not on a printer.
- No testing with speech input or switch access.
- Some supplementary details are available only in tooltips (`title`
  attributes) and aren't reachable by keyboard or touch, such as the exact
  count behind a rounded tag count like "32K".
- A few small touch targets, such as the author links on result cards, meet
  the Level AA 24 px minimum only through the spacing exception.
- Long asset titles on result cards are clamped to two lines. The full title is
  in each link's accessible name.
- An arrow key on a closed select updates the results while you're still
  choosing. WCAG 3.2.2 allows that because the page says controls apply when
  changed, but some people may prefer to open the list first.

### Level AAA

Level AAA isn't claimed. Notable Level AAA criteria that the site doesn't meet:

- 1.4.6 Contrast (Enhanced): secondary text, such as tag counts and
  placeholders, aims for 4.5:1 and doesn't meet 7:1.
- 2.5.5 Target Size (Enhanced): some small controls, such as the links in a
  long tag list, are smaller than 44 px.
- 2.4.9 Link Purpose (Link Only): tag links need
  their surrounding context to be understood.
- 3.1.3 Unusual Words, 3.1.4 Abbreviations, and 3.3.5 Help.

## Compatibility

The site is designed for current versions of evergreen browsers. Searching and
filtering work without JavaScript, because every control is a plain link or
form. The saved-assets page stores its list in your browser and needs
JavaScript; it says so when scripting is off. Controls that only the script can
work, such as the save stars, the "How to search" button, the infinite scroll button,
and the full width button, are shown only once the script has started. If the
script fails to load or stops with an error, the page shows the plain forms and
links in their place: Apply buttons beside Price, Sort, and Currency, and the
"?" link to the About page. When a search, Load more, a filter, or a menu
change fails to load, including when the site answers that it is busy or has no
index yet, the results, filters, address, and page title stay as they were and a
message with a Try again button appears near the results (right above the Load
more button for more results). The message is a live alert, so it is announced
once, and focus stays where it was. A menu that you changed goes back to the
value the results show, and Try again sends the same request again. Infinite
scroll doesn't ask again on its own after a refusal until you press Load more
or Try again, or the time the server asked for (at least two seconds) has
passed. If the tag list can't be loaded, the failure is announced and a Try
again button appears in the list. A page that can't be opened at all, or that
loads with JavaScript off, shows the server's own notice. The disclaimer sits in a complementary landmark named "About
this index", so no content is outside a landmark. Print output leaves out the
header controls, filters, buttons, and footer links, in dark text on white. A
theme change in one tab, and a change to the saved list, reach your other open
tabs.

## Technical specifications

The site relies on these technologies to conform with WCAG:

- HTML
- CSS
- WAI-ARIA
- JavaScript, which is optional except on the saved-assets page

## Feedback

If you hit an accessibility barrier, or you think this statement is wrong,
[open an issue](https://github.com/SkilledAlpaca/itchgrep/issues) on GitHub.
Include:

- The page address and what you were trying to do.
- What happened and what you expected.
- Your browser, operating system, and any assistive technology.

Accessibility reports are triaged ahead of feature requests. This is a
one-person project, so replies can take a few days.

## How this is maintained

Accessibility checks are part of reviewing every change that touches the user
interface. The site is re-evaluated after significant UI changes, and this
statement is updated when the result changes.
