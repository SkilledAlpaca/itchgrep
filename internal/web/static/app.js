// ------------------------------------------------------- release check --
//
// The edge caches page HTML and fragments independently, so for up to an hour
// after a deploy a page from one release can fetch fragments from the next.
// They disagree about markup (which element carries hx-target, what the
// sidebar looks like), and swapping one into the other once nested the whole
// results region inside a tag link. Every fragment names its release in
// X-Itchgrep-Build and every page in <meta name="itchgrep-build">; when they
// differ the swap is cancelled and the visitor gets a full page of the new
// release instead.
//
// One forced navigation per target build per tab: if the page that comes back
// is still the old one (a stale edge copy), the next mismatch swaps as usual
// rather than looping. A navigation only follows a tap, never happens on its
// own, so even without sessionStorage (the guard is then per page load) it
// cannot spin.
var reloadedFor = {};

function pageBuild() {
	var meta = document.querySelector('meta[name="itchgrep-build"]');
	return meta ? meta.getAttribute('content') : '';
}

// The page-level address of a fragment request: HX-Push-Url when the server
// sent one, else /results?... becomes /?... (without the implicit page=1).
// /results/tags and later pages have no page of their own to go to; the
// caller reloads.
function pageForFragment(evt) {
	var xhr = evt.detail.xhr;
	var pushed = xhr.getResponseHeader('HX-Push-Url');
	if (pushed && pushed.indexOf('/') === 0 && pushed.indexOf('//') !== 0) return pushed;
	var info = evt.detail.pathInfo;
	var path = (info && info.requestPath) || '';
	if (path.indexOf('/results?') !== 0) return '';
	var parts = path.slice('/results?'.length).split('&');
	var kept = [];
	for (var i = 0; i < parts.length; i++) {
		// A later page comes from infinite scroll: reload the page the
		// visitor is on rather than open that batch on its own.
		if (parts[i].indexOf('page=') === 0 && parts[i] !== 'page=1') return '';
		if (parts[i] !== 'page=1' && parts[i] !== '') kept.push(parts[i]);
	}
	return kept.length ? '/?' + kept.join('&') : '/';
}

function alreadyReloadedFor(build) {
	var key = 'itchgrep-reload-' + build;
	if (reloadedFor[build]) return true;
	reloadedFor[build] = true;
	try {
		if (window.sessionStorage.getItem(key)) return true;
		window.sessionStorage.setItem(key, '1');
	} catch (e) {
		// No storage: the in-memory flag above still stops a loop within
		// this page load; the navigation itself happens once.
	}
	return false;
}

function releaseMismatch(evt) {
	var xhr = evt.detail.xhr;
	var theirs = xhr && xhr.getResponseHeader && xhr.getResponseHeader('X-Itchgrep-Build');
	var ours = pageBuild();
	if (!theirs || !ours || theirs === ours) return false;
	if (alreadyReloadedFor(theirs)) return false;
	evt.detail.shouldSwap = false;
	evt.detail.isError = false;
	var dest = pageForFragment(evt);
	if (dest) {
		window.location.assign(dest);
	} else {
		window.location.reload();
	}
	return true;
}

// htmx discards non-2xx responses without swapping, and a 503 stays that way:
// a refused request (the site is busy, or has no index yet) leaves the page as
// it is, and the request error box below says so and offers Try again. Swapping
// the notice in would replace results the visitor is reading, and the address
// the server pushed would no longer match them. A 400 is still swapped: a page
// number that is not one, whose notice replaces the list it asked for.
//
// The release check comes first: nothing below should act on a response the
// page is about to discard.
document.addEventListener('htmx:beforeSwap', function (evt) {
	if (releaseMismatch(evt)) return;
	var status = evt.detail.xhr.status;
	if (status === 400) {
		evt.detail.shouldSwap = true;
		evt.detail.isError = false;
	}
	if (evt.detail.shouldSwap) {
		rememberLoadMoreFocus(evt);
	} else {
		loadMoreAfter = null;
	}
});

// Spelled out as getDate/getMonth/etc rather than toLocaleString: those
// read in whatever zone the browser is already in, with no Intl call and
// no locale-dependent reordering of day/month/year to fight - which also
// keeps the result in the same "Dec 27, 2026, 10:55" layout as every other
// date on the site, so a converted timestamp reads as the same kind of string
// as the one it replaced rather than a foreign one.
var MONTH_NAMES = [
	'Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun',
	'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec'
];

function pad2(n) {
	return n < 10 ? '0' + n : String(n);
}

function formatLocalDateTime(when) {
	return MONTH_NAMES[when.getMonth()] + ' ' + when.getDate() + ', ' +
		when.getFullYear() + ', ' + pad2(when.getHours()) + ':' + pad2(when.getMinutes());
}

// The dates in the header and the index line are written in UTC by the server,
// because the page is shared through the edge cache. A visitor west of Greenwich
// reads tomorrow's date there in the evening, so this rewrites each one, in the
// same "Dec 27, 2026" form, as the date where the visitor is. It is computed from
// the datetime value every time, so running it again changes nothing.
function formatLocalDate(when) {
	return MONTH_NAMES[when.getMonth()] + ' ' + when.getDate() + ', ' + when.getFullYear();
}

// The Stats page uses the same rewrite for the dates of an index update, so one
// update has one date everywhere on it. An element that cannot hold a datetime
// attribute (an SVG label) says its instant in data-when, and its form in
// data-local-date: "md" for "Dec 27", "my" for "Dec 2026", empty for the whole
// date. A chart tip (data-tip with data-when) starts with its date and a colon.
// A span with data-local-note holds a phrase about the dates that is only true
// in UTC ("Dates are UTC."), and takes the phrase for the reader's zone.
function formatLocalDateAs(when, form) {
	if (form === 'md') return MONTH_NAMES[when.getMonth()] + ' ' + when.getDate();
	if (form === 'my') return MONTH_NAMES[when.getMonth()] + ' ' + when.getFullYear();
	return formatLocalDate(when);
}

function localizeDates(root) {
	var nodes = root.querySelectorAll('[data-local-date]');
	for (var i = 0; i < nodes.length; i++) {
		var when = new Date(nodes[i].getAttribute('datetime') || nodes[i].getAttribute('data-when'));
		if (isNaN(when.getTime())) continue;
		var text = formatLocalDateAs(when, nodes[i].getAttribute('data-local-date'));
		if (nodes[i].textContent !== text) nodes[i].textContent = text;
	}
	var tips = root.querySelectorAll('[data-tip][data-when]');
	for (var j = 0; j < tips.length; j++) {
		var at = new Date(tips[j].getAttribute('data-when'));
		var tip = tips[j].getAttribute('data-tip');
		var colon = tip.indexOf(': ');
		if (isNaN(at.getTime()) || colon < 0) continue;
		tips[j].setAttribute('data-tip', formatLocalDate(at) + tip.slice(colon));
	}
	var notes = root.querySelectorAll('[data-local-note]');
	for (var k = 0; k < notes.length; k++) {
		var note = notes[k].getAttribute('data-local-note');
		if (notes[k].textContent !== note) notes[k].textContent = note;
	}
}

// This file is deferred, so the page is already parsed: the dates are right
// before the first paint and nothing visibly changes.
localizeDates(document);

// The server renders exact times in UTC because it has no way of knowing the
// reader's zone, and it writes them as dates or as relative labels ("3 days
// ago"). The text of a relative label has to stay relative, or "3 days ago"
// would silently become an absolute local timestamp. Where there is a browser
// to ask, its title - already the UTC absolute - gains the local absolute
// alongside it, so hovering shows both.
//
// Guarded by a marker attribute so a second pass - after an htmx swap that did
// not touch a given element - leaves it alone rather than converting an
// already-local rendering as though it were still UTC.
function localizeTimestamps(root) {
	var nodes = root.querySelectorAll('time[datetime]:not([data-localized])');
	for (var i = 0; i < nodes.length; i++) {
		var when = new Date(nodes[i].getAttribute('datetime'));
		if (isNaN(when.getTime())) continue;
		nodes[i].setAttribute('data-localized', '');
		var originalTitle = nodes[i].getAttribute('title') || '';
		var local = formatLocalDateTime(when);
		nodes[i].title = originalTitle ? local + ' (' + originalTitle + ')' : local;
	}
}

// ------------------------------------------------------- relative times --
//
// Pages are served from caches and revalidated with 304, so the words the
// server wrote ("index updated 2 days ago", "next update in about 3 days") can
// be read long after they were true. The server still writes them, for
// scripting off and for the first paint; this recomputes them from the
// <time datetime> values on load and after every swap, with the same bucket
// rules as Freshness.Label and Freshness.DueLabel (internal/web/templates/
// freshness.go; testdata/freshness_wording.json pins the Go side in CI,
// and a manual Playwright check holds this side to the same table). Text only: no
// live region, so nothing is announced.
var HOUR_MS = 3600000;
var DAY_MS = 24 * HOUR_MS;

// Words for zero through nine, numerals from 10, as the site's copy writes them.
var NUMBER_WORDS = ['zero', 'one', 'two', 'three', 'four', 'five', 'six', 'seven', 'eight', 'nine'];
function numberWord(n) {
	return n >= 0 && n < NUMBER_WORDS.length ? NUMBER_WORDS[n] : String(n);
}

function relativeAgeLabel(ms) {
	if (ms < 0) ms = 0; // a timestamp slightly ahead of this clock is skew
	if (ms < HOUR_MS) return 'less than an hour ago';
	if (ms < 2 * HOUR_MS) return 'an hour ago';
	if (ms < DAY_MS) return numberWord(Math.floor(ms / HOUR_MS)) + ' hours ago';
	if (ms < 2 * DAY_MS) return 'yesterday';
	return numberWord(Math.floor(ms / DAY_MS)) + ' days ago';
}

function relativeDueLabel(ms) {
	if (ms <= 0) return 'any time now';
	if (ms < HOUR_MS) return 'within the hour';
	if (ms < 2 * HOUR_MS) return 'in about an hour';
	if (ms < DAY_MS) return 'in about ' + numberWord(Math.floor(ms / HOUR_MS)) + ' hours';
	if (ms < 2 * DAY_MS) return 'tomorrow';
	return 'in about ' + numberWord(Math.floor(ms / DAY_MS)) + ' days';
}

function refreshRelativeTimes(root) {
	var now = Date.now();
	var times = root.querySelectorAll('time[data-relative]');
	for (var i = 0; i < times.length; i++) {
		var when = Date.parse(times[i].getAttribute('datetime'));
		if (isNaN(when)) continue;
		var kind = times[i].getAttribute('data-relative');
		var text = kind === 'due' ? relativeDueLabel(when - now) : relativeAgeLabel(now - when);
		if (times[i].textContent !== text) times[i].textContent = text;
	}
	// The stale warning: shown from data-stale-at on, which the server computed
	// from the same rule as Freshness.Stale.
	var ages = root.querySelectorAll('[data-stale-at]');
	for (var j = 0; j < ages.length; j++) {
		var at = Date.parse(ages[j].getAttribute('data-stale-at'));
		if (isNaN(at)) continue;
		var stale = now >= at;
		ages[j].classList.toggle('is-stale', stale);
		var warn = ages[j].querySelector('.index-age-warn');
		if (stale && !warn) {
			warn = document.createElement('span');
			warn.className = 'index-age-warn';
			warn.textContent = 'The crawl may have stopped.';
			ages[j].appendChild(document.createTextNode(' '));
			ages[j].appendChild(warn);
		} else if (!stale && warn) {
			warn.remove();
		}
	}
}


// ------------------------------------------------------------------ saved --
//
// Bookmarking a result never reaches the server: itchgrep has no accounts and
// no per-visitor storage of its own, so the only honest place to keep a saved
// list is the browser that asked for it. See /saved and its privacy note.
//
// The key is versioned by name rather than by a schema field, because there
// is nothing to migrate yet and adding one before it is needed is a promise
// this code cannot keep.
var SAVED_KEY = 'itchgrep-saved';

// Caps the list rather than letting it grow without end - a runaway grid on
// /saved would eventually make the page itself unusable. 500 is generous for
// something added a click at a time.
var SAVED_CAP = 500;

// One stored entry as the page reads it, or null when it is not an entry at
// all. The key is the id. Text fields that are not text become empty and a
// missing or odd savedAt becomes 0, so one bad field costs that field and not
// the entry.
function cleanSavedEntry(key, raw) {
	if (!key || !raw || typeof raw !== 'object' || Array.isArray(raw)) return null;
	var entry = { id: key };
	var fields = ['title', 'author', 'link', 'thumb', 'price'];
	for (var i = 0; i < fields.length; i++) {
		entry[fields[i]] = typeof raw[fields[i]] === 'string' ? raw[fields[i]] : '';
	}
	entry.savedAt = typeof raw.savedAt === 'number' && Number.isFinite(raw.savedAt) && raw.savedAt > 0 ? raw.savedAt : 0;
	return entry;
}

// The same cap everywhere the list is read or written: the oldest go first, by
// savedAt, so the list, the count in the nav and what is stored agree.
//
// keepId names an entry that is never dropped: the one being saved. Entries kept
// with a later savedAt than the clock now gives (the clock was set back, or the
// list came from another device) sort after a new save, and would otherwise drop
// the save that was just made.
function capSavedStore(store, keepId) {
	var ids = Object.keys(store);
	var excess = ids.length - SAVED_CAP;
	if (excess <= 0) return store;
	ids = ids.filter(function (id) {
		return id !== keepId;
	});
	ids.sort(function (a, b) {
		return store[a].savedAt - store[b].savedAt;
	});
	for (var i = 0; i < excess && i < ids.length; i++) {
		delete store[ids[i]];
	}
	return store;
}

// readSavedStore and writeSavedStore are the only two places that touch
// localStorage, so every failure mode - disabled storage, a private-browsing
// quota, a value some other script clobbered with non-JSON - is handled in
// one place instead of at every call site. Entries that are not entries are
// left out of what is returned, and the good ones are kept: the next write
// stores the good ones only.
function readSavedStore() {
	var store = {};
	try {
		var raw = window.localStorage.getItem(SAVED_KEY);
		var parsed = raw ? JSON.parse(raw) : {};
		if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return store;
		var keys = Object.keys(parsed);
		for (var i = 0; i < keys.length; i++) {
			var entry = cleanSavedEntry(keys[i], parsed[keys[i]]);
			if (entry) store[keys[i]] = entry;
		}
	} catch (err) {
		return {};
	}
	return capSavedStore(store);
}

// The error of the last write that storage refused, null when the last write
// went through or none was tried. The message for a save that did not stick
// reads it (collections.js), so that a refusal of the list itself is not told as
// a storage problem.
var lastSavedWriteError = null;

function writeSavedStore(store) {
	lastSavedWriteError = null;
	try {
		window.localStorage.setItem(SAVED_KEY, JSON.stringify(store));
	} catch (err) {
		lastSavedWriteError = err || true;
		// Storage disabled, full, or blocked by the browser - the toggle
		// still updates on screen for this load, it just will not persist.
	}
}

function isGameSaved(id) {
	return Object.prototype.hasOwnProperty.call(readSavedStore(), id);
}

// saveGame adds one entry and enforces the cap by savedAt, not by object key
// order: numeric-looking ids (itch.io's are) get reordered ahead of string
// keys by the JS engine regardless of insertion order, so key order is not
// insertion order and cannot be trusted to find the oldest entry.
function saveGame(entry) {
	lastSavedWriteError = null;
	var store = readSavedStore();
	var clean = cleanSavedEntry(String(entry.id), entry);
	if (!clean) return;
	store[clean.id] = clean;
	writeSavedStore(capSavedStore(store, clean.id));
}

function unsaveGame(id) {
	var store = readSavedStore();
	delete store[id];
	writeSavedStore(store);
}

// A title that is empty or only spaces reads "Untitled" wherever it is shown.
// The stored title is left as it was.
function shownTitle(title) {
	return title && title.trim() ? title : 'Untitled';
}

// markSaveButton reflects one card's saved state onto its toggle button,
// shared by every place a button's state changes: initial render, an htmx
// swap, and a click.
function markSaveButton(btn, saved) {
	btn.classList.toggle('is-saved', saved);
	btn.setAttribute('aria-pressed', saved ? 'true' : 'false');
	btn.textContent = saved ? '★' : '☆';
	// The label stays "Save ..." in both states; aria-pressed carries the
	// state. Flipping the label as well announced "Unsave X, pressed", a
	// double negative.
	btn.setAttribute('aria-label', 'Save ' + shownTitle(btn.getAttribute('data-title')));
}

// applySavedState reflects localStorage onto every save button under root.
// Called on load and, per the htmx:afterSwap listener below, after every
// swap - a card that arrives via infinite scroll or a filter change carries
// no saved state of its own, and without this it would always render as
// unsaved even for an asset already on the list.
function applySavedState(root) {
	var buttons = root.querySelectorAll('[data-save-toggle]');
	if (!buttons.length) return;
	var store = readSavedStore();
	for (var i = 0; i < buttons.length; i++) {
		var id = buttons[i].getAttribute('data-game-id');
		if (id) markSaveButton(buttons[i], Object.prototype.hasOwnProperty.call(store, id));
	}
}

// refreshSavedEmptyState shows the "nothing saved yet" notice exactly when
// the grid has no cards left in it - needed because unsaving a card on
// /saved removes it from the grid without a reload, which renderSavedGrid's
// own empty check runs once too early to catch.
function refreshSavedEmptyState() {
	var grid = document.querySelector('[data-saved-grid]');
	var empty = document.getElementById('saved-empty');
	if (!grid || !empty) return;
	empty.hidden = grid.querySelector('.asset') !== null;
}

// renderSavedGrid is /saved's entire reason for having app.js: the server
// rendered an empty grid and a <template> because it has nothing of its own
// to fill either with, so this is the only place the saved list is ever
// turned into cards.
//
// It brings the grid in line with the list rather than drawing it again, so a
// card that stays keeps its place, its focus and the scroll position when
// another tab saves or removes something. A card whose savedAt changed is
// replaced. The cards are newest first, and the ones already there are in that
// order, so a new card goes before the first older one.
function renderSavedGrid() {
	var grid = document.querySelector('[data-saved-grid]');
	var template = document.getElementById('saved-card-template');
	if (!grid || !template) return;

	var store = readSavedStore();
	// collections.js narrows the list to the collection being viewed.
	if (window.itchgrepSavedView) store = window.itchgrepSavedView(store);
	var entries = Object.keys(store).map(function (id) {
		return store[id];
	});
	entries.sort(function (a, b) {
		return b.savedAt - a.savedAt;
	});

	var kept = {};
	var existing = grid.querySelectorAll('.asset');
	for (var i = 0; i < existing.length; i++) {
		var btn = existing[i].querySelector('[data-save-toggle]');
		var id = btn ? btn.getAttribute('data-game-id') : '';
		var entry = id ? store[id] : null;
		if (entry && existing[i].getAttribute('data-saved-at') === String(entry.savedAt)) {
			kept[id] = existing[i];
			continue;
		}
		dropSavedCard(existing[i]);
	}

	for (var j = 0; j < entries.length; j++) {
		if (kept[entries[j].id]) continue;
		var card = template.content.firstElementChild.cloneNode(true);
		fillSavedCard(card, entries[j]);
		card.setAttribute('data-saved-at', String(entries[j].savedAt));
		var before = null;
		var cards = grid.querySelectorAll('.asset');
		for (var k = 0; k < cards.length; k++) {
			if (Number(cards[k].getAttribute('data-saved-at')) < entries[j].savedAt) {
				before = cards[k];
				break;
			}
		}
		grid.insertBefore(card, before);
	}

	refreshSavedEmptyState();
}

// Removes a card, handing focus on first when the card held it, as the Remove
// click does.
function dropSavedCard(card) {
	if (card.contains(document.activeElement)) {
		var next = card.nextElementSibling;
		while (next && !next.matches('.asset')) next = next.nextElementSibling;
		if (!next) {
			next = card.previousElementSibling;
			while (next && !next.matches('.asset')) next = next.previousElementSibling;
		}
		var target = next && next.querySelector('[data-save-toggle]');
		card.remove();
		refreshSavedEmptyState();
		if (!target) target = document.getElementById('saved-empty');
		if (target) target.focus();
		return;
	}
	card.remove();
}

// safeHTTPURL admits only http(s) URLs into href/src attributes. Server-side
// renders get this sanitization from templ; this is the same rule for the one
// path that renders from localStorage instead - a store that outlives bugs
// and is writable by extensions, so a javascript: or data: URL parked there
// must die here rather than become a link.
function safeHTTPURL(url) {
	return /^https?:\/\//i.test(url) ? url : '';
}

// fillSavedCard copies one stored entry onto a cloned template card. The
// button carries the same data-* attributes a search-result card's does, so
// the shared click handler below needs no special case for which page a save
// toggle came from.
function fillSavedCard(card, entry) {
	var btn = card.querySelector('[data-save-toggle]');
	btn.setAttribute('data-game-id', entry.id || '');
	btn.setAttribute('data-title', entry.title || '');
	btn.setAttribute('data-author', entry.author || '');
	btn.setAttribute('data-link', entry.link || '');
	btn.setAttribute('data-thumb', entry.thumb || '');
	btn.setAttribute('data-price', entry.price || '');
	markSaveButton(btn, true);
	var collect = card.querySelector('[data-collect-toggle]');
	if (collect) collect.setAttribute('aria-label', 'Add ' + shownTitle(entry.title) + ' to a collection');

	var link = card.querySelector('.asset-link');
	var safeLink = safeHTTPURL(entry.link || '');
	if (link && safeLink) link.setAttribute('href', safeLink);

	var thumb = card.querySelector('[data-role="thumb"]');
	if (thumb) {
		var safeThumb = safeHTTPURL(entry.thumb || '');
		if (safeThumb) {
			thumb.setAttribute('src', safeThumb);
			// Empty alt: the title in the same link already names the asset.
			thumb.setAttribute('alt', '');
		} else {
			thumb.remove();
		}
	}

	var title = card.querySelector('[data-role="title"]');
	if (title) title.textContent = shownTitle(entry.title);

	var author = card.querySelector('[data-role="author"]');
	if (author) {
		if (entry.author) {
			author.textContent = entry.author;
		} else {
			author.remove();
		}
	}

	var price = card.querySelector('[data-role="price"]');
	if (price) price.textContent = entry.price || '';
	// The stored price is the text shown when the item was saved, in whatever
	// currency was selected then, so it says so rather than posing as current.
	var priceNote = card.querySelector('[data-role="price-note"]');
	if (priceNote && !entry.price) priceNote.remove();

	var saved = card.querySelector('[data-role="saved"]');
	if (saved) {
		var label = savedDateLabel(entry.savedAt);
		if (label) {
			saved.textContent = 'Saved ' + label;
		} else {
			saved.remove();
		}
	}
}

// savedDateLabel is "Dec 27" for this year and "Dec 27, 2025" for an earlier
// one, in the browser's own zone like every local date here. Empty for an
// entry with no usable timestamp.
function savedDateLabel(ms) {
	if (typeof ms !== 'number' || isNaN(ms) || ms <= 0 || ms > 8.64e15) return '';
	var when = new Date(ms);
	var label = MONTH_NAMES[when.getMonth()] + ' ' + when.getDate();
	if (when.getFullYear() !== new Date().getFullYear()) label += ', ' + when.getFullYear();
	return label;
}

// ----------------------------------------------------------------- undo --
//
// Unsaving on /saved removes the card at once, so a slip of the thumb would
// lose the item. The bar offers Undo. It restores the entry with its original
// savedAt, which puts the card back in the same place. Only the latest removal
// is kept, and the bar stays until the next removal, until Undo is used, or
// until the page is left: nothing runs out under someone who is reaching for it.
var lastRemoved = null;

function hideUndo() {
	setTimeout(updateTop, 0);
	lastRemoved = null;
	var bar = document.getElementById('saved-undo');
	if (!bar) return;
	bar.hidden = true;
	var text = bar.querySelector('[data-undo-text]');
	if (text) text.textContent = '';
}

function showUndo(entry, alsoRemoved) {
	var bar = document.getElementById('saved-undo');
	if (!bar || !entry) return;
	lastRemoved = entry;
	var text = bar.querySelector('[data-undo-text]');
	if (text) text.textContent = 'Removed \u201c' + shownTitle(entry.title) + '\u201d.' + (alsoRemoved ? ' ' + alsoRemoved : '');
	bar.hidden = false;
	updateTop();
}

function undoRemoval() {
	var entry = lastRemoved;
	if (!entry) return;
	hideUndo();
	saveGame(entry);
	if (window.itchgrepRestoreSave) window.itchgrepRestoreSave(entry.id);
	renderSavedGrid();
	updateSavedCount();
	var buttons = document.querySelectorAll('[data-saved-grid] [data-save-toggle]');
	for (var i = 0; i < buttons.length; i++) {
		if (buttons[i].getAttribute('data-game-id') === entry.id) {
			buttons[i].focus();
			break;
		}
	}
}

document.addEventListener('click', function (e) {
	if (e.target.closest('[data-undo]')) undoRemoval();
});

// One delegated listener rather than one per button: cards are created,
// swapped and removed constantly (infinite scroll, filter changes, /saved's
// own re-render), and a listener attached to the button itself would have to
// be reattached every time.
document.addEventListener('click', function (e) {
	var btn = e.target.closest('[data-save-toggle]');
	if (!btn) return;
	var id = btn.getAttribute('data-game-id');
	if (!id) return;

	if (isGameSaved(id)) {
		var removed = readSavedStore()[id];
		unsaveGame(id);
		markSaveButton(btn, false);
		// A listing that is in collections leaves them with its save, and the
		// visitor is told which (collections.js). On /saved the sentence joins
		// the Undo bar below; elsewhere collections.js shows its own.
		var alsoRemoved = window.itchgrepUnsaved ? window.itchgrepUnsaved(removed) : '';
		// On /saved itself, unsaving is also "remove from this list" - the
		// card just rendered is the only server-free record of the entry
		// that existed, so leaving it on screen after unsaving would show a
		// state localStorage no longer agrees with.
		var grid = document.querySelector('[data-saved-grid]');
		if (grid && grid.contains(btn)) {
			var card = btn.closest('.asset');
			if (card) {
				// Removing the focused card would drop focus on <body>. Hand
				// it to the next card's save button, else the previous one's,
				// else the empty-state notice (WCAG 2.4.3).
				var sibling = card.nextElementSibling;
				while (sibling && !sibling.matches('.asset')) sibling = sibling.nextElementSibling;
				if (!sibling) {
					sibling = card.previousElementSibling;
					while (sibling && !sibling.matches('.asset')) sibling = sibling.previousElementSibling;
				}
				card.remove();
				refreshSavedEmptyState();
				showUndo(removed, alsoRemoved);
				var target = sibling && sibling.querySelector('[data-save-toggle]');
				if (!target) target = document.getElementById('saved-empty');
				if (target) target.focus();
			} else {
				refreshSavedEmptyState();
			}
		}
	} else {
		saveGame({
			id: id,
			title: btn.getAttribute('data-title') || '',
			author: btn.getAttribute('data-author') || '',
			link: btn.getAttribute('data-link') || '',
			thumb: btn.getAttribute('data-thumb') || '',
			price: btn.getAttribute('data-price') || '',
			savedAt: Date.now()
		});
		// The save swallows a full or refused store, so it is read back. A star
		// that did not keep its listing stays off and says why (collections.js).
		if (!isGameSaved(id)) {
			markSaveButton(btn, false);
			if (window.itchgrepSaveFailed) window.itchgrepSaveFailed();
			return;
		}
		markSaveButton(btn, true);
	}
});

document.addEventListener('DOMContentLoaded', function () {
	refreshRelativeTimes(document);
	localizeTimestamps(document);
	applySavedState(document);
	renderSavedGrid();
});

// -------------------------------------------------------------- repeats --
//
// Load more asks for the next page by number. If the index was republished
// between two presses, the new page can start with listings the visitor already
// has. Every card whose listing is already above it is dropped, all of them at
// the first new card's event, so that the focus handling below lands on a card
// that stays. A listing the republish moved out of reach cannot be found from
// here; a search reloads the first page and gets all of them.
document.addEventListener('htmx:afterSwap', function (evt) {
	var card = evt.target;
	if (!card || !card.matches || !card.matches('.asset') || !card.parentNode) return;
	var seen = Object.create(null);
	var cards = card.parentNode.querySelectorAll('.asset');
	for (var i = 0; i < cards.length; i++) {
		var btn = cards[i].querySelector('[data-save-toggle]');
		var id = btn ? btn.getAttribute('data-game-id') : '';
		if (!id) continue;
		if (seen[id]) cards[i].remove();
		seen[id] = true;
	}
});

// htmx events bubble to document, so this covers content swapped in after
// load without needing to know which fragment carried a time or a card -
// the same swap that brings in new cards is what makes their saved state
// stale, so both are reapplied together here rather than through a second
// listener.
document.addEventListener('htmx:afterSwap', function (evt) {
	var root = evt.target || document;
	refreshRelativeTimes(document);
	localizeTimestamps(root);
	localizeDates(document);
	applySavedState(root);
	syncAutoloadUI(root);
	drawTags(root);
	moveFocusAfterSwap(root);
	updateTop();
});

// ----------------------------------------------------------------- focus --
//
// A swap that removes the element that had focus drops focus on <body>, so the
// next Tab restarts at the top of the page, about a hundred stops from where
// the visitor was (WCAG 2.4.3). Nothing here runs on the initial page load,
// only after an htmx swap, so it never steals focus from a page that has only
// just opened.

// The load-more link is replaced by the cards it fetched, and a replacement
// has no id for htmx to restore focus to (see AssetPage), so remember the card
// that came before it. The first new card is its next sibling once the swap is
// done. Only when the visitor asked for the page - a click or Enter on the
// link, or focus sitting on it - and not when it fired on scroll: moving focus
// then would yank it away from wherever they were reading.
var loadMoreAfter = null;

function rememberLoadMoreFocus(evt) {
	loadMoreAfter = null;
	var target = evt.detail.target;
	if (!target || !target.classList || !target.classList.contains('load-more')) return;
	var cfg = evt.detail.requestConfig;
	var by = cfg && cfg.triggeringEvent;
	if (document.activeElement === target || focusInRequestError() || (by && by.type === 'click')) {
		loadMoreAfter = target.previousElementSibling;
	}
}

function moveFocusAfterSwap(root) {
	if (loadMoreAfter) {
		var first = loadMoreAfter.nextElementSibling;
		loadMoreAfter = null;
		var link = first && first.querySelector('.asset-link');
		if (link) link.focus();
		return;
	}

	if (root.id !== 'results-region') return;
	setResultsBusy(false);
	// The control that was used is put back: the select (it was replaced with
	// the region) and the catalog tab, which is the one now chosen.
	if (swapFocus) {
		var back = swapFocus;
		swapFocus = null;
		var control = back.id ? document.getElementById(back.id) : root.querySelector('.cat-tab.is-active');
		if (control) {
			tagUI.focus = null;
			control.focus({ preventScroll: true });
			afterTagsSwap();
			return;
		}
	}
	// The tag block was replaced with the rest of the region: put back what the
	// visitor had open, and the focus they had inside it.
	if (afterTagsSwap()) return;
	// The search box and the Search button survive the swap, so a visitor
	// typing a query keeps their place; only a swap that removed the focused
	// control (a facet, chip, sort or card link) leaves focus on <body>.
	// The Try again button is about to go, so focus on it counts as lost too.
	if (document.activeElement && document.activeElement !== document.body && !focusInRequestError()) return;
	// The results heading, or the notice's own heading when the response was an
	// error page that has no results in it.
	var heading = root.querySelector('#results') || root.querySelector('h2');
	if (!heading) return;
	if (!heading.hasAttribute('tabindex')) heading.setAttribute('tabindex', '-1');
	heading.focus();
}

// htmx puts the old element's attributes on a new element that has the same id
// while it settles, and the new ones back about 20 ms after the swap. The tag
// block has an id, so what renderTags set on it in afterSwap (is-open, the mode)
// was undone here, with the list left open and the block shut. Render again once
// the swap has settled.
document.addEventListener('htmx:afterSettle', function (evt) {
	var t = evt.target;
	if (t && t.id === 'results-region') renderTags();
});

// --------------------------------------------------------------- loading --
//
// A busy flag on the region so assistive technology and CSS can both tell a
// swap is pending. The spinner itself is shown through hx-indicator (see
// Index), not from here.
function setResultsBusy(busy) {
	var region = document.getElementById('results-region');
	if (!region) return;
	if (busy) {
		region.setAttribute('aria-busy', 'true');
	} else {
		region.removeAttribute('aria-busy');
	}
}

document.addEventListener('htmx:beforeRequest', function (evt) {
	if (evt.detail.target && evt.detail.target.id === 'results-region') setResultsBusy(true);
});

// A failed request is not swapped, so afterSwap never clears the flag.
document.addEventListener('htmx:responseError', function () { setResultsBusy(false); });
document.addEventListener('htmx:sendError', function () { setResultsBusy(false); });

// htmx.ajax returns a promise that is rejected when a newer request replaces
// this one (hx-sync "replace") or the network fails. That is expected and is
// shown by the request error box, so it is not an unhandled rejection.
function ajax(verb, path, context) {
	var result = window.htmx.ajax(verb, path, context);
	if (result && result.catch) result.catch(function () {});
}

// ------------------------------------------------------------- selects --
//
// The Price, Currency, and Sort selects apply when changed. Without scripting
// the <noscript> Apply button is the way to submit them. Choosing "Custom
// range" in Price applies nothing by itself: it opens the Min and Max inputs
// and puts the cursor in the first, and the range form's own Apply submits.
//
// An arrow key on a closed select changes it at once, so the results update
// while the visitor is still choosing (WCAG 3.2.2 allows it because the page
// says so and nothing else moves): focus stays on the select, and a press
// before the answer comes replaces the request (hx-sync), so the newest choice
// wins. A swap replaces the select; swapFocus (below) puts focus on the new one.
var lastKeyAt = -1000;

document.addEventListener('keydown', function (e) { lastKeyAt = e.timeStamp; }, true);

document.addEventListener('change', function (e) {
	var select = e.target && e.target.closest && e.target.closest('select[data-autosubmit]');
	var form = select && select.form;
	if (!form) return;
	var byKey = e.timeStamp - lastKeyAt < 150;
	if (select.hasAttribute('data-range-toggle')) {
		var range = document.querySelector('[data-range-form]');
		if (select.value === 'range') {
			if (range) {
				range.classList.add('is-open');
				// From the pointer, the cursor goes to Min; from the keyboard
				// focus stays, so the next arrow key can still choose Paid.
				var first = range.querySelector('input');
				if (first && !byKey) first.focus();
			}
			return;
		}
		if (range) range.classList.remove('is-open');
	}
	// Not requestSubmit: a form that arrived in a swap is not wired to htmx until
	// the swap has settled (about 20 ms), and a key pressed in that gap would make
	// the browser load the whole page. htmx.ajax needs no wiring, takes the form's
	// own fields, and keeps the shared request rules (replace, spinner).
	if (window.htmx) {
		ajax('GET', form.getAttribute('hx-get') || '/results', { source: form, target: '#results-region', swap: 'innerHTML' });
	} else if (form.requestSubmit) {
		form.requestSubmit();
	} else {
		form.submit();
	}
});

// ------------------------------------------------------------ cover art --
//
// A cover that fails to load is hidden so the "No preview" text behind it
// shows, rather than a broken-image icon. error does not bubble, so this
// listens in the capture phase; images that failed before this script ran are
// found by hideBrokenCovers.
document.addEventListener('error', function (e) {
	var img = e.target;
	if (img && img.tagName === 'IMG' && img.closest && img.closest('.asset-cover')) img.hidden = true;
}, true);

function hideBrokenCovers(root) {
	var imgs = root.querySelectorAll('.asset-cover img');
	for (var i = 0; i < imgs.length; i++) {
		if (imgs[i].complete && imgs[i].naturalWidth === 0 && imgs[i].getAttribute('src')) imgs[i].hidden = true;
	}
}

document.addEventListener('DOMContentLoaded', function () { hideBrokenCovers(document); });
document.addEventListener('htmx:afterSwap', function (evt) { hideBrokenCovers(evt.target || document); });

// ----------------------------------------------------------- search box --
//
// The search box sits outside the swapped region so typing and focus survive
// a swap, which means a swap cannot update it. The fragment carries the query
// in #search-filters (data-query); copy it in unless the visitor is in the
// box, or has typed something not yet submitted: tapping a filter moves focus
// off the box, and throwing away what they were typing would be worse than
// leaving the box a little behind the results.
var queryDirty = false;

document.addEventListener('input', function (e) {
	if (e.target && e.target.id === 'query-input') {
		queryDirty = true;
		syncClearButton();
		onQueryInput();
	}
});

// The clear button shows while the box has text. Script-only: it starts
// hidden in the markup. It empties the box and returns to it without
// submitting, so the next thing typed is a new search.
function syncClearButton() {
	var input = document.getElementById('query-input');
	var clear = document.querySelector('[data-search-clear]');
	if (input && clear) clear.hidden = input.value === '';
}

document.addEventListener('click', function (e) {
	var clear = e.target.closest && e.target.closest('[data-search-clear]');
	if (!clear) return;
	var input = document.getElementById('query-input');
	if (!input) return;
	input.value = '';
	queryDirty = true;
	syncClearButton();
	onQueryInput();
	input.focus();
});

document.addEventListener('DOMContentLoaded', syncClearButton);

// A submitted search owns the box once its answer arrives, even while the
// cursor is still in it: the server may have taken "#tag" words out of the text
// and turned them into filters, and the box shows what is left.
var syncAfterSubmit = false;

document.addEventListener('submit', function (e) {
	if (e.target && e.target.classList && e.target.classList.contains('searchbar')) {
		var form = e.target;
		queryDirty = false;
		syncAfterSubmit = true;
		// A search that is refused leaves the old results beside the new text, so the
		// text counts as not yet searched, as before the button was pressed.
		pendingChange = {
			elt: form,
			undo: function () { queryDirty = true; syncAfterSubmit = false; },
			redo: function () { queryDirty = false; syncAfterSubmit = true; }
		};
	}
});

function syncQueryInput() {
	var input = document.getElementById('query-input');
	var filters = document.getElementById('search-filters');
	var forced = syncAfterSubmit;
	syncAfterSubmit = false;
	if (!input || !filters || queryDirty) return;
	if (!forced && document.activeElement === input) return;
	var q = filters.getAttribute('data-query');
	if (q !== null && input.value !== q) input.value = q;
	syncClearButton();
	onQueryInput();
}

document.addEventListener('htmx:afterSwap', function (evt) {
	if (evt.target && evt.target.id === 'results-region') syncQueryInput();
});

// A history snapshot is the page's HTML, and HTML does not keep what was typed
// into a text box, so the box would come back empty beside results for the
// old query. The restored address is the truth.
document.addEventListener('htmx:historyRestore', function () {
	var input = document.getElementById('query-input');
	if (!input) return;
	queryDirty = false;
	input.value = new URLSearchParams(window.location.search).get('q') || '';
	syncClearButton();
	setResultsBusy(false);
	resetTags();
	syncAutoloadUI(document);
	drawTags(document);
});

// ------------------------------------------------------------ theme color --
//
// The strip's toggle (vendored toggle.js) puts data-theme on <html>, which
// restyles the page but not the browser's own chrome: the address bar and the
// status bar on a phone take their color from <meta name="theme-color">. The
// two tags in the head follow the system setting through their media queries,
// which is right until somebody picks the other theme with the toggle. Then
// both tags are set to the band color of the chosen theme, whichever query
// matches; with no choice they go back to one color per theme. The vendored
// files stay untouched, so this watches the toggle from outside.
var THEME_COLORS = { light: '#1f1612', dark: '#130f0d' };

function syncThemeColor() {
	var chosen = document.documentElement.getAttribute('data-theme');
	var tags = document.querySelectorAll('meta[name="theme-color"]');
	for (var i = 0; i < tags.length; i++) {
		var own = tags[i].getAttribute('data-theme-for');
		var color = chosen === 'light' || chosen === 'dark' ? THEME_COLORS[chosen] : THEME_COLORS[own];
		if (color) tags[i].setAttribute('content', color);
	}
}

// Delegated, and registered after toggle.js's own listener on the button, so
// data-theme is already updated when this runs.
document.addEventListener('click', function (e) {
	if (e.target && e.target.closest && e.target.closest('#theme-toggle')) syncThemeColor();
});

if (window.matchMedia) {
	var systemTheme = window.matchMedia('(prefers-color-scheme: dark)');
	systemTheme.addEventListener('change', syncThemeColor);
}

syncThemeColor();

// A choice made in another tab arrives as a storage event; the page that made
// it already has it. The kit's toggle only listens to its own button, so its
// pressed state is set here, from the same rule it uses.
window.addEventListener('storage', function (e) {
	if (e.key !== 'theme' && e.key !== null) return;
	var saved = null;
	try {
		saved = window.localStorage.getItem('theme');
	} catch (err) {
		return;
	}
	var root = document.documentElement;
	if (saved === 'light' || saved === 'dark') root.setAttribute('data-theme', saved);
	else root.removeAttribute('data-theme');
	var dark = saved ? saved === 'dark' : !!(window.matchMedia && window.matchMedia('(prefers-color-scheme: dark)').matches);
	var btn = document.getElementById('theme-toggle');
	if (btn) btn.setAttribute('aria-pressed', String(dark));
	syncThemeColor();
});

// ----------------------------------------------------------- saved count --
//
// The nav shows how many assets are saved, read from the same localStorage
// list /saved renders. It is hidden at zero, and rewritten on load, after a
// save or an unsave, when another tab changes the list, and when the page
// comes back from the back-forward cache.
function updateSavedCount() {
	var n = Object.keys(readSavedStore()).length;
	var els = document.querySelectorAll('[data-saved-count]');
	for (var i = 0; i < els.length; i++) {
		els[i].textContent = n > 0 ? String(n) : '';
		els[i].hidden = n === 0;
	}
}

document.addEventListener('DOMContentLoaded', updateSavedCount);

document.addEventListener('click', function (e) {
	if (e.target && e.target.closest && e.target.closest('[data-save-toggle]')) updateSavedCount();
});

window.addEventListener('storage', function (e) {
	if (e.key !== SAVED_KEY && e.key !== null) return;
	updateSavedCount();
	applySavedState(document);
	renderSavedGrid();
});

window.addEventListener('pageshow', function (e) {
	if (e.persisted) updateSavedCount();
});

// ---------------------------------------------------------- request errors --
//
// htmx leaves the page as it was when a request fails, which is right, and says
// nothing, which is not. A failed request (offline, a 500, a 429, a timeout:
// htmx gives up after 20 seconds, see the htmx-config tag) shows one short
// message with a Try again button, near the results: above them, or right where
// the Load more button is. The results and the address stay as they were, since
// the address only changes when an answer arrives. The message is a live region
// that is inserted with its text, so it is announced once. The next successful
// request removes it. A request that a newer one replaced is not a failure, and
// htmx reports that as a different event (sendAbort), which is not listened to.
var requestFailure = null;

function focusInRequestError() {
	var box = document.querySelector('[data-req-error]');
	return !!box && box.contains(document.activeElement);
}

function clearRequestError() {
	var old = document.querySelector('[data-req-error]');
	if (old) old.remove();
	requestFailure = null;
	pendingRedo = null;
}

// A 503 is the server declining for now: too many searches at once (busy), or
// no index loaded yet (loading). The server says which in X-Itchgrep-Reason; an
// answer without it is from something in between, and gets the general text.
function requestErrorText(kind, status, more, reason) {
	var what = more ? 'More results' : 'The results';
	if (status === 503 && reason === 'busy') return 'The site is busy right now. Try again in a few seconds.';
	if (status === 503 && reason === 'loading') return 'The search index is still being built. Try again in a few minutes.';
	if (status === 429) return 'Too many requests. Wait a moment, then try again.';
	if (kind === 'timeout') return what + ' took too long to load.';
	if (kind === 'send') return what + ' could not be loaded. Check your connection.';
	if (status >= 500) return what + ' could not be loaded. Something went wrong on our side.';
	return what + ' could not be loaded.';
}

function showRequestError(evt, kind) {
	var d = evt.detail || {};
	var elt = d.elt;
	var xhr = d.xhr;
	var info = d.pathInfo || {};
	var cfg = d.requestConfig || {};
	var more = !!(elt && elt.classList && elt.classList.contains('load-more'));
	var status = xhr ? xhr.status : 0;
	var reason = xhr && xhr.getResponseHeader ? xhr.getResponseHeader('X-Itchgrep-Reason') : '';

	var hadFocus = focusInRequestError();
	clearRequestError();
	requestFailure = { elt: elt, verb: cfg.verb || 'get', path: info.finalRequestPath || info.requestPath || '' };
	undoPendingChange(elt);
	if (more) holdLoadMore(xhr);

	var box = document.createElement('div');
	box.className = 'req-error';
	box.setAttribute('data-req-error', '');
	var text = document.createElement('p');
	text.className = 'req-error-text';
	text.setAttribute('role', 'alert');
	var retry = document.createElement('button');
	retry.type = 'button';
	retry.className = 'btn alt sm';
	retry.setAttribute('data-req-retry', '');
	retry.textContent = 'Try again';
	box.appendChild(text);
	box.appendChild(retry);

	var region = document.getElementById('results-region');
	if (more && elt.isConnected) elt.parentNode.insertBefore(box, elt);
	else if (region) region.parentNode.insertBefore(box, region);
	else return;
	text.textContent = requestErrorText(kind, status, more, reason);
	if (hadFocus) retry.focus();
}

// A change the page made before the answer came, which a refusal has to take
// back so that the page still says what it shows. The menus and the search box
// hold what the visitor chose or typed, and the results are the old ones until
// an answer arrives. Try again does the same again (redo), and the answer then
// replaces everything. Only the newest request is kept.
var pendingChange = null;

function undoPendingChange(elt) {
	var change = pendingChange;
	pendingChange = null;
	tagUI.focus = null;
	if (elt && elt.querySelectorAll) {
		var menus = elt.querySelectorAll('select[data-autosubmit]');
		for (var i = 0; i < menus.length; i++) {
			for (var j = 0; j < menus[i].options.length; j++) {
				if (menus[i].options[j].defaultSelected) menus[i].selectedIndex = j;
			}
		}
	}
	if (change && change.elt === elt) {
		change.undo();
		pendingRedo = change;
	}
}

var pendingRedo = null;

// Infinite scroll asks again every time the Load more button comes into view, and
// a refusal leaves it in view. Until the button is pressed or Try again is, a
// page asked for by scrolling waits for the time the server named (at least two
// seconds), so a busy server is not asked over and over.
var loadMoreHoldUntil = 0;

function holdLoadMore(xhr) {
	var wait = parseInt(xhr && xhr.getResponseHeader ? xhr.getResponseHeader('Retry-After') : '', 10);
	loadMoreHoldUntil = Date.now() + Math.max(wait > 0 ? wait : 0, 2) * 1000;
}

document.addEventListener('htmx:responseError', function (evt) { showRequestError(evt, 'response'); });
document.addEventListener('htmx:sendError', function (evt) { showRequestError(evt, 'send'); });
document.addEventListener('htmx:timeout', function (evt) {
	setResultsBusy(false);
	showRequestError(evt, 'timeout');
});

document.addEventListener('htmx:afterRequest', function (evt) {
	if (evt.detail && evt.detail.successful) clearRequestError();
});
document.addEventListener('htmx:historyRestore', clearRequestError);

// Back to a page htmx no longer has a copy of is fetched, and htmx drops a
// refused answer: the address would have changed and the results would not. A
// plain load of the address shows that page, or the server's own notice.
document.addEventListener('htmx:historyCacheMissLoadError', function () { window.location.reload(); });

document.addEventListener('click', function (e) {
	var btn = e.target.closest && e.target.closest('[data-req-retry]');
	if (!btn) return;
	var failed = requestFailure;
	if (!failed || !failed.path || !failed.elt || !failed.elt.isConnected || !window.htmx) {
		clearRequestError();
		return;
	}
	loadMoreHoldUntil = 0;
	var redoing = pendingRedo;
	pendingRedo = null;
	if (redoing) redoing.redo();
	var again = { source: failed.elt };
	// A form or a menu is asked again by its address, which already holds what it
	// sent; as the source it would add its own fields a second time, with the
	// values the refusal put back. A tag link is asked again the same way once the
	// redo has drawn the tags anew, because htmx ignores a source that has left the
	// page.
	var region = document.getElementById('results-region');
	if (region && (failed.elt === region || !failed.elt.isConnected || failed.elt.matches('form, select, input'))) again = { source: region, target: '#results-region', swap: 'innerHTML' };
	// The second try can be refused too, and has to be taken back the same way.
	pendingChange = redoing ? { elt: again.source, undo: redoing.undo, redo: redoing.redo } : null;
	ajax(failed.verb, failed.path, again);
});

// ----------------------------------------------------------------- history --
//
// A filter swap pushes the new address. When that address is the one the page
// is already on (the tab, the sort or the price that is already chosen), a
// second entry would make Back go nowhere, so it replaces the current one.
document.addEventListener('htmx:beforeHistoryUpdate', function (evt) {
	var update = evt.detail && evt.detail.history;
	if (!update || update.type !== 'push') return;
	var next;
	try {
		next = new URL(update.path, window.location.href);
	} catch (err) {
		return;
	}
	if (next.pathname === window.location.pathname && next.search === window.location.search) update.type = 'replace';
});

// ------------------------------------------------------------------- tags --
//
// The tags under the search box have three states. At rest it is the ten most
// used, as the server rendered them. "Show all tags" opens the whole vocabulary
// in place, most used first or A to Z, each with a Hide control. And typing "#"
// in the search box finds a tag by name: the matching tags replace the ten while
// the cursor stays in the box. The server renders the ten; the rest comes from
// one request to the tag list (data-tags-url), about 4,200 rows and 2.2 to 2.4 MB of
// markup (about 140 KB compressed). Its rows are the same markup and the same links,
// searched here as the visitor types.
//
// Everything typed or crawled reaches the page through textContent or through
// elements the server rendered and escaped; nothing here builds markup from
// text. Without scripting none of this runs: "Show all tags" is a link to a page
// that lists everything, and a "#tag" in the box is read by the server.
var TAGS_FOUND_MAX = 10;
// A name this long may wrap onto a third line, which makes its row taller than the
// 2.6rem a row outside the view is held at (see .tag-row in the stylesheet). Those
// rows are always laid out. The longest of the 4,200 tags is 29 characters.
var TAG_LONG_NAME = 24;
var swapFocus = null;
var tagUI = { open: false, order: 'count', scroll: 0, token: null, dismissed: false, focus: null };
var tagData = { url: '', rows: null, loading: false, failed: false, waiting: [] };

// One collator for the A to Z sort. localeCompare with options builds a new one for every comparison,
// which is tens of thousands of them for the whole list.
var tagCollator = null;

function tagsBlock() {
	return document.getElementById('tags');
}

function tagsUrl() {
	var block = tagsBlock();
	return block ? block.getAttribute('data-tags-url') || '' : '';
}

// A name or slug as the search compares it: letters and digits only, folded to
// lower case, so "Low-poly", "low poly" and "lowpoly" are one key.
function tagKey(s) {
	return s.toLowerCase().replace(/[^\p{L}\p{N}]+/gu, '');
}

function parseTagRows(html) {
	var doc = new DOMParser().parseFromString('<ul>' + html + '</ul>', 'text/html');
	var items = doc.querySelectorAll('li.tag-row');
	var rows = [];
	for (var i = 0; i < items.length; i++) {
		var name = items[i].querySelector('.tag-text');
		var slug = items[i].getAttribute('data-slug') || '';
		var text = name ? name.textContent : slug;
		if (text.length > TAG_LONG_NAME) items[i].classList.add('is-long');
		rows.push({ el: items[i], slug: slug, name: text, nameKey: tagKey(text), slugKey: tagKey(slug) });
	}
	return rows;
}

// Fetches the list for the block on the page, once per address. The answer is
// ignored when the page moved on while it was coming (a new filter changes the
// address), and when it came from another release of the site.
function loadTagRows(done) {
	var url = tagsUrl();
	if (!url || !window.fetch) { done(null); return; }
	if (tagData.url === url && tagData.rows) { done(tagData.rows); return; }
	if (tagData.url === url && tagData.loading) { tagData.waiting.push(done); return; }
	// A refused list is not asked for again on every key typed; the Try again
	// button (tagsRetry) clears this.
	if (tagData.url === url && tagData.failed) { done(null); return; }
	var mine = { url: url, rows: null, loading: true, failed: false, waiting: [done] };
	tagData = mine;
	function settle(rows) {
		mine.loading = false;
		mine.rows = rows;
		mine.failed = !rows;
		var list = mine.waiting;
		mine.waiting = [];
		if (tagData !== mine) return;
		if (!rows) sayTagsFailed();
		for (var i = 0; i < list.length; i++) list[i](rows);
	}
	window.fetch(url, { credentials: 'same-origin' }).then(function (res) {
		var theirs = res.headers.get('X-Itchgrep-Build');
		var ours = pageBuild();
		if (!res.ok || (theirs && ours && theirs !== ours)) throw new Error('tag list unavailable');
		mine.explicit = res.headers.get('X-Itchgrep-Explicit-Tags') || '';
		return res.text();
	}).then(function (html) {
		settle(parseTagRows(html));
	}).catch(function () {
		settle(null);
	});
}

// The "#" word the cursor is in, if the text ends in one: "-#" hides, and the
// words after it are the name being typed (up to four, which is longer than any
// tag). Inside a quoted phrase it is text, as the server reads it.
function findTagToken(value) {
	var m = /(^|\s)(-?)#([^#]*)$/.exec(value);
	if (!m) return null;
	var body = m[3];
	if (body.indexOf('"') !== -1) return null;
	if (((value.slice(0, m.index).match(/"/g)) || []).length % 2 === 1) return null;
	if (body.trim().split(/\s+/).length > 4 && body.trim() !== '') return null;
	return { start: m.index + m[1].length, hide: m[2] === '-', body: body.replace(/^\s+/, '') };
}

function queryBox() {
	return document.getElementById('query-input');
}

function onQueryInput() {
	var box = queryBox();
	var token = box ? findTagToken(box.value) : null;
	var before = tagUI.token ? tagUI.token.body : null;
	if (!token || token.body !== before) tagUI.dismissed = false;
	tagUI.token = token;
	if (token && !tagUI.dismissed) {
		loadTagRows(function () { renderTags(); announceMatches(); });
	}
	renderTags();
	announceMatches();
}

function tagMode() {
	if (tagUI.open) return 'open';
	if (tagUI.token && !tagUI.dismissed) return 'find';
	return 'rest';
}

function matchRows(rows, body) {
	var key = tagKey(body);
	if (key === '') return rows.slice(0, TAGS_FOUND_MAX);
	var starts = [];
	var inside = [];
	for (var i = 0; i < rows.length; i++) {
		var r = rows[i];
		if (r.nameKey.indexOf(key) === 0 || r.slugKey.indexOf(key) === 0) {
			starts.push(r);
		} else if (r.nameKey.indexOf(key) !== -1 || r.slugKey.indexOf(key) !== -1) {
			inside.push(r);
		}
	}
	return starts.concat(inside);
}

// The explicit tags are left out of the list while their listings are hidden, but
// typing one as "#nsfw" searches for it all the same. The words come with the tag
// list (a header of its response, from models.ExplicitTags), not from a copy here.
function isExplicitTagWord(body) {
	var list = tagData.explicit || '';
	var key = tagKey(body);
	if (key === '' || list === '') return false;
	return list.split(' ').some(function (slug) { return tagKey(slug) === key; });
}

// What is said, shown and announced, when no listed tag matches what was typed.
function noMatchText(body) {
	if (isExplicitTagWord(body)) return 'Press Enter to search for this tag.';
	return 'No tag matches \u201c' + body + '\u201d.';
}

// The server says "No tag is called ..." under a search it could not honor. While
// the finder is showing its own "No tag matches" for the same word, only one of
// the two is shown.
function setUnknownNote(block, hide) {
	var notes = block.querySelectorAll('.tags-note:not([data-js])');
	for (var i = 0; i < notes.length; i++) {
		if (notes[i].textContent.indexOf('No tag is called') === 0) notes[i].hidden = hide;
	}
}

function ensureLiveList(block) {
	var live = block.querySelector('[data-list="live"]');
	if (live) return live;
	var scroll = block.querySelector('[data-tags-scroll]');
	if (!scroll) return null;
	live = document.createElement('ul');
	live.className = 'tag-grid';
	live.setAttribute('data-list', 'live');
	live.setAttribute('aria-labelledby', 'tags-heading');
	live.hidden = true;
	scroll.insertBefore(live, scroll.querySelector('[data-tags-none]'));
	return live;
}

function letterOf(name) {
	var c = name.charAt(0).toUpperCase();
	return /\p{L}/u.test(c) ? c : '#';
}

// The rows are the fetched elements themselves, moved in and out of the list, not
// copied: a copy of every row of the whole list costs a second of main-thread
// time on a desktop and several seconds on a phone for every change of order. Taking the rows out of the list
// first (replaceChildren) keeps each of them whole in `rows`, the one source for
// the finder, both orders and a closed and reopened list. Only the letter headings
// are made new each time.
function fillLive(live, rows, withLetters) {
	live.replaceChildren();
	var frag = document.createDocumentFragment();
	var last = '';
	for (var i = 0; i < rows.length; i++) {
		if (withLetters) {
			var letter = letterOf(rows[i].name);
			if (letter !== last) {
				last = letter;
				var head = document.createElement('li');
				head.className = 'tag-letter';
				head.setAttribute('aria-hidden', 'true');
				head.textContent = letter;
				frag.appendChild(head);
			}
		}
		frag.appendChild(rows[i].el);
	}
	live.appendChild(frag);
}

// What the live list was last filled with, kept on it as .filled: the mode, the order or the matches,
// and the rows they came from. The list is rebuilt only when that changes, so
// a key typed while the whole list is open does not rebuild four thousand rows
// that would come out the same.
function fillLiveOnce(live, sig, rows, shown, withLetters) {
	var was = live.filled;
	if (was && was.sig === sig && was.rows === rows) return false;
	fillLive(live, shown, withLetters);
	live.filled = { sig: sig, rows: rows };
	return true;
}

function currentMatches() {
	var rows = tagData.url === tagsUrl() ? tagData.rows : null;
	if (!rows || !tagUI.token) return null;
	return matchRows(rows, tagUI.token.body);
}

function renderTags() {
	var block = tagsBlock();
	if (!block) return;
	var popular = block.querySelector('[data-list="popular"]');
	var live = ensureLiveList(block);
	var none = block.querySelector('[data-tags-none]');
	var scroll = block.querySelector('[data-tags-scroll]');
	var mode = tagMode();
	var rows = tagData.url === tagsUrl() ? tagData.rows : null;
	var toggle = block.querySelector('[data-tags-toggle]');
	var order = block.querySelector('[data-tags-order]');

	block.classList.toggle('is-open', tagUI.open);
	if (toggle) {
		toggle.setAttribute('aria-expanded', tagUI.open ? 'true' : 'false');
		toggle.textContent = tagUI.open ? 'Show fewer tags' : 'Show all tags';
	}
	if (order) {
		order.hidden = !tagUI.open;
		var buttons = order.querySelectorAll('[data-order]');
		for (var b = 0; b < buttons.length; b++) {
			buttons[b].setAttribute('aria-pressed', buttons[b].getAttribute('data-order') === tagUI.order ? 'true' : 'false');
		}
	}
	if (!popular || !live || !none) return;
	setUnknownNote(block, false);

	if (mode === 'rest' || !rows) {
		popular.hidden = false;
		live.hidden = true;
		live.replaceChildren();
		live.filled = null;
		none.hidden = true;
		if (tagData.failed && (mode !== 'rest')) {
			// The ten stay out of the way: the message and its button are what the
			// visitor needs, and below ten rows they would be out of sight.
			popular.hidden = true;
			none.hidden = false;
			if (!none.querySelector('[data-tags-retry]')) {
				none.textContent = TAGS_FAILED + ' ';
				var again = document.createElement('button');
				again.type = 'button';
				again.className = 'btn alt sm';
				again.setAttribute('data-tags-retry', '');
				again.textContent = 'Try again';
				none.appendChild(again);
			}
		}
		return;
	}

	popular.hidden = true;
	if (mode === 'find') {
		var matches = matchRows(rows, tagUI.token.body).slice(0, TAGS_FOUND_MAX);
		fillLiveOnce(live, 'find|' + matches.map(function (r) { return r.slug; }).join('\n'), rows, matches, false);
		live.hidden = matches.length === 0;
		none.hidden = matches.length !== 0;
		none.textContent = matches.length === 0 ? noMatchText(tagUI.token.body.trim()) : '';
		setUnknownNote(block, matches.length === 0);
		return;
	}
	var shown = rows;
	if (tagUI.order === 'az') {
		if (!rows.az) {
			if (!tagCollator) tagCollator = new Intl.Collator('en', { sensitivity: 'base' });
			rows.az = rows.slice().sort(function (a, b) { return tagCollator.compare(a.name, b.name); });
		}
		shown = rows.az;
	}
	var rebuilt = fillLiveOnce(live, 'open|' + tagUI.order, rows, shown, tagUI.order === 'az');
	live.hidden = false;
	none.hidden = true;
	if (rebuilt && scroll && tagUI.scroll) scroll.scrollTop = tagUI.scroll;
}

// What a screen reader is told about the list, a moment after the visitor stops
// typing, so it hears the count and not every keystroke on the way to it.
var announceTimer = null;
var lastAnnounced = '';

function say(text, again) {
	clearTimeout(announceTimer);
	announceTimer = setTimeout(function () {
		var el = document.getElementById('tags-status');
		if (!el || (text === lastAnnounced && !again)) return;
		lastAnnounced = text;
		// The same words twice in a row are only heard again if the node was empty between.
		if (el.textContent === text) {
			el.textContent = '';
			announceTimer = setTimeout(function () { el.textContent = text; }, 100);
			return;
		}
		el.textContent = text;
	}, 400);
}

var TAGS_FAILED = 'The tag list could not be loaded.';

// Told once per failed attempt, whichever way the list was asked for.
function sayTagsFailed() {
	say(TAGS_FAILED, true);
}

document.addEventListener('click', function (e) {
	var retry = e.target.closest && e.target.closest('[data-tags-retry]');
	if (!retry) return;
	tagData.failed = false;
	loadTagRows(function (rows) {
		renderTags();
		if (!rows) return;
		// The button is gone with the failure text: focus goes to the control it was for.
		var box = queryBox();
		var toggle = tagsBlock() && tagsBlock().querySelector('[data-tags-toggle]');
		var target = tagUI.open ? toggle : box;
		if (target && (!document.activeElement || document.activeElement === document.body || retry === document.activeElement)) target.focus({ preventScroll: true });
		if (tagUI.open) say('All ' + rows.length + ' tags are listed.');
		else announceMatches();
	});
});

function announceMatches() {
	if (tagMode() !== 'find') return;
	var matches = currentMatches();
	if (!matches) return;
	var body = tagUI.token.body.trim();
	if (matches.length === 0) {
		say(noMatchText(body));
		return;
	}
	var shown = Math.min(matches.length, TAGS_FOUND_MAX);
	var text = matches.length + (matches.length === 1 ? ' tag matches' : ' tags match') + (body ? ' \u201c' + body + '\u201d' : '') + '.';
	if (matches.length > shown) text += ' Showing the first ' + shown + '.';
	say(text + ' Press Down arrow to choose.');
}

function setTagsOpen(open, focusToggle) {
	var block = tagsBlock();
	if (!block) return;
	tagUI.open = open;
	if (!open) tagUI.scroll = 0;
	if (open) {
		loadTagRows(function (rows) {
			renderTags();
			if (rows) say('All ' + rows.length + ' tags are listed.');
		});
	} else {
		say('The tag list is closed.');
	}
	renderTags();
	if (focusToggle) {
		var toggle = block.querySelector('[data-tags-toggle]');
		if (toggle) toggle.focus();
	}
}

document.addEventListener('click', function (e) {
	var toggle = e.target.closest && e.target.closest('[data-tags-toggle]');
	if (toggle) {
		setTagsOpen(!tagUI.open, false);
		return;
	}
	var order = e.target.closest && e.target.closest('[data-tags-order] [data-order]');
	if (order) {
		tagUI.order = order.getAttribute('data-order');
		tagUI.scroll = 0;
		renderTags();
	}
});

// A tag chosen from the list this script built. Those links were never seen by
// htmx, so the click is handed to it here, with the same fragment address the
// link carries. With a "#" word in the box, choosing a tag takes the word out of
// the text: the tag is a filter now, and what is left is the search.
document.addEventListener('click', function (e) {
	var a = e.target.closest && e.target.closest('[data-list="live"] a[hx-get]');
	if (!a || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
	if (!window.htmx) return;
	e.preventDefault();
	var row = a.closest('li');
	var token = tagMode() === 'find' ? tagUI.token : null;
	var viaKeyboard = e.timeStamp - lastKeyAt < 150;
	var name = row ? (row.querySelector('.tag-text') || {}).textContent || '' : '';

	if (token && a.classList.contains('tag-pick') && row) {
		if (token.hide) {
			var hide = row.querySelector('a.tag-hide');
			if (row.classList.contains('is-hidden')) { say(name + ' is already hidden.'); return; }
			if (!hide) { say('You can hide up to four tags.'); return; }
			a = hide;
		} else if (row.classList.contains('is-shown')) {
			say(name + ' is already showing.');
			return;
		}
	}
	chooseTag(a, token, viaKeyboard);
});

function chooseTag(a, token, viaKeyboard) {
	var url = new URL(a.getAttribute('hx-get'), window.location.origin);
	var box = queryBox();
	var row = a.closest('li');
	tagUI.focus = { slug: row ? row.getAttribute('data-slug') : '', cls: a.classList.contains('tag-hide') ? 'tag-hide' : 'tag-pick', input: !!(token && viaKeyboard) };
	tagUI.scroll = scrollOfTags();
	pendingChange = null;
	if (token && box) {
		var text = box.value.slice(0, token.start).replace(/\s+$/, '');
		var typed = box.value;
		var wasDirty = queryDirty;
		pendingChange = {
			elt: a,
			undo: function () {
				box.value = typed;
				queryDirty = wasDirty;
				syncAfterSubmit = false;
				syncClearButton();
				onQueryInput();
			},
			redo: function () {
				box.value = text;
				queryDirty = false;
				syncAfterSubmit = true;
				syncClearButton();
				tagUI.token = null;
				renderTags();
			}
		};
		box.value = text;
		if (text) {
			url.searchParams.set('q', text);
		} else {
			url.searchParams.delete('q');
		}
		queryDirty = false;
		syncAfterSubmit = true;
		syncClearButton();
		tagUI.token = null;
	}
	ajax('GET', url.pathname + url.search, { source: a, target: '#results-region', swap: 'innerHTML' });
}

function scrollOfTags() {
	var scroll = document.querySelector('#tags [data-tags-scroll]');
	return scroll ? scroll.scrollTop : 0;
}

// Remember, before the region is replaced, which tag control had focus and how
// far the open list was scrolled, so both can be put back on the new one.
document.addEventListener('htmx:beforeSwap', function (evt) {
	var target = evt.detail.target;
	if (!target || target.id !== 'results-region') return;
	if (tagUI.open) tagUI.scroll = scrollOfTags();
	var active = document.activeElement;
	swapFocus = null;
	if (active && active.matches) {
		if (active.matches('select[data-autosubmit]') && active.id) swapFocus = { id: active.id };
		else if (active.closest('.catalog-tabs')) swapFocus = { tab: true };
	}
	if (swapFocus && swapFocus.id) return;
	var block = tagsBlock();
	if (tagUI.focus || !block || !active || !block.contains(active)) return;
	var row = active.closest('li[data-slug]');
	var chip = active.closest('[data-active]');
	tagUI.focus = {
		slug: row ? row.getAttribute('data-slug') : chip && chip.getAttribute('data-active') !== 'like' ? chip.getAttribute('data-active') : '',
		cls: active.classList.contains('tag-hide') ? 'tag-hide' : active.classList.contains('tag-pick') ? 'tag-pick' : chip ? 'active-item' : active.hasAttribute('data-tags-toggle') ? 'toggle' : '',
		input: false
	};
});

// The open list is thousands of rows that are about to be thrown away with the
// region. They are taken out first, so htmx neither walks them one by one nor
// copies them into the history snapshot (a restored page starts from rest and asks
// for the list again; see resetTags). If the swap does not happen after all (the
// request failed, or another listener stopped it), the list is put back as it
// was, with the scroll place and the focus it had. A swap replaces the block, so a
// block that is still on the page a moment later means no swap.
var droppedList = null;

document.addEventListener('htmx:beforeSwap', function (evt) {
	droppedList = null;
	var target = evt.detail.target;
	if (!target || target.id !== 'results-region' || !evt.detail.shouldSwap) return;
	var block = tagsBlock();
	var live = block && block.querySelector('[data-list="live"]');
	if (!live || !live.firstChild || !tagUI.open) return;
	var active = document.activeElement;
	droppedList = {
		block: block,
		live: live,
		parent: live.parentNode,
		next: live.nextSibling,
		focus: active && live.contains(active) ? active : null,
		scroll: scrollOfTags()
	};
	live.remove();
	setTimeout(putListBack, 0);
});

function putListBack() {
	var d = droppedList;
	droppedList = null;
	if (!d || !d.block.isConnected) return;
	d.parent.insertBefore(d.live, d.next && d.next.parentNode === d.parent ? d.next : null);
	var scroll = d.block.querySelector('[data-tags-scroll]');
	if (scroll) scroll.scrollTop = d.scroll;
	if (d.focus && (!document.activeElement || document.activeElement === document.body)) d.focus.focus({ preventScroll: true });
}

function focusTagControl(f) {
	var block = tagsBlock();
	if (!block) return false;
	if (f.input) {
		var box = queryBox();
		if (box) { box.focus({ preventScroll: true }); return true; }
	}
	if (f.cls === 'toggle') {
		var t = block.querySelector('[data-tags-toggle]');
		if (t) { t.focus(); return true; }
	}
	var row = null;
	if (f.slug) {
		var rows = block.querySelectorAll('li[data-slug]');
		for (var i = 0; i < rows.length; i++) {
			if (rows[i].getAttribute('data-slug') === f.slug && !rows[i].closest('[hidden]')) { row = rows[i]; break; }
		}
	}
	if (row) {
		var control = row.querySelector('a.' + (f.cls === 'tag-hide' ? 'tag-hide' : 'tag-pick')) || row.querySelector('a.tag-pick, a.tag-hide, .tag-pick');
		if (control) {
			if (!control.hasAttribute('href')) control.setAttribute('tabindex', '-1');
			control.focus();
			return true;
		}
	}
	var chip = (f.slug && block.querySelector('.tags-active [data-active="' + cssEscape(f.slug) + '"]')) || block.querySelector('.tags-active a');
	if (chip) { chip.focus(); return true; }
	var toggle = block.querySelector('[data-tags-toggle]');
	if (toggle && f.cls) { toggle.focus(); return true; }
	return false;
}

function cssEscape(s) {
	return window.CSS && CSS.escape ? CSS.escape(s) : s.replace(/[^\w-]/g, '\\$&');
}

// The block is new after a swap, with the ten at rest. Open it again if it was
// open, search again if the box still holds a "#" word, and give focus back to
// the control that had it. True when focus was moved.
function afterTagsSwap() {
	var f = tagUI.focus;
	tagUI.focus = null;
	var box = queryBox();
	tagUI.token = box ? findTagToken(box.value) : null;
	var moved = false;
	if (tagUI.open || (tagUI.token && !tagUI.dismissed)) {
		loadTagRows(function () {
			renderTags();
			if (f) focusTagControl(f);
		});
	}
	renderTags();
	if (f) moved = focusTagControl(f);
	return moved;
}

// A page restored from history comes back as it was snapshotted, which may be
// mid-search. Start from rest.
function resetTags() {
	tagUI.open = false;
	tagUI.scroll = 0;
	tagUI.focus = null;
	var block = tagsBlock();
	if (block) {
		var live = block.querySelector('[data-list="live"]');
		if (live) live.remove();
	}
	var box = queryBox();
	tagUI.token = box ? findTagToken(box.value) : null;
	tagUI.dismissed = false;
	initTags();
}

function initTags() {
	var block = tagsBlock();
	if (!block) return;
	// The no-script "Show all tags" page lists everything in the markup. With
	// scripting it is the same list, fetched and searched like any other.
	var served = block.querySelector('[data-list="all"]');
	if (served) {
		served.remove();
		tagUI.open = true;
	}
	if (tagUI.open || tagUI.token) {
		loadTagRows(function () { renderTags(); });
	}
	renderTags();
}

// The keyboard: Down from the box goes to the first match, the arrow keys move
// through the list, and Escape closes whatever is open, one level at a time.
document.addEventListener('keydown', function (e) {
	var box = queryBox();
	var block = tagsBlock();
	var active = document.activeElement;
	var inList = !!(block && active && active !== box && block.contains(active));

	if (e.key === 'Escape') {
		if (tagUI.open && block && (inList || active === box || active === document.body)) {
			e.preventDefault();
			var focusToggle = inList;
			setTagsOpen(false, focusToggle);
			return;
		}
		if (tagMode() === 'find' && (active === box || inList)) {
			e.preventDefault();
			tagUI.dismissed = true;
			renderTags();
			say('Tag suggestions closed.');
			if (inList && box) box.focus({ preventScroll: true });
			return;
		}
		if (box && active === box) box.blur();
		return;
	}

	if (e.key === 'ArrowDown' && active === box && tagMode() === 'find') {
		var first = block && block.querySelector('[data-list="live"] a.tag-pick');
		if (first) {
			e.preventDefault();
			first.focus();
		}
		return;
	}

	if (inList && (e.key === 'ArrowDown' || e.key === 'ArrowUp' || e.key === 'Home' || e.key === 'End') && active.classList.contains('tag-pick')) {
		var picks = Array.prototype.slice.call(block.querySelectorAll('[data-list="live"] a.tag-pick'));
		var at = picks.indexOf(active);
		if (at === -1) return;
		var to = e.key === 'Home' ? 0 : e.key === 'End' ? picks.length - 1 : at + (e.key === 'ArrowDown' ? 1 : -1);
		e.preventDefault();
		if (to < 0) {
			if (box) box.focus({ preventScroll: true });
		} else if (to < picks.length) {
			picks[to].focus();
		}
	}
});

document.addEventListener('DOMContentLoaded', function () {
	var box = queryBox();
	tagUI.token = box ? findTagToken(box.value) : null;
	initTags();
});

// ------------------------------------------------------------- autoload --
//
// Load more is a button: nothing loads until it is pressed, and it says how
// many of how many are shown. A toggle button in the filter row, off until chosen,
// loads more results as the button scrolls into view, and the choice is kept in
// this browser. The check is made when htmx is about to send the
// request, so it covers a link already on the page and every one that arrives
// later, and takes effect the moment the toggle is pressed.
var AUTOLOAD_KEY = 'itchgrep-autoload';
var autoloadChoice = false;

function autoloadOn() {
	try {
		var v = window.localStorage.getItem(AUTOLOAD_KEY);
		if (v === '0') return false;
		if (v === '1') return true;
	} catch (err) {
		// Storage blocked: the choice lives for this page load only.
	}
	return autoloadChoice;
}

function syncAutoloadUI(root) {
	var on = autoloadOn();
	var toggles = (root || document).querySelectorAll('[data-autoload]');
	for (var i = 0; i < toggles.length; i++) toggles[i].setAttribute('aria-pressed', String(on));
}

function setAutoload(on) {
	autoloadChoice = on;
	try {
		window.localStorage.setItem(AUTOLOAD_KEY, on ? '1' : '0');
	} catch (err) {
		// Not remembered, but it still applies to this page.
	}
	syncAutoloadUI(document);
	if (!window.htmx) return;
	var links = document.querySelectorAll('.load-more');
	for (var i = 0; i < links.length; i++) {
		if (!on) {
			// Stops a request the scroll already started.
			if (links[i].classList.contains('htmx-request')) htmx.trigger(links[i], 'htmx:abort');
			continue;
		}
		// A link already in view will not scroll into it again, so ask for it.
		var r = links[i].getBoundingClientRect();
		if (r.top < window.innerHeight && r.bottom > 0) htmx.trigger(links[i], 'intersect');
	}
}

document.addEventListener('click', function (e) {
	var toggle = e.target.closest && e.target.closest('[data-autoload]');
	if (toggle) setAutoload(toggle.getAttribute('aria-pressed') !== 'true');
});

// The tip of the infinite scroll toggle, the full width button, and the date
// under the wordmark (its exact time). Escape
// hides it without moving the pointer or the focus (WCAG 1.4.13), also while the
// pointer is on the tip itself; it can show again once both have left. A tap on
// a touch screen has no hover, so it shows the tip for about two seconds, or
// five for the exact time (the click itself is not touched).
var TIP_HOSTS = '.autoload, .width-toggle, .indexed-date';
var TIP_TAP_MS = 2000;
var TIP_TAP_DATE_MS = 5000;
var lastPointerType = '';

function tipHosts() {
	return document.querySelectorAll(TIP_HOSTS);
}

document.addEventListener('keydown', function (e) {
	if (e.key !== 'Escape') return;
	var hosts = tipHosts();
	for (var i = 0; i < hosts.length; i++) {
		var host = hosts[i];
		var shown = host.matches(':hover, :focus-visible') || host.classList.contains('tip-show');
		host.classList.remove('tip-show');
		if (shown) host.classList.add('tip-off');
	}
});

function restoreTip(e) {
	var host = e.target.closest && e.target.closest(TIP_HOSTS);
	if (!host || !host.classList.contains('tip-off') || host.contains(e.relatedTarget)) return;
	if (e.type === 'mouseout' ? document.activeElement === host : host.matches(':hover')) return;
	host.classList.remove('tip-off');
}

document.addEventListener('mouseout', restoreTip);
document.addEventListener('focusout', restoreTip);

document.addEventListener('pointerdown', function (e) { lastPointerType = e.pointerType || ''; }, true);

document.addEventListener('click', function (e) {
	var host = e.target.closest && e.target.closest(TIP_HOSTS);
	if (!host || lastPointerType !== 'touch') return;
	lastPointerType = '';
	host.classList.remove('tip-off');
	host.classList.add('tip-show');
	window.clearTimeout(host.tipTimer);
	host.tipTimer = window.setTimeout(function () { host.classList.remove('tip-show'); }, host.classList.contains('indexed-date') ? TIP_TAP_DATE_MS : TIP_TAP_MS);
});

// With infinite scroll on, a page that arrives on its own is said politely, so a
// screen reader hears that more is there: "Showing 72 of 1,521", or the end
// marker's words when that was the last page. It is the same text the button
// and the marker show, read after the swap.
var autoPage = false;

document.addEventListener('htmx:beforeRequest', function (evt) {
	var el = evt.detail && evt.detail.elt;
	if (!el || !el.classList || !el.classList.contains('load-more')) return;
	var by = evt.detail.requestConfig && evt.detail.requestConfig.triggeringEvent;
	autoPage = !!(by && by.type === 'intersect');
});

document.addEventListener('htmx:afterRequest', function () { autoPage = false; });

function announceAutoPage() {
	var counts = document.querySelectorAll('.load-more-count');
	var last = counts.length ? counts[counts.length - 1] : document.querySelector('.end-marker');
	var live = document.getElementById('result-status');
	if (!last || !live) return;
	live.textContent = last.textContent.trim();
}

document.addEventListener('htmx:afterSwap', function () {
	if (!autoPage) return;
	autoPage = false;
	announceAutoPage();
});

document.addEventListener('htmx:beforeRequest', function (evt) {
	var el = evt.detail && evt.detail.elt;
	if (!el || !el.classList || !el.classList.contains('load-more')) return;
	var by = evt.detail.requestConfig && evt.detail.requestConfig.triggeringEvent;
	if (by && by.type === 'intersect' && (!autoloadOn() || Date.now() < loadMoreHoldUntil)) evt.preventDefault();
	if (by && by.type !== 'intersect') loadMoreHoldUntil = 0;
});

document.addEventListener('DOMContentLoaded', function () { syncAutoloadUI(document); });
window.addEventListener('pageshow', function () { syncAutoloadUI(document); });
window.addEventListener('storage', function (e) {
	if (e.key === AUTOLOAD_KEY || e.key === null) syncAutoloadUI(document);
});

// ----------------------------------------------------------- back to top --
//
// A pill at the bottom right, after about a screen and a half of scrolling.
// While it is not shown it is `hidden`, which takes it out of the tab order and
// the accessibility tree. It sits above the footer rather than on its links,
// and above the Undo bar on /saved. It steps aside (is-aside, visibility
// hidden, so its box stays measurable) only where its own box would cover a
// form control, tested on both axes: reaching or focusing a control never hides
// it by itself. Activating it scrolls up (at once for people who ask for less
// motion) and puts focus on the first link of the page, never the search box,
// which would open a phone's keyboard.
var topFrame = 0;
var TOP_CONTROLS = 'form :is(input:not([type=hidden]), select, textarea, button, label, legend), .autoload, .chart-show-tab';

function coversControl(btn) {
	var b = btn.getBoundingClientRect();
	var margin = 8;
	var controls = document.querySelectorAll(TOP_CONTROLS);
	for (var i = 0; i < controls.length; i++) {
		var r = controls[i].getBoundingClientRect();
		if (r.width > 0 && r.height > 0 && r.left < b.right + margin && r.right > b.left - margin && r.top < b.bottom + margin && r.bottom > b.top - margin) return true;
	}
	return false;
}

function updateTop() {
	var btn = document.querySelector('[data-to-top]');
	if (!btn) return;
	var show = window.scrollY > window.innerHeight * 1.5;
	btn.hidden = !show;
	if (!show) return;
	var lift = 0;
	var foot = document.querySelector('.foot');
	if (foot) lift = Math.max(lift, window.innerHeight - foot.getBoundingClientRect().top);
	var undo = document.getElementById('saved-undo');
	if (undo && !undo.hidden) lift = Math.max(lift, window.innerHeight - undo.getBoundingClientRect().top);
	btn.style.setProperty('--lift', Math.max(0, Math.round(lift)) + 'px');
	btn.classList.toggle('is-aside', coversControl(btn));
}

function scheduleTop() {
	if (topFrame) return;
	topFrame = window.requestAnimationFrame(function () {
		topFrame = 0;
		updateTop();
	});
}

window.addEventListener('scroll', scheduleTop, { passive: true });
window.addEventListener('resize', scheduleTop);
// Through the frame so the layout reads in updateTop do not force a layout in
// the middle of start-up (5 to 48 ms on a slow phone).
window.addEventListener('pageshow', scheduleTop);
document.addEventListener('DOMContentLoaded', scheduleTop);

document.addEventListener('click', function (e) {
	if (!e.target.closest || !e.target.closest('[data-to-top]')) return;
	var calm = window.matchMedia && window.matchMedia('(prefers-reduced-motion: reduce)').matches;
	var first = document.querySelector('.site-head a');
	if (first) first.focus({ preventScroll: true });
	window.scrollTo({ top: 0, behavior: calm ? 'auto' : 'smooth' });
});

// ---------------------------------------------------------------- width --
//
// The header button switches between the normal page width and the whole
// window. width.js has already put data-width="full" on <html> before first
// paint when it was saved; this keeps the button in step, saves a change, and
// holds the reader's place: the first card on screen stays where it is, however
// the grid reflows.
var WIDTH_KEY = 'itchgrep-width';
var widthChoice = '';

function isFullWidth() {
	return document.documentElement.dataset.width === 'full';
}

function syncWidthButton() {
	var btn = document.querySelector('[data-width-toggle]');
	if (btn) btn.setAttribute('aria-pressed', isFullWidth() ? 'true' : 'false');
}

function firstCardOnScreen() {
	var cards = document.querySelectorAll('.asset-grid .asset');
	for (var i = 0; i < cards.length; i++) {
		var r = cards[i].getBoundingClientRect();
		if (r.bottom > 0) return { el: cards[i], top: r.top };
	}
	return null;
}

function setFullWidth(on) {
	var anchor = firstCardOnScreen();
	if (on) document.documentElement.dataset.width = 'full';
	else delete document.documentElement.dataset.width;
	widthChoice = on ? 'full' : '';
	try {
		if (on) window.localStorage.setItem(WIDTH_KEY, 'full');
		else window.localStorage.removeItem(WIDTH_KEY);
	} catch (err) {
		// Storage blocked: the choice lasts until the page is closed.
	}
	syncWidthButton();
	if (anchor && anchor.el.isConnected) {
		var delta = anchor.el.getBoundingClientRect().top - anchor.top;
		if (delta) window.scrollBy(0, delta);
	}
	updateTop();
}

document.addEventListener('click', function (e) {
	var btn = e.target.closest && e.target.closest('[data-width-toggle]');
	if (btn) setFullWidth(!isFullWidth());
});

window.addEventListener('storage', function (e) {
	if (e.key !== WIDTH_KEY) return;
	if (e.newValue === 'full') document.documentElement.dataset.width = 'full';
	else delete document.documentElement.dataset.width;
	syncWidthButton();
});

syncWidthButton();

// ------------------------------------------------------------ tag draw --
//
// The front page offers a different ten of its hundred most used tags on each
// load. The server always sends the ten most used, so the page is the same
// bytes for everyone (it is cached and revalidated by its Last-Modified date; the server sends no ETag) and is complete
// without scripting; it also sends the hundred in data-pool, and this replaces
// the ten with a random draw from them, in the order the server ranked them (by
// count, or by lift over a narrowed search). The list stays
// hidden until it has been drawn (see .tag-grid[data-pool] in the stylesheet),
// and it has a fixed height, so nothing moves.
//
// One draw is kept per tab for as long as the page lives: opening All tags,
// loading more, switching tabs and coming back, and Back and Forward all find
// the same ten. A list that has been drawn carries data-picked, so a restored
// page is not drawn again. A list that holds focus is left alone.
var tagDraws = {};

function drawName(slug) {
	return slug.charAt(0).toUpperCase() + slug.slice(1).replace(/-/g, ' ');
}

// withCommas writes a whole number with thousands separators, the same text as
// toLocaleString('en-US'). The formatter is left out because building one at
// start-up cost 44 to 57 ms on a slow phone.
function withCommas(n) {
	return String(n).replace(/(\d)(?=(\d{3})+$)/g, '$1,');
}

function drawShortCount(n) {
	if (n < 1000) return String(n);
	if (n < 999500) return Math.floor((n + 500) / 1000) + 'K';
	return (n / 1e6).toFixed(1) + 'M';
}

function parsePool(text) {
	var out = [];
	var parts = text.split('|');
	for (var i = 0; i < parts.length; i++) {
		var f = parts[i].split(':');
		var n = parseInt(f[1], 10);
		if (!f[0] || isNaN(n)) continue;
		out.push({ slug: f[0], count: n, rank: out.length, name: f.length > 2 ? f.slice(2).join(':') : drawName(f[0]) });
	}
	return out;
}

function drawFrom(pool, slots) {
	var items = pool.slice();
	for (var i = items.length - 1; i > 0; i--) {
		var j = Math.floor(Math.random() * (i + 1));
		var tmp = items[i];
		items[i] = items[j];
		items[j] = tmp;
	}
	return items.slice(0, slots).sort(function (a, b) { return a.rank - b.rank; });
}

function drawRow(proto, tag) {
	var row = proto.cloneNode(true);
	var old = proto.getAttribute('data-slug');
	row.setAttribute('data-slug', tag.slug);
	row.setAttribute('data-n', String(tag.count));
	var a = row.querySelector('a.tag-pick');
	['href', 'hx-get'].forEach(function (attr) {
		var v = a.getAttribute(attr) || '';
		a.setAttribute(attr, v.split('/tag/' + old).join('/tag/' + tag.slug).split('tags=' + old).join('tags=' + tag.slug));
	});
	row.querySelector('.tag-text').textContent = tag.name;
	var count = row.querySelector('.tag-count');
	if (count) {
		count.setAttribute('title', (tag.count === 1 ? '1 listing' : withCommas(tag.count) + ' listings'));
		count.firstChild.nodeValue = drawShortCount(tag.count);
	}
	return row;
}

function drawTags(root) {
	var lists = (root || document).querySelectorAll('ul[data-list="popular"][data-pool]:not([data-picked])');
	for (var i = 0; i < lists.length; i++) {
		var ul = lists[i];
		if (ul.contains(document.activeElement)) continue;
		var proto = ul.querySelector('li.tag-row');
		var key = ul.getAttribute('data-pool-key') || 'all';
		if (!proto) continue;
		var slots = ul.querySelectorAll('li.tag-row').length;
		var pool = parsePool(ul.getAttribute('data-pool'));
		var chosen = tagDraws[key];
		if (!chosen) {
			chosen = tagDraws[key] = drawFrom(pool, slots);
		}
		var rows = document.createDocumentFragment();
		for (var j = 0; j < chosen.length; j++) rows.appendChild(drawRow(proto, chosen[j]));
		ul.textContent = '';
		ul.appendChild(rows);
		ul.setAttribute('data-picked', '');
	}
}

drawTags(document);

// ------------------------------------------------------------ tag limit --
//
// At the limit a tag control is a button that cannot add the tag. Pressing it
// says why, in the line under the search box and through the same live region
// the tag finder uses. The next swap replaces the block, which clears the line.
document.addEventListener('click', function (e) {
	var btn = e.target.closest && e.target.closest('[data-limit-text]');
	if (!btn) return;
	var block = tagsBlock();
	if (!block) return;
	var text = btn.getAttribute('data-limit-text');
	var notes = block.querySelector('.tags-notes');
	if (!notes) {
		notes = document.createElement('p');
		notes.className = 'tags-notes';
		var body = document.getElementById('tag-lists');
		if (body) body.parentNode.insertBefore(notes, body);
		else block.appendChild(notes);
	}
	var line = document.createElement('span');
	line.className = 'tags-note';
	line.setAttribute('data-js', '');
	line.textContent = text;
	notes.textContent = '';
	notes.appendChild(line);
	lastAnnounced = '';
	say(text);
});

// ---------------------------------------------------------------- charts --
//
// The two charts on /stats are plain SVG that already tells the whole story to
// a reader without script: a name, a summary line and a "Show the numbers"
// table. This adds the values on pointer and keyboard. Every mark has its text
// in data-tip, and the pointer picks the nearest mark by its horizontal
// position, so a hit area is a whole column of the chart rather than the few
// pixels of a dot. The keyboard gets one tab stop per chart, not one per mark:
// arrow keys step through the values, Home and End jump, and the value is both
// shown and read out through a polite live region. Escape hides the value and
// the pointer can move onto it without it vanishing (WCAG 1.4.13).
var chartTip = null;
var chartLive = null;
var chartHideTimer = 0;
var chartCurrent = null;

function chartHideNow() {
	window.clearTimeout(chartHideTimer);
	if (!chartTip) return;
	chartTip.hidden = true;
	chartUnlight(chartCurrent);
}

// The marks of the chart that are lit: the one shown, and in a stacked chart the
// marker of the same update on the other panel.
function chartUnlight(state) {
	if (!state || !state.lit) return;
	for (var i = 0; i < state.lit.length; i++) state.lit[i].classList.remove('is-active');
	state.lit = [];
}

function chartLight(state, mark, index) {
	chartUnlight(state);
	state.lit = [mark];
	if (state.groups.length > 1) {
		for (var g = 0; g < state.groups.length; g++) {
			for (var i = 0; i < state.groups[g].length; i++) {
				var other = state.groups[g][i];
				if (other !== mark && other.getAttribute('data-i') === String(index)) state.lit.push(other);
			}
		}
	}
	for (var k = 0; k < state.lit.length; k++) state.lit[k].classList.add('is-active');
}

function chartHideSoon() {
	window.clearTimeout(chartHideTimer);
	chartHideTimer = window.setTimeout(chartHideNow, 250);
}

function chartAnchor(mark) {
	var box = mark.getBoundingClientRect();
	if (mark.classList.contains('slot')) {
		var bar = mark.querySelector('.bar');
		var top = bar ? bar.getBoundingClientRect().top : box.bottom - 2;
		return { x: box.left + box.width / 2, top: top, bottom: box.bottom };
	}
	return { x: box.left + box.width / 2, top: box.top, bottom: box.bottom };
}

// anchor is the mark the tip is placed on when that is not the mark of the
// index: the pointer is over the games panel, and the tip is the update's.
function chartShow(state, index, speak, anchor) {
	var marks = state.marks;
	if (index < 0) index = 0;
	if (index > marks.length - 1) index = marks.length - 1;
	window.clearTimeout(chartHideTimer);
	if (chartCurrent && chartCurrent !== state) chartUnlight(chartCurrent);
	chartCurrent = state;
	state.index = index;
	var mark = marks[index];
	var text = mark.getAttribute('data-tip');
	chartLight(state, anchor || mark, index);
	state.anchor = anchor || null;
	chartTip.textContent = text;
	chartTip.hidden = false;
	var at = chartAnchor(anchor || mark);
	var w = chartTip.offsetWidth;
	var h = chartTip.offsetHeight;
	var left = Math.max(8, Math.min(window.innerWidth - w - 8, at.x - w / 2));
	var top = at.top - h + 4;
	if (top < 8) top = Math.min(at.bottom - 4, window.innerHeight - h - 8);
	chartTip.style.left = left + 'px';
	chartTip.style.top = Math.max(8, top) + 'px';
	if (speak) chartLive.textContent = text;
}

function chartPlace() {
	if (chartTip && !chartTip.hidden && chartCurrent) chartShow(chartCurrent, chartCurrent.index, false, chartCurrent.anchor);
}

function chartNearest(marks, x) {
	var best = 0;
	var bestDist = Infinity;
	for (var i = 0; i < marks.length; i++) {
		var box = marks[i].getBoundingClientRect();
		var dist = Math.abs(box.left + box.width / 2 - x);
		if (dist < bestDist) {
			bestDist = dist;
			best = i;
		}
	}
	return best;
}

function chartKey(state, evt) {
	var step = 0;
	var to = -1;
	if (evt.key === 'ArrowRight') step = 1;
	else if (evt.key === 'ArrowLeft') step = -1;
	else if (evt.key === 'PageUp') step = -7;
	else if (evt.key === 'PageDown') step = 7;
	else if (evt.key === 'Home') to = 0;
	else if (evt.key === 'End') to = state.marks.length - 1;
	else return;
	evt.preventDefault();
	chartShow(state, to >= 0 ? to : state.index + step, true);
}

// The panel the pointer is over, by height: the nearest when it is between them.
function chartPanelAt(panels, y) {
	var best = 0;
	var bestDist = Infinity;
	for (var i = 0; i < panels.length; i++) {
		var box = panels[i].getBoundingClientRect();
		var dist = y < box.top ? box.top - y : (y > box.bottom ? y - box.bottom : 0);
		if (dist < bestDist) {
			bestDist = dist;
			best = i;
		}
	}
	return best;
}

function setUpChart(plot) {
	// A stacked chart has a panel for each line. The first holds a mark for every
	// value, so the keyboard walks it alone; the pointer takes the nearest mark of
	// the panel it is over, and a mark's data-i is the value it belongs to.
	var panels = Array.prototype.slice.call(plot.querySelectorAll('[data-panel]'));
	var groups = panels.map(function (p) { return Array.prototype.slice.call(p.querySelectorAll('[data-tip]')); });
	if (!groups.length) groups = [Array.prototype.slice.call(plot.querySelectorAll('[data-tip]'))];
	var marks = groups[0];
	if (!marks.length) return;
	var state = { plot: plot, marks: marks, groups: groups, lit: [], anchor: null, index: marks.length - 1 };
	var svgs = plot.querySelectorAll('svg');
	var section = plot.closest('.chart');
	var sum = section ? section.querySelector('.chart-sum') : null;
	for (var s = 0; s < svgs.length; s++) svgs[s].setAttribute('aria-hidden', 'true');
	plot.tabIndex = 0;
	plot.setAttribute('role', 'group');
	plot.setAttribute('aria-roledescription', 'chart');
	plot.setAttribute('aria-label', (plot.getAttribute('data-name') || 'Chart') + '. Use the left and right arrow keys to read each value.');
	if (sum && sum.id) plot.setAttribute('aria-describedby', sum.id);
	var move = function (evt) {
		var group = panels.length > 1 ? chartPanelAt(panels, evt.clientY) : 0;
		var list = groups[group] && groups[group].length ? groups[group] : marks;
		var near = chartNearest(list, evt.clientX);
		if (list === marks) {
			chartShow(state, near, false, null);
			return;
		}
		var index = parseInt(list[near].getAttribute('data-i'), 10);
		chartShow(state, isNaN(index) ? near : index, false, list[near]);
	};
	plot.addEventListener('pointermove', move);
	plot.addEventListener('pointerdown', move);
	plot.addEventListener('pointerleave', function (evt) {
		if (evt.pointerType !== 'touch') chartHideSoon();
	});
	plot.addEventListener('focus', function () {
		var visible = false;
		try { visible = plot.matches(':focus-visible'); } catch (e) { visible = true; }
		if (visible) chartShow(state, state.index, true);
	});
	plot.addEventListener('blur', function () {
		window.setTimeout(function () {
			if (chartCurrent === state && document.activeElement !== plot) chartHideNow();
		}, 0);
	});
	plot.addEventListener('keydown', function (evt) { chartKey(state, evt); });
}

function setUpCharts() {
	var plots = document.querySelectorAll('[data-chart]');
	if (!plots.length) return;
	chartTip = document.createElement('div');
	chartTip.className = 'chart-tip';
	chartTip.setAttribute('role', 'tooltip');
	chartTip.hidden = true;
	chartTip.addEventListener('pointerenter', function () { window.clearTimeout(chartHideTimer); });
	chartTip.addEventListener('pointerleave', chartHideSoon);
	var host = document.querySelector('main') || document.body;
	host.appendChild(chartTip);
	chartLive = document.createElement('div');
	chartLive.className = 'visually-hidden';
	chartLive.setAttribute('aria-live', 'polite');
	host.appendChild(chartLive);
	for (var i = 0; i < plots.length; i++) setUpChart(plots[i]);
	document.addEventListener('keydown', function (evt) {
		if (evt.key === 'Escape' && !chartTip.hidden) chartHideNow();
	});
	document.addEventListener('pointerdown', function (evt) {
		if (chartTip.hidden || evt.target.closest('[data-chart], .chart-tip')) return;
		chartHideNow();
	});
	window.addEventListener('scroll', chartPlace, true);
	window.addEventListener('resize', chartHideNow);
}

document.addEventListener('DOMContentLoaded', setUpCharts);

// ----------------------------------------------------------- search help --
//
// The "?" in the search box and Shift + / open the How to search popup, a native
// <dialog>: showModal keeps focus inside, Escape closes it, and closing puts
// focus back where it was. Choosing an example closes it and runs that search
// the way the form does. The shortcut is one printable character, so it has an
// off switch (WCAG 2.1.4): the popup's checkbox, remembered in this browser. The
// "?" button always works. The key is matched by its value, "?", not by the
// physical key, so other keyboard layouts get it too.
//
// Ctrl + F (Command + F on a Mac) goes to the search box on pages that have one:
// it focuses and selects the box and brings it into view. When the box already
// has focus the key is left alone, so the browser's own find opens and a second
// press always reaches find-in-page. Pages without a box, and pages without
// scripting, keep the browser's find. The same checkbox turns it off.
var HELP_KEY = 'itchgrep-shortcut';
var helpShortcut = true;
var helpDownOutside = false;

function helpDialog() {
	return document.querySelector('[data-help]');
}

function shortcutOn() {
	try {
		var v = window.localStorage.getItem(HELP_KEY);
		if (v === '0') return false;
		if (v === '1') return true;
	} catch (err) {
		// Storage blocked: the choice lives for this page load only.
	}
	return helpShortcut;
}

function syncShortcutUI() {
	var box = document.querySelector('[data-help-shortcut]');
	if (box) box.checked = shortcutOn();
	var q = queryBox();
	if (!q) return;
	if (shortcutOn()) q.setAttribute('aria-keyshortcuts', isMac() ? 'Meta+F' : 'Control+F');
	else q.removeAttribute('aria-keyshortcuts');
}

function isMac() {
	var p = window.navigator.platform || (window.navigator.userAgentData && window.navigator.userAgentData.platform) || '';
	return /^(Mac|iPhone|iPad|iPod)/i.test(p);
}

// The popup names the modifier key; Ctrl is in the HTML and a Mac gets Command.
// The popup is closed (display: none) while this runs, so nothing moves.
function nameModifierKey() {
	if (!isMac()) return;
	var keys = document.querySelectorAll('[data-mod-key]');
	for (var i = 0; i < keys.length; i++) keys[i].textContent = 'Command';
}

function setShortcut(on) {
	helpShortcut = on;
	try {
		window.localStorage.setItem(HELP_KEY, on ? '1' : '0');
	} catch (err) {
		// Not remembered, but it still applies to this page.
	}
	syncShortcutUI();
}

function openHelp() {
	var d = helpDialog();
	if (!d || d.open) return;
	if (typeof d.showModal !== 'function') {
		window.location.href = '/about#about-search';
		return;
	}
	stopHint();
	d.showModal();
}

// A text-like field is somewhere a person types a "?", so the shortcut keeps
// out of it. Checkboxes, buttons and the like are not.
var NON_TEXT_INPUTS = ['checkbox', 'radio', 'button', 'submit', 'reset', 'image', 'file', 'range', 'color'];

function isTypingTarget(el) {
	if (!el || el.nodeType !== 1) return false;
	if (el.isContentEditable) return true;
	var t = el.closest && el.closest('input, textarea, select, [contenteditable=""], [contenteditable="true"]');
	if (!t) return false;
	if (t.tagName === 'INPUT') return NON_TEXT_INPUTS.indexOf((t.getAttribute('type') || 'text').toLowerCase()) === -1;
	return true;
}

document.addEventListener('keydown', function (e) {
	if (e.key !== '?' || e.ctrlKey || e.altKey || e.metaKey || e.repeat || e.isComposing || e.keyCode === 229 || e.defaultPrevented) return;
	var d = helpDialog();
	if (!d || !shortcutOn() || isTypingTarget(e.target)) return;
	e.preventDefault();
	if (d.open) d.close();
	else openHelp();
});

// Ctrl + F, or Command + F on a Mac and only there. Another modifier, a
// composition, a key repeat and an event somebody already handled are not it. The
// letter is matched by value, case-insensitively, so Caps Lock works; where the
// key gives a non-Latin letter, the physical F key stands in.
function isFindKey(e) {
	if (e.shiftKey || e.altKey) return false;
	if (isMac() ? !e.metaKey || e.ctrlKey : !e.ctrlKey || e.metaKey) return false;
	var k = e.key;
	if (typeof k === 'string' && k.toLowerCase() === 'f') return true;
	return e.code === 'KeyF' && !(typeof k === 'string' && /^[a-z]$/i.test(k));
}

document.addEventListener('keydown', function (e) {
	if (e.repeat || e.isComposing || e.keyCode === 229 || e.defaultPrevented || !isFindKey(e)) return;
	var box = queryBox();
	if (!box || !shortcutOn() || document.activeElement === box) return;
	e.preventDefault();
	var d = helpDialog();
	if (d && d.open) d.close();
	stopHint();
	box.focus({ preventScroll: true });
	box.select();
	var calm = window.matchMedia && window.matchMedia('(prefers-reduced-motion: reduce)').matches;
	box.scrollIntoView({ block: 'nearest', behavior: calm ? 'auto' : 'smooth' });
});

// Choosing an example is a search typed and submitted: the box holds the text,
// focus is in it as after typing, and the form's own submit runs, so htmx swaps
// the results in place and pushes the address.
function runHelpExample(q) {
	var d = helpDialog();
	var box = queryBox();
	var form = box && box.form;
	if (d && d.open) d.close();
	if (!box || !form) return;
	stopHint();
	box.value = q;
	box.dispatchEvent(new Event('input', { bubbles: true }));
	box.focus({ preventScroll: true });
	if (form.requestSubmit) form.requestSubmit();
	else form.submit();
}

function outsideDialog(d, e) {
	var r = d.getBoundingClientRect();
	return e.clientX < r.left || e.clientX > r.right || e.clientY < r.top || e.clientY > r.bottom;
}

document.addEventListener('pointerdown', function (e) {
	helpDownOutside = !!(e.target && e.target.hasAttribute && e.target.hasAttribute('data-help') && outsideDialog(e.target, e));
});

document.addEventListener('click', function (e) {
	var t = e.target;
	if (!t || !t.closest) return;
	if (t.hasAttribute('data-help') && t.open) {
		var was = helpDownOutside;
		helpDownOutside = false;
		if (was && outsideDialog(t, e)) t.close();
		return;
	}
	if (t.closest('[data-help-open]')) {
		openHelp();
		return;
	}
	if (t.closest('[data-help-close]')) {
		var d = helpDialog();
		if (d) d.close();
		return;
	}
	var ex = t.closest('[data-help-q]');
	if (ex) runHelpExample(ex.getAttribute('data-help-q'));
});

document.addEventListener('change', function (e) {
	if (e.target && e.target.hasAttribute && e.target.hasAttribute('data-help-shortcut')) setShortcut(e.target.checked);
});

window.addEventListener('storage', function (e) {
	if (e.key === HELP_KEY || e.key === null) syncShortcutUI();
});

// A page kept for Back and Forward must not come back with the popup open.
window.addEventListener('pagehide', function () {
	var d = helpDialog();
	if (d && d.open) d.close();
});

window.addEventListener('pageshow', syncShortcutUI);
document.addEventListener('DOMContentLoaded', syncShortcutUI);
document.addEventListener('DOMContentLoaded', nameModifierKey);
document.addEventListener('htmx:historyRestore', syncShortcutUI);

// ----------------------------------------------------------- typing hint --
//
// On a front page, with the box empty, the placeholder types one example, then
// the cursor deletes it a character at a time and types the usual hint, and
// goes away. It shows what the box understands without a word of explanation.
// It starts only on a full page load, never on a tab swap or a restored page;
// stops at once, leaving the usual hint, on focus, input, a search, the popup,
// or the page being hidden; and does not run for people who ask for less motion.
// The accessible name never changes and a placeholder is not announced when it
// changes, so nothing is read out. The whole run is under 5 seconds (WCAG 2.2.2).
var HINT_EXAMPLES = ['tileset 16x16', '#pixel art', 'knight -#horror', '"dark fantasy"', '#low poly'];
var HINT_CAP_MS = 4800;
var hintRun = 0;
var hintTimer = 0;
var hintCap = 0;

// The usual hint, and a shorter one where the box is too narrow for it beside
// the "?" and the Search button.
function hintBase(box) {
	var shortHint = box.getAttribute('data-hint-short');
	var narrow = window.matchMedia && window.matchMedia('(max-width: 24em)').matches;
	return shortHint && narrow ? shortHint : box.getAttribute('data-hint') || box.placeholder;
}

function stopHint() {
	hintRun++;
	window.clearTimeout(hintTimer);
	window.clearTimeout(hintCap);
	var box = queryBox();
	if (box && box.getAttribute('data-hint')) box.placeholder = hintBase(box);
}

function pickHintExample() {
	var n = Math.floor(Math.random() * HINT_EXAMPLES.length);
	try {
		var last = parseInt(window.sessionStorage.getItem('itchgrep-hint'), 10);
		if (!isNaN(last) && n === last) n = (n + 1 + Math.floor(Math.random() * (HINT_EXAMPLES.length - 1))) % HINT_EXAMPLES.length;
		window.sessionStorage.setItem('itchgrep-hint', String(n));
	} catch (err) {
		// No storage: random alone.
	}
	return HINT_EXAMPLES[n];
}

function typeHint(box, text) {
	var run = ++hintRun;
	var base = hintBase(box);
	var caret = '\u2588';
	var frames = [[0, caret]];
	var t = 300;
	var k;
	for (k = 1; k <= text.length; k++, t += 60) frames.push([t, text.slice(0, k) + caret]);
	for (k = 0; k < 2; k++) {
		frames.push([t, text]);
		t += 220;
		frames.push([t, text + caret]);
		t += 220;
	}
	for (k = text.length - 1; k >= 0; k--, t += 30) frames.push([t, text.slice(0, k) + caret]);
	t += 120;
	for (k = 1; k <= base.length; k++, t += 38) frames.push([t, base.slice(0, k) + caret]);
	t += 350;
	frames.push([t, base]);

	var started = Date.now();
	var i = 0;
	function done() {
		hintRun++;
		window.clearTimeout(hintTimer);
		window.clearTimeout(hintCap);
		box.placeholder = hintBase(box);
	}
	function step() {
		if (run !== hintRun) return;
		if (document.activeElement === box || box.value !== '' || document.hidden) {
			done();
			return;
		}
		box.placeholder = frames[i][1];
		i++;
		if (i >= frames.length) {
			done();
			return;
		}
		var wait = Math.max(0, started + frames[i][0] - Date.now());
		hintTimer = window.setTimeout(step, wait);
	}
	hintCap = window.setTimeout(function () {
		if (run === hintRun) done();
	}, HINT_CAP_MS);
	step();
}

function startHint(e) {
	var box = queryBox();
	if (!box || !box.getAttribute('data-hint')) return;
	box.placeholder = hintBase(box);
	if (e && e.persisted) return;
	if (box.value !== '' || document.activeElement === box || document.hidden) return;
	if (window.matchMedia && window.matchMedia('(prefers-reduced-motion: reduce)').matches) return;
	if (!document.querySelector('.search-page') || window.location.pathname !== '/') return;
	var params = new URLSearchParams(window.location.search);
	params.delete('kind');
	if (params.toString() !== '') return;
	var nav = window.performance && performance.getEntriesByType && performance.getEntriesByType('navigation')[0];
	if (nav && nav.type === 'back_forward') return;
	typeHint(box, pickHintExample());
}

document.addEventListener('focusin', function (e) {
	if (e.target && e.target.id === 'query-input') stopHint();
});
document.addEventListener('input', function (e) {
	if (e.target && e.target.id === 'query-input') stopHint();
});
document.addEventListener('submit', function (e) {
	if (e.target && e.target.classList && e.target.classList.contains('searchbar')) stopHint();
});
document.addEventListener('htmx:historyRestore', stopHint);
document.addEventListener('visibilitychange', function () {
	if (document.hidden) stopHint();
});
window.addEventListener('pagehide', stopHint);
if (window.matchMedia) {
	var calmQuery = window.matchMedia('(prefers-reduced-motion: reduce)');
	var narrowQuery = window.matchMedia('(max-width: 24em)');
	var hintChange = function () {
		stopHint();
	};
	if (calmQuery.addEventListener) calmQuery.addEventListener('change', hintChange);
	if (narrowQuery.addEventListener) narrowQuery.addEventListener('change', hintChange);
}
document.addEventListener('DOMContentLoaded', function () {
	startHint(null);
});

// Details and categories (ADR 0022): the More toggle of the catalog tabs and
// the More filters toggle. Both only add or remove a class, so the markup the
// server sent is the whole state, and a swapped-in page needs no setup.
//
// Each also closes on Escape (focus goes back to its toggle) and on a click
// outside it. The More menu closes after a category is picked too; the picked
// category's tab stays in view (the stylesheet never hides the active one).
var morePicked = false;

function setMoreTabs(toggle, open) {
	toggle.setAttribute('aria-expanded', open ? 'true' : 'false');
	var strip = toggle.closest('.catalog-tabs');
	if (strip) strip.classList.toggle('is-open', open);
}

function setFilterPanel(toggle, show) {
	toggle.setAttribute('aria-expanded', show ? 'true' : 'false');
	var panel = document.getElementById(toggle.getAttribute('data-toggle'));
	if (panel) panel.classList.toggle('is-closed', !show);
}

// Closes every open More menu and More filters panel that the event is not
// inside (all of them when inside is null). Returns the toggle of the first one
// it closed.
function closeOpenPanels(inside) {
	var closed = null;
	var toggles = document.querySelectorAll('[data-more-tabs][aria-expanded="true"], [data-toggle][aria-expanded="true"]');
	for (var i = 0; i < toggles.length; i++) {
		var tog = toggles[i];
		var isMore = tog.hasAttribute('data-more-tabs');
		var scope = isMore ? tog.closest('.catalog-tabs') : document.getElementById(tog.getAttribute('data-toggle'));
		if (inside && (tog.contains(inside) || (scope && scope.contains(inside)))) continue;
		if (isMore) setMoreTabs(tog, false);
		else setFilterPanel(tog, false);
		if (!closed) closed = tog;
	}
	return closed;
}

document.addEventListener('click', function (e) {
	var more = e.target.closest && e.target.closest('[data-more-tabs]');
	if (more) {
		setMoreTabs(more, more.getAttribute('aria-expanded') !== 'true');
		closeOpenPanels(more);
		return;
	}
	var tog = e.target.closest && e.target.closest('[data-toggle]');
	if (tog) {
		setFilterPanel(tog, tog.getAttribute('aria-expanded') !== 'true');
		closeOpenPanels(tog);
		return;
	}
	morePicked = !!(e.target.closest && e.target.closest('.catalog-tabs .cat-extra'));
	closeOpenPanels(e.target);
});

// A request that fails never settles, so the flag would stay up and close the
// menu of some later, unrelated swap.
document.addEventListener('htmx:responseError', function () {
	morePicked = false;
});
document.addEventListener('htmx:sendError', function () {
	morePicked = false;
});

// The swap that follows a picked category brings the strip back open (the server
// marks it open while a category is in force); it is closed again.
document.addEventListener('htmx:afterSettle', function () {
	if (!morePicked) return;
	morePicked = false;
	var toggles = document.querySelectorAll('[data-more-tabs][aria-expanded="true"]');
	for (var i = 0; i < toggles.length; i++) setMoreTabs(toggles[i], false);
});

document.addEventListener('keydown', function (e) {
	if (e.key !== 'Escape' || e.defaultPrevented || !e.target.closest) return;
	var at = e.target;
	var toggles = document.querySelectorAll('[data-more-tabs][aria-expanded="true"], [data-toggle][aria-expanded="true"]');
	for (var i = 0; i < toggles.length; i++) {
		var tog = toggles[i];
		var scope = tog.hasAttribute('data-more-tabs') ? tog.closest('.catalog-tabs') : document.getElementById(tog.getAttribute('data-toggle'));
		if (!tog.contains(at) && !(scope && scope.contains(at))) continue;
		e.preventDefault();
		if (tog.hasAttribute('data-more-tabs')) setMoreTabs(tog, false);
		else setFilterPanel(tog, false);
		tog.focus();
		return;
	}
});

// The last statement, so that it is reached only when everything above ran
// without an error. The stylesheet shows the controls that need this script
// from this class on, and width.js falls back to the no-script forms when the
// class has not appeared by the time the page has loaded.
document.documentElement.classList.add('js-ready');
