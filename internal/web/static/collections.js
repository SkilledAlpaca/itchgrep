// Collections, share links and the follow-this-search panel.
//
// Loaded after app.js, whose saved-list functions (readSavedStore, saveGame,
// markSaveButton, renderSavedGrid, ...) it uses. A collection is a named list of
// saved listings' ids, kept in localStorage beside the saved list. The saved list
// itself is never changed in shape: a collection holds ids only, and every
// listing in one is also saved, so the cards come from the saved list.
//
// Nothing here is sent to the server except the ids of a shared collection when
// its link is opened (see openSharedPage), in the body of one POST.
(function () {
	'use strict';

	var KEY = 'itchgrep-collections';
	var BACKUP_KEY = 'itchgrep-collections-damaged';
	var VERSION = 1;
	var MAX_COLLECTIONS = 50;
	var MAX_LISTINGS = 200;
	var MAX_NAME = 60;
	var MAX_HASH = 4096;
	var ID_PATTERN = /^[1-9][0-9]{0,14}$/;
	// U+200D (zero width joiner) is not here: emoji sequences need it. Joiners
	// are kept only between two characters (see cleanName).
	var CONTROLS = /[\u0000-\u001f\u007f-\u009f\u2028\u2029\u200b\u200c\u200e\u200f\u202a-\u202e\u2060-\u2069\ufeff]/;

	var TEXT = {
		full: 'Your browser\u2019s storage is full, so that wasn\u2019t saved. Remove some saved listings or free up site data, then try again.',
		notSaved: 'That couldn\u2019t be saved. Reload the page and try again.',
		unavailable: 'Your browser isn\u2019t letting this site keep data, so collections can\u2019t be saved. Check that site data isn\u2019t blocked.',
		newer: 'These collections were made by a newer version of itchgrep, so they are left as they are. Reload the page to get the new version.',
		damaged: 'Your collections can\u2019t be read, so they show as empty. Making a new collection replaces them. A copy of the old data is kept in this browser.'
	};

	function $(selector, root) {
		return (root || document).querySelector(selector);
	}

	function $$(selector, root) {
		return Array.prototype.slice.call((root || document).querySelectorAll(selector));
	}

	function codePoints(text) {
		return Array.from(text);
	}

	function plural(n, one, many) {
		return n + ' ' + (n === 1 ? one : many);
	}

	function quoted(name) {
		return '\u201c' + name + '\u201d';
	}

	function nameList(names) {
		var q = names.map(quoted);
		if (q.length < 2) return q.join('');
		return q.slice(0, -1).join(', ') + ' and ' + q[q.length - 1];
	}

	// ------------------------------------------------------------- storage --

	// A name as it is kept: control and direction-changing characters become
	// spaces, runs of space become one, the ends are trimmed. Whatever a person
	// typed or an old store held is made safe the same way.
	// A zero width joiner (U+200D) stays, and so does U+FE0F, when the joiner sits
	// between two characters, as in a family or flag emoji; a joiner at an end, next
	// to a space, or doubled is dropped.
	function cleanName(text) {
		if (typeof text !== 'string') return '';
		return text
			.replace(new RegExp(CONTROLS.source, 'g'), ' ')
			.replace(/\u200d{2,}/g, '\u200d')
			.replace(/(^|\s)\u200d+/g, '$1')
			.replace(/\u200d+(?=\s|$)/g, '')
			.replace(/\s+/g, ' ')
			.trim();
	}

	function cleanCollection(raw) {
		if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return null;
		if (typeof raw.id !== 'string' || !/^[a-z0-9]{1,24}$/.test(raw.id)) return null;
		var name = codePoints(cleanName(raw.name)).slice(0, MAX_NAME).join('').trim();
		if (!name) return null;
		var ids = [];
		var seen = {};
		if (Array.isArray(raw.ids)) {
			for (var i = 0; i < raw.ids.length && ids.length < MAX_LISTINGS; i++) {
				var id = raw.ids[i];
				if (typeof id === 'string' && ID_PATTERN.test(id) && !seen[id]) {
					seen[id] = true;
					ids.push(id);
				}
			}
		}
		return { id: raw.id, name: name, ids: ids };
	}

	// Reads the collections. status says what could be read: ok, damaged (not
	// readable, and raw is what was there), newer (written by a later version),
	// or unavailable (the browser refuses storage).
	function readCollections() {
		var raw;
		try {
			raw = window.localStorage.getItem(KEY);
		} catch (err) {
			return { status: 'unavailable', list: [], raw: null };
		}
		if (raw === null) return { status: 'ok', list: [], raw: null };
		var parsed;
		try {
			parsed = JSON.parse(raw);
		} catch (err) {
			return { status: 'damaged', list: [], raw: raw };
		}
		if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed) || typeof parsed.v !== 'number' || !Array.isArray(parsed.collections)) {
			return { status: 'damaged', list: [], raw: raw };
		}
		if (parsed.v > VERSION) return { status: 'newer', list: [], raw: raw };
		var list = [];
		var seen = {};
		for (var i = 0; i < parsed.collections.length && list.length < MAX_COLLECTIONS; i++) {
			var c = cleanCollection(parsed.collections[i]);
			if (c && !seen[c.id]) {
				seen[c.id] = true;
				list.push(c);
			}
		}
		return { status: 'ok', list: list, raw: raw };
	}

	function failureReason(err) {
		var name = err && err.name;
		if (name === 'QuotaExceededError' || name === 'NS_ERROR_DOM_QUOTA_REACHED' || (err && (err.code === 22 || err.code === 1014))) return 'full';
		return 'unavailable';
	}

	// The sentence for a save that did not stick. The store is asked for a tiny
	// write: a refusal that is not a quota error (a blocked store, a getter that
	// throws) says so, and a quota error says it is full. When the probe finds
	// nothing wrong, the write of the list itself is the evidence (a store too
	// full for the list but not for the probe); with neither, the save was refused
	// by the page (an entry that is not one) and the storage is not blamed.
	function saveFailureText() {
		var probe = KEY + '-probe';
		try {
			window.localStorage.getItem(KEY);
			window.localStorage.setItem(probe, '1');
			window.localStorage.removeItem(probe);
		} catch (err) {
			return TEXT[failureReason(err)];
		}
		if (typeof lastSavedWriteError !== 'undefined' && lastSavedWriteError) {
			return TEXT[failureReason(lastSavedWriteError)];
		}
		return TEXT.notSaved;
	}

	// app.js calls this when the star could not keep a save.
	window.itchgrepSaveFailed = function () {
		showToast(saveFailureText());
	};

	// Runs change on a fresh copy of the list and stores the result. change may
	// return { error: 'text' } to stop with a message. The outcome is
	// { ok: true } or { ok: false, message: 'text' }.
	function mutate(change) {
		var current = readCollections();
		if (current.status === 'newer' || current.status === 'unavailable') {
			return { ok: false, message: TEXT[current.status] };
		}
		var list = current.list.map(function (c) {
			return { id: c.id, name: c.name, ids: c.ids.slice() };
		});
		var result = change(list) || {};
		if (result.error) return { ok: false, message: result.error };
		try {
			if (current.status === 'damaged' && current.raw !== null) {
				try {
					window.localStorage.setItem(BACKUP_KEY, current.raw);
				} catch (err) {
					// The copy is a courtesy; the new list still gets written.
				}
			}
			window.localStorage.setItem(KEY, JSON.stringify({ v: VERSION, collections: list }));
		} catch (err) {
			return { ok: false, message: TEXT[failureReason(err)] };
		}
		result.ok = true;
		return result;
	}

	function find(list, id) {
		for (var i = 0; i < list.length; i++) {
			if (list[i].id === id) return list[i];
		}
		return null;
	}

	function findByName(list, name, exceptId) {
		var lower = name.toLowerCase();
		for (var i = 0; i < list.length; i++) {
			if (list[i].id !== exceptId && list[i].name.toLowerCase() === lower) return list[i];
		}
		return null;
	}

	function newId() {
		return 'c' + Date.now().toString(36) + Math.random().toString(36).slice(2, 6);
	}

	// A name a person typed, or an error to show: it must be there, fit, and not
	// be another collection's.
	function checkName(list, raw, exceptId) {
		var name = cleanName(raw);
		if (!name) return { error: 'Type a name for the collection.' };
		if (codePoints(name).length > MAX_NAME) return { error: 'Names can be up to ' + MAX_NAME + ' characters.' };
		if (findByName(list, name, exceptId)) return { error: 'You already have a collection called ' + quoted(name) + '.' };
		return { name: name };
	}

	function members(collection, saved) {
		return collection.ids.filter(function (id) {
			return Object.prototype.hasOwnProperty.call(saved, id);
		});
	}

	// ------------------------------------------------------ live messages --

	var globalLive = null;

	function liveRegion() {
		var own = $('[data-coll-live]') || $('[data-shared-live]');
		if (own) return own;
		if (!globalLive) {
			globalLive = document.createElement('div');
			globalLive.className = 'visually-hidden';
			globalLive.setAttribute('role', 'status');
			document.body.appendChild(globalLive);
		}
		return globalLive;
	}

	function announce(message) {
		var live = liveRegion();
		live.textContent = '';
		setTimeout(function () {
			live.textContent = message;
		}, 30);
	}

	// ----------------------------------------------------------- the toast --
	//
	// A one-line bar with an optional Undo, in the place and style of the Saved
	// page's removal bar. Pages that have no such bar get one at the top of main.
	var toastBar = null;
	var toastUndo = null;

	function toastElements() {
		if (toastBar) return toastBar;
		var host = $('[data-coll-undo]');
		if (host) {
			toastBar = host;
			return toastBar;
		}
		var live = document.createElement('div');
		live.className = 'undo-live';
		live.setAttribute('role', 'status');
		var bar = document.createElement('div');
		bar.className = 'undo';
		bar.hidden = true;
		bar.setAttribute('data-coll-undo', '');
		var text = document.createElement('span');
		text.setAttribute('data-coll-undo-text', '');
		var undo = document.createElement('button');
		undo.type = 'button';
		undo.className = 'btn sm undo-button';
		undo.setAttribute('data-coll-undo-button', '');
		undo.textContent = 'Undo';
		var close = document.createElement('button');
		close.type = 'button';
		close.className = 'btn alt sm';
		close.setAttribute('data-coll-undo-close', '');
		close.textContent = 'Dismiss';
		bar.appendChild(text);
		bar.appendChild(undo);
		bar.appendChild(close);
		live.appendChild(bar);
		var main = document.getElementById('main') || document.body;
		main.insertBefore(live, main.firstChild);
		toastBar = bar;
		return bar;
	}

	function showToast(message, undo) {
		var bar = toastElements();
		toastUndo = undo || null;
		var text = $('[data-coll-undo-text]', bar);
		var button = $('[data-coll-undo-button]', bar);
		var close = $('[data-coll-undo-close]', bar);
		text.textContent = message;
		button.hidden = !undo;
		if (close) close.hidden = false;
		bar.hidden = false;
		announce(message);
		if (typeof updateTop === 'function') updateTop();
	}

	function hideToast() {
		toastUndo = null;
		if (!toastBar) return;
		toastBar.hidden = true;
		var text = $('[data-coll-undo-text]', toastBar);
		if (text) text.textContent = '';
		if (typeof updateTop === 'function') setTimeout(updateTop, 0);
	}

	document.addEventListener('click', function (e) {
		if (e.target.closest('[data-coll-undo-button]')) {
			var undo = toastUndo;
			hideToast();
			if (undo) undo();
		} else if (e.target.closest('[data-coll-undo-close]')) {
			hideToast();
		}
	});

	// ---------------------------------------------------- saved list hooks --

	var pendingMemberships = {};
	var currentId = '';

	function onSavedPage() {
		return !!$('[data-coll-tabs]');
	}

	// app.js calls this when a star is switched off. The listing leaves every
	// collection with its save, since a collection holds only saved listings, and
	// the visitor is told so. On /saved the sentence joins the Undo bar; anywhere
	// else this shows a bar of its own.
	window.itchgrepUnsaved = function (entry) {
		if (!entry || !entry.id) return '';
		var affected = [];
		var result = mutate(function (list) {
			list.forEach(function (c) {
				var at = c.ids.indexOf(entry.id);
				if (at >= 0) {
					c.ids.splice(at, 1);
					affected.push({ id: c.id, name: c.name, at: at });
				}
			});
			if (!affected.length) return { error: '-' };
		});
		if (!result.ok || !affected.length) return '';
		pendingMemberships[entry.id] = affected;
		var sentence = 'It was also removed from ' + nameList(affected.map(function (a) { return a.name; })) + '.';
		if (onSavedPage()) {
			renderSavedPage(true, true);
			return sentence;
		}
		showToast('Removed ' + quoted(shownTitle(entry.title)) + ' from Saved. ' + sentence, function () {
			saveGame(entry);
			restoreMemberships(entry.id);
			applySavedState(document);
			updateSavedCount();
		});
		return '';
	};

	function restoreMemberships(id) {
		var affected = pendingMemberships[id];
		delete pendingMemberships[id];
		if (!affected) return;
		mutate(function (list) {
			affected.forEach(function (a) {
				var c = find(list, a.id);
				if (c && c.ids.indexOf(id) < 0 && c.ids.length < MAX_LISTINGS) c.ids.splice(Math.min(a.at, c.ids.length), 0, id);
			});
		});
	}

	window.itchgrepRestoreSave = function (id) {
		restoreMemberships(id);
		if (onSavedPage()) renderSavedPage(false);
	};

	window.itchgrepSavedView = function (store) {
		if (!currentId) return store;
		var current = find(readCollections().list, currentId);
		if (!current) return store;
		var out = {};
		members(current, store).forEach(function (id) {
			out[id] = store[id];
		});
		return out;
	};

	// --------------------------------------------------------- saved a card --

	// The listing a card stands for, read from its star, which carries the same
	// fields on every page.
	function cardEntry(card) {
		var star = $('[data-save-toggle]', card);
		if (!star) return null;
		return {
			id: star.getAttribute('data-game-id') || '',
			title: star.getAttribute('data-title') || '',
			author: star.getAttribute('data-author') || '',
			link: star.getAttribute('data-link') || '',
			thumb: star.getAttribute('data-thumb') || '',
			price: star.getAttribute('data-price') || '',
			savedAt: Date.now()
		};
	}

	// Saves a listing if it is not saved, and says whether it is saved now. Saving
	// is checked by reading the list back, because the save itself swallows a full
	// or refused store.
	function ensureSaved(entry, star) {
		if (isGameSaved(entry.id)) return { ok: true };
		if (Object.keys(readSavedStore()).length >= SAVED_CAP) {
			return { ok: false, message: 'Saved is limited to ' + SAVED_CAP + ' listings. Remove some before adding more.' };
		}
		saveGame(entry);
		if (!isGameSaved(entry.id)) return { ok: false, message: saveFailureText() };
		if (star) markSaveButton(star, true);
		updateSavedCount();
		return { ok: true };
	}

	// ----------------------------------------------------------- the menu --

	var openMenu = null;

	function isSheet() {
		return !!(window.matchMedia && window.matchMedia('(max-width: 40em)').matches);
	}

	function closeMenu(returnFocus) {
		if (!openMenu) return;
		var menu = openMenu.menu;
		var button = openMenu.button;
		openMenu = null;
		button.setAttribute('aria-expanded', 'false');
		menu.remove();
		if (returnFocus) button.focus();
	}

	function menuStatus(message, isError) {
		if (!openMenu) return;
		var status = $('.cm-status', openMenu.menu);
		status.textContent = message || '';
		status.classList.toggle('is-error', !!isError);
		if (message) announce(message);
	}

	function buildMenuList() {
		if (!openMenu) return;
		var menu = openMenu.menu;
		var entry = cardEntry(openMenu.card);
		var current = readCollections();
		var saved = readSavedStore();
		var list = $('ul', menu);
		var empty = $('.cm-empty', menu);
		list.textContent = '';
		current.list.forEach(function (c) {
			var li = document.createElement('li');
			var label = document.createElement('label');
			var box = document.createElement('input');
			box.type = 'checkbox';
			box.checked = !!entry && c.ids.indexOf(entry.id) >= 0;
			box.setAttribute('data-collection', c.id);
			var name = document.createElement('span');
			name.className = 'cm-name';
			name.textContent = c.name;
			name.title = c.name;
			var count = document.createElement('span');
			count.className = 'cm-n';
			var n = members(c, saved).length;
			count.textContent = String(n);
			var hidden = document.createElement('span');
			hidden.className = 'visually-hidden';
			hidden.textContent = n === 1 ? ' listing' : ' listings';
			count.appendChild(hidden);
			label.appendChild(box);
			label.appendChild(name);
			label.appendChild(count);
			li.appendChild(label);
			list.appendChild(li);
		});
		empty.hidden = current.list.length > 0;
		list.hidden = current.list.length === 0;
		if (current.status !== 'ok') menuStatus(TEXT[current.status], true);
	}

	function openCollectMenu(button) {
		var card = button.closest('.asset');
		if (!card) return;
		closeMenu(false);
		var entry = cardEntry(card);
		if (!entry || !entry.id) return;

		var menu = document.createElement('div');
		menu.className = 'collect-menu' + (isSheet() ? ' is-sheet' : '');
		menu.setAttribute('role', 'group');
		menu.setAttribute('aria-label', 'Add ' + shownTitle(entry.title) + ' to a collection');
		var heading = document.createElement('h4');
		heading.textContent = 'Add to a Collection';
		var list = document.createElement('ul');
		var empty = document.createElement('p');
		empty.className = 'cm-empty';
		empty.textContent = 'You have no collections yet. Name one to start.';
		var form = document.createElement('form');
		form.className = 'collect-new';
		var label = document.createElement('label');
		label.className = 'visually-hidden';
		label.textContent = 'New collection name';
		var input = document.createElement('input');
		input.type = 'text';
		input.maxLength = MAX_NAME;
		input.placeholder = 'New collection';
		input.autocomplete = 'off';
		input.id = 'collect-new-name';
		label.setAttribute('for', input.id);
		var create = document.createElement('button');
		create.type = 'submit';
		create.className = 'btn alt sm';
		create.textContent = 'Create';
		form.appendChild(label);
		form.appendChild(input);
		form.appendChild(create);
		var status = document.createElement('p');
		status.className = 'cm-status';
		menu.appendChild(heading);
		menu.appendChild(list);
		menu.appendChild(empty);
		menu.appendChild(form);
		menu.appendChild(status);
		card.appendChild(menu);
		button.setAttribute('aria-expanded', 'true');
		openMenu = { menu: menu, button: button, card: card };
		buildMenuList();

		if (!isSheet()) {
			var rect = menu.getBoundingClientRect();
			if (rect.left < 8) menu.classList.add('from-left');
		}
		var first = $('input[type="checkbox"]', menu) || input;
		first.focus();
		if (isSheet()) menu.scrollIntoView({ block: 'nearest' });
	}

	function afterMembershipChange() {
		buildMenuList();
		if (onSavedPage()) renderSavedPage(false);
	}

	document.addEventListener('change', function (e) {
		var box = e.target.closest && e.target.closest('.collect-menu input[type="checkbox"]');
		if (!box || !openMenu) return;
		var entry = cardEntry(openMenu.card);
		var star = $('[data-save-toggle]', openMenu.card);
		var id = box.getAttribute('data-collection');
		var add = box.checked;
		var name = '';
		if (add) {
			if (!ID_PATTERN.test(entry.id)) {
				box.checked = false;
				menuStatus('This listing can\u2019t be added to a collection.', true);
				return;
			}
			var saved = ensureSaved(entry, star);
			if (!saved.ok) {
				box.checked = false;
				menuStatus(saved.message, true);
				return;
			}
		}
		var result = mutate(function (list) {
			var c = find(list, id);
			if (!c) return { error: 'That collection is gone. Reload the page to see your collections.' };
			name = c.name;
			var at = c.ids.indexOf(entry.id);
			if (add && at < 0) {
				var saved = readSavedStore();
				c.ids = members(c, saved);
				if (c.ids.length >= MAX_LISTINGS) return { error: 'A collection can hold up to ' + MAX_LISTINGS + ' listings, and ' + quoted(c.name) + ' is full.' };
				c.ids.push(entry.id);
			} else if (!add && at >= 0) {
				c.ids.splice(at, 1);
			}
		});
		if (!result.ok) {
			box.checked = !add;
			menuStatus(result.message, true);
			return;
		}
		menuStatus(add ? 'Added to ' + quoted(name) + '.' : 'Removed from ' + quoted(name) + '.');
		var focused = document.activeElement;
		afterMembershipChange();
		var again = focused && focused.getAttribute && $('input[data-collection="' + focused.getAttribute('data-collection') + '"]', openMenu ? openMenu.menu : document);
		if (again && openMenu) again.focus();
	});

	document.addEventListener('submit', function (e) {
		var form = e.target.closest && e.target.closest('.collect-new');
		if (!form || !openMenu) return;
		e.preventDefault();
		var input = $('input', form);
		var entry = cardEntry(openMenu.card);
		var star = $('[data-save-toggle]', openMenu.card);
		if (!ID_PATTERN.test(entry.id)) {
			menuStatus('This listing can\u2019t be added to a collection.', true);
			return;
		}
		var made = '';
		var checked = null;
		var saved = ensureSaved(entry, star);
		if (!saved.ok) {
			menuStatus(saved.message, true);
			return;
		}
		var result = mutate(function (list) {
			if (list.length >= MAX_COLLECTIONS) return { error: 'You can have up to ' + MAX_COLLECTIONS + ' collections.' };
			checked = checkName(list, input.value, '');
			if (checked.error) return { error: checked.error };
			var c = { id: newId(), name: checked.name, ids: [entry.id] };
			made = c.name;
			list.push(c);
		});
		if (!result.ok) {
			menuStatus(result.message, true);
			input.focus();
			return;
		}
		input.value = '';
		afterMembershipChange();
		menuStatus('Made ' + quoted(made) + ' and added this listing to it.');
		input.focus();
	});

	document.addEventListener('click', function (e) {
		var button = e.target.closest('[data-collect-toggle]');
		if (button) {
			if (openMenu && openMenu.button === button) closeMenu(true);
			else openCollectMenu(button);
			return;
		}
		if (openMenu && !e.target.closest('.collect-menu')) closeMenu(false);
	});

	document.addEventListener('focusin', function (e) {
		if (!openMenu) return;
		if (openMenu.menu.contains(e.target) || openMenu.button === e.target) return;
		closeMenu(false);
	});

	document.addEventListener('keydown', function (e) {
		if (e.key !== 'Escape') return;
		if (openMenu) {
			e.preventDefault();
			closeMenu(true);
			return;
		}
		var panel = e.target.closest && e.target.closest('[data-follow-panel]');
		if (panel) {
			e.preventDefault();
			closeFollow(panel);
			return;
		}
		var form = e.target.closest && e.target.closest('.coll-form');
		if (form) {
			e.preventDefault();
			closeForm(form, true);
			return;
		}
		if (e.target.closest && e.target.closest('[data-coll-share-panel], [data-coll-share]') && closeSharePanel(true)) e.preventDefault();
	});

	window.addEventListener('resize', function () {
		if (openMenu && isSheet() !== openMenu.menu.classList.contains('is-sheet')) closeMenu(false);
	});

	// ------------------------------------------------------ the Saved page --

	var forms = { new: '[data-coll-new-form]', rename: '[data-coll-rename-form]' };

	function setNotice(message) {
		var box = $('[data-coll-notice]');
		if (!box) return;
		$('p', box).textContent = message || '';
		box.hidden = !message;
		if (message) announce(message);
	}

	function tabButton(label, count, active, attrs) {
		var b = document.createElement('button');
		b.type = 'button';
		b.className = 'cat-tab' + (active ? ' is-active' : '');
		if (active) b.setAttribute('aria-current', 'true');
		Object.keys(attrs || {}).forEach(function (k) {
			b.setAttribute(k, attrs[k]);
		});
		var text = document.createElement('span');
		text.className = 'cat-label';
		text.textContent = label;
		b.appendChild(text);
		if (count !== null) {
			b.appendChild(document.createTextNode(' '));
			var n = document.createElement('span');
			n.className = 'cat-count';
			n.textContent = String(count);
			var hidden = document.createElement('span');
			hidden.className = 'visually-hidden';
			hidden.textContent = count === 1 ? ' listing' : ' listings';
			n.appendChild(hidden);
			b.appendChild(n);
		}
		return b;
	}

	function setEmptyText(collection) {
		var box = document.getElementById('saved-empty');
		if (!box) return;
		var title = $('h2', box);
		var text = $('p', box);
		if (collection) {
			title.textContent = 'This collection is empty.';
			text.textContent = 'Use the folder button on any listing to add it here.';
		} else {
			title.textContent = 'Nothing saved yet.';
			text.textContent = 'Select \u2606 on any result to keep it here. Use the folder button to put it in a collection.';
		}
	}

	var lastFocus = '';

	// Draws the tabs, the heading and the grid for the current state. keepForms
	// leaves an open name form as it is.
	function renderSavedPage(keepForms, skipGrid) {
		var tabs = $('[data-coll-tabs]');
		if (!tabs) return;
		var current = readCollections();
		var saved = readSavedStore();
		var total = Object.keys(saved).length;
		if (currentId && !find(current.list, currentId)) {
			currentId = '';
			if (window.history && history.replaceState) history.replaceState(null, '', location.pathname + location.search);
		}
		var collection = currentId ? find(current.list, currentId) : null;

		setNotice(current.status === 'ok' ? '' : TEXT[current.status]);

		var tablist = $('[data-coll-tablist]', tabs);
		tablist.textContent = '';
		tablist.appendChild(tabButton('All saved', total, !collection, { 'data-coll-tab': '' }));
		current.list.forEach(function (c) {
			tablist.appendChild(tabButton(c.name, members(c, saved).length, collection === c, { 'data-coll-tab': c.id }));
		});
		var add = document.createElement('button');
		add.type = 'button';
		add.className = 'cat-tab cat-add';
		add.setAttribute('data-coll-add', '');
		add.textContent = '+ New collection';
		tablist.appendChild(add);
		tabs.hidden = !(total > 0 || current.list.length > 0);
		var privacy = $('[data-coll-privacy]');
		if (privacy) privacy.hidden = current.list.length === 0;

		var head = $('[data-coll-head]');
		var meta = $('[data-coll-meta]');
		head.hidden = !collection;
		meta.hidden = !collection;
		if (!keepForms) {
			closeForm($(forms.rename), false);
			if (!collection) closeForm($(forms.new), false);
		}
		if (collection) {
			var count = members(collection, saved).length;
			$('[data-coll-name]', head).textContent = collection.name;
			meta.textContent = plural(count, 'listing', 'listings') + '. A share link shows this list to anyone who has it.';
		}
		var panel = $('[data-coll-share-panel]');
		if (panel && !panel.hidden) fillShare(collection);
		if (panel && !collection) {
			panel.hidden = true;
			$('[data-coll-share]').setAttribute('aria-expanded', 'false');
		}

		if (skipGrid) return;
		setEmptyText(collection);
		renderSavedGrid();
		applySavedState(document);
		if (lastFocus) {
			var target = $(lastFocus);
			lastFocus = '';
			if (target) target.focus();
		}
	}

	function closeForm(form, returnFocus) {
		if (!form || form.hidden) return;
		form.hidden = true;
		var input = $('input[type="text"]', form);
		if (input) input.value = '';
		if (returnFocus) {
			var back = form.matches(forms.rename) ? $('[data-coll-rename]') : $('[data-coll-add]');
			if (back) back.focus();
		}
	}

	function openForm(selector, value) {
		var form = $(selector);
		if (!form) return;
		form.hidden = false;
		var input = $('input[type="text"]', form);
		input.value = value || '';
		input.focus();
		input.select();
	}

	function selectCollection(id, focusSelector) {
		currentId = id;
		if (window.history && history.replaceState) {
			history.replaceState(null, '', location.pathname + location.search + (id ? '#c=' + id : ''));
		}
		lastFocus = focusSelector || '';
		renderSavedPage(false);
	}

	function shareLink(collection) {
		var ids = members(collection, readSavedStore());
		return window.location.origin + '/shared' + encodeShare(collection.name, ids);
	}

	function fillShare(collection) {
		var panel = $('[data-coll-share-panel]');
		if (!panel || !collection) return;
		var count = members(collection, readSavedStore()).length;
		$('[data-coll-share-title]', panel).textContent = 'Share ' + quoted(collection.name);
		var text = $('[data-coll-share-text]', panel);
		var row = $('.copy-row', panel);
		var status = $('[data-coll-copy-status]', panel);
		status.textContent = '';
		if (count === 0) {
			text.textContent = 'This collection is empty. Add listings to it, then share it.';
			row.hidden = true;
			return;
		}
		row.hidden = false;
		text.textContent = count === 1
			? 'Anyone with this link can see this listing and save their own copy.'
			: 'Anyone with this link can see these ' + count + ' listings and save their own copy.';
		$('[data-coll-share-url]', panel).value = shareLink(collection);
	}

	function copyText(input, statusEl) {
		var value = input.value;
		function done(ok) {
			statusEl.textContent = ok ? 'Address copied.' : 'Couldn\u2019t copy. The address is selected, so you can copy it yourself.';
			statusEl.classList.toggle('is-error', !ok);
			announce(statusEl.textContent);
			if (!ok) {
				input.focus();
				input.select();
			}
		}
		input.select();
		if (navigator.clipboard && navigator.clipboard.writeText) {
			navigator.clipboard.writeText(value).then(function () {
				done(true);
			}, function () {
				done(fallbackCopy());
			});
			return;
		}
		done(fallbackCopy());
	}

	function fallbackCopy() {
		try {
			return !!document.execCommand('copy');
		} catch (err) {
			return false;
		}
	}

	function closeSharePanel(returnFocus) {
		var panel = $('[data-coll-share-panel]');
		var toggle = $('[data-coll-share]');
		if (!panel || panel.hidden) return false;
		panel.hidden = true;
		if (toggle) {
			toggle.setAttribute('aria-expanded', 'false');
			if (returnFocus) toggle.focus();
		}
		return true;
	}

	// A click outside the share panel and the name forms closes them (the forms
	// that are open for a new or renamed collection keep what is typed only while
	// they are in use).
	document.addEventListener('click', function (e) {
		if (!e.target.closest('[data-coll-share-panel], [data-coll-share]')) closeSharePanel(false);
		if (!e.target.closest('[data-coll-rename-form], [data-coll-rename]')) closeForm($(forms.rename), false);
	});

	document.addEventListener('click', function (e) {
		var tab = e.target.closest('[data-coll-tab]');
		if (tab) {
			var id = tab.getAttribute('data-coll-tab');
			selectCollection(id, '[data-coll-tab="' + id + '"]');
			return;
		}
		if (e.target.closest('[data-coll-add]')) {
			if (readCollections().list.length >= MAX_COLLECTIONS) {
				setNotice('You can have up to ' + MAX_COLLECTIONS + ' collections.');
				return;
			}
			setNotice('');
			openForm(forms.new, '');
			return;
		}
		if (e.target.closest('[data-coll-cancel]')) {
			closeForm(e.target.closest('.coll-form'), true);
			return;
		}
		if (e.target.closest('[data-coll-rename]')) {
			var c = find(readCollections().list, currentId);
			if (c) openForm(forms.rename, c.name);
			return;
		}
		if (e.target.closest('[data-coll-delete]')) {
			deleteCurrent();
			return;
		}
		var share = e.target.closest('[data-coll-share]');
		if (share) {
			var panel = $('[data-coll-share-panel]');
			var open = panel.hidden;
			panel.hidden = !open;
			share.setAttribute('aria-expanded', open ? 'true' : 'false');
			if (open) {
				fillShare(find(readCollections().list, currentId));
				var url = $('[data-coll-share-url]', panel);
				if (!$('.copy-row', panel).hidden) url.focus();
			}
			return;
		}
		if (e.target.closest('[data-coll-copy]')) {
			var scope = e.target.closest('[data-coll-share-panel]');
			copyText($('[data-coll-share-url]', scope), $('[data-coll-copy-status]', scope));
		}
	});

	document.addEventListener('submit', function (e) {
		var form = e.target.closest && e.target.closest('.coll-form');
		if (!form) return;
		e.preventDefault();
		var input = $('input[type="text"]', form);
		var isNew = form.matches(forms.new);
		var made = null;
		var result = mutate(function (list) {
			if (isNew && list.length >= MAX_COLLECTIONS) return { error: 'You can have up to ' + MAX_COLLECTIONS + ' collections.' };
			var checked = checkName(list, input.value, isNew ? '' : currentId);
			if (checked.error) return { error: checked.error };
			if (isNew) {
				made = { id: newId(), name: checked.name, ids: [] };
				list.push(made);
			} else {
				var c = find(list, currentId);
				if (!c) return { error: 'That collection is gone. Reload the page to see your collections.' };
				c.name = checked.name;
				made = c;
			}
		});
		if (!result.ok) {
			setNotice(result.message);
			input.focus();
			return;
		}
		setNotice('');
		closeForm(form, false);
		announce((isNew ? 'Made ' : 'Renamed to ') + quoted(made.name) + '.');
		if (isNew) selectCollection(made.id, '[data-coll-tab="' + made.id + '"]');
		else {
			lastFocus = '[data-coll-rename]';
			renderSavedPage(false);
		}
	});

	function deleteCurrent() {
		var removed = null;
		var at = -1;
		var result = mutate(function (list) {
			at = list.findIndex(function (c) {
				return c.id === currentId;
			});
			if (at < 0) return { error: 'That collection is gone. Reload the page to see your collections.' };
			removed = list.splice(at, 1)[0];
		});
		if (!result.ok) {
			setNotice(result.message);
			return;
		}
		setNotice('');
		currentId = '';
		if (window.history && history.replaceState) history.replaceState(null, '', location.pathname + location.search);
		lastFocus = '[data-coll-tab=""]';
		renderSavedPage(false);
		showToast('Deleted ' + quoted(removed.name) + '. The listings are still saved.', function () {
			var back = mutate(function (list) {
				if (list.length >= MAX_COLLECTIONS) return { error: 'You can have up to ' + MAX_COLLECTIONS + ' collections.' };
				if (findByName(list, removed.name, '')) removed.name = uniqueName(list, removed.name);
				list.splice(Math.min(at, list.length), 0, removed);
			});
			if (!back.ok) {
				setNotice(back.message);
				return;
			}
			lastFocus = '[data-coll-tab="' + removed.id + '"]';
			selectCollection(removed.id, lastFocus);
		});
	}

	// A name that no collection has, from one it clashes with: "Name (2)", "Name
	// (3)", cut so that it still fits.
	function uniqueName(list, name) {
		for (var n = 2; n < 1000; n++) {
			var suffix = ' (' + n + ')';
			var base = codePoints(name).slice(0, MAX_NAME - suffix.length).join('').trim();
			if (!findByName(list, base + suffix, '')) return base + suffix;
		}
		return name;
	}

	// ----------------------------------------------------------- share links --

	function encodeShare(name, ids) {
		return '#v=' + VERSION + '&n=' + encodeURIComponent(name) + '&i=' + ids.map(function (id) {
			return parseInt(id, 10).toString(36);
		}).join('.');
	}

	var BAD_LINK = 'The link is damaged or incomplete. Ask the person who sent it to share it again.';

	// Reads a share link's fragment. Everything is checked: the parts, their order
	// is free but each appears once, nothing else may be there, the name must be
	// clean text of a fitting length, and every id must be a canonical number.
	// Anything else is refused with a sentence to show.
	function parseShare(hash) {
		if (hash.length > MAX_HASH) return { ok: false, text: 'The link is too long to be a collection. Ask the person who sent it to share it again.' };
		var body = hash.charAt(0) === '#' ? hash.slice(1) : hash;
		if (!body) return { ok: false, title: 'This Page Needs a Share Link', text: 'Open a collection on the Saved page, choose Share link, and send that link.' };
		var found = {};
		var parts = body.split('&');
		for (var i = 0; i < parts.length; i++) {
			var at = parts[i].indexOf('=');
			if (at < 1) return { ok: false, text: BAD_LINK };
			var key = parts[i].slice(0, at);
			if (key !== 'v' && key !== 'n' && key !== 'i') return { ok: false, text: BAD_LINK };
			if (Object.prototype.hasOwnProperty.call(found, key)) return { ok: false, text: BAD_LINK };
			found[key] = parts[i].slice(at + 1);
		}
		if (found.v === undefined || found.n === undefined || found.i === undefined) return { ok: false, text: BAD_LINK };
		if (!/^[0-9]{1,3}$/.test(found.v)) return { ok: false, text: BAD_LINK };
		if (Number(found.v) > VERSION) return { ok: false, text: 'This link was made by a newer version of itchgrep. Reload the page to get the new version, or try again later.' };
		if (Number(found.v) !== VERSION) return { ok: false, text: BAD_LINK };

		var name;
		try {
			name = decodeURIComponent(found.n.replace(/\+/g, ' '));
		} catch (err) {
			return { ok: false, text: BAD_LINK };
		}
		// A good name is one cleanName leaves as it is.
		if (!name || cleanName(name) !== name) return { ok: false, text: BAD_LINK };
		if (codePoints(name).length > MAX_NAME) return { ok: false, text: BAD_LINK };

		if (!/^[0-9a-z]{1,11}(\.[0-9a-z]{1,11})*$/.test(found.i)) return { ok: false, text: BAD_LINK };
		var raw = found.i.split('.');
		if (raw.length > MAX_LISTINGS) return { ok: false, text: 'This link lists more than ' + MAX_LISTINGS + ' listings, which is more than a collection can hold.' };
		var ids = [];
		var seen = {};
		for (var j = 0; j < raw.length; j++) {
			var n = parseInt(raw[j], 36);
			var id = String(n);
			if (!Number.isSafeInteger(n) || n.toString(36) !== raw[j] || !ID_PATTERN.test(id) || seen[id]) return { ok: false, text: BAD_LINK };
			seen[id] = true;
			ids.push(id);
		}
		return { ok: true, name: name, ids: ids };
	}

	var shared = { name: '', ids: [], explicit: false };

	function sharedProblem(title, text, retry) {
		var problem = $('[data-shared-problem]');
		$('[data-shared-problem-title]', problem).textContent = title || 'This Link Doesn\u2019t Open a Collection';
		$('[data-shared-problem-text]', problem).textContent = text;
		$('[data-shared-retry]', problem).hidden = !retry;
		problem.hidden = false;
		$('[data-shared-region]').hidden = true;
		$('[data-shared-banner]').hidden = true;
		announce(text);
	}

	function loadShared(focusExplicit) {
		var problem = $('[data-shared-problem]');
		problem.hidden = true;
		var request = new XMLHttpRequest();
		request.open('POST', '/shared/listings');
		request.setRequestHeader('Content-Type', 'application/json');
		request.responseType = 'text';
		request.onload = function () {
			if (request.status === 200) return showShared(request.responseText, focusExplicit);
			if (request.status === 429) return sharedProblem('Too Many Requests', 'You\u2019ve opened a lot of pages in a short time. Wait a minute, then try again.', true);
			if (request.status === 503) return sharedProblem('Listings Are Busy', 'itchgrep is busy or still loading. Try again in a moment.', true);
			sharedProblem('', BAD_LINK, false);
		};
		request.onerror = function () {
			sharedProblem('The Listings Didn\u2019t Load', 'itchgrep couldn\u2019t be reached. Check your connection and try again.', true);
		};
		request.send(JSON.stringify({ ids: shared.ids, explicit: shared.explicit }));
	}

	function showShared(html, focusExplicit) {
		var region = $('[data-shared-region]');
		// The answer is this site's own markup, but it is parsed rather than
		// assigned, so a script in it could never run.
		var doc = new DOMParser().parseFromString(html, 'text/html');
		region.replaceChildren.apply(region, Array.from(doc.body.childNodes).map(function (node) {
			return document.importNode(node, true);
		}));
		region.hidden = false;
		var root = region.firstElementChild;
		var found = root ? Number(root.getAttribute('data-found')) : 0;
		var missing = root ? Number(root.getAttribute('data-missing')) : 0;
		var hidden = root ? Number(root.getAttribute('data-explicit-hidden')) : 0;
		applySavedState(region);
		var banner = $('[data-shared-banner]');
		banner.hidden = found === 0;
		$('[data-shared-copy]').disabled = false;
		var lede = $('[data-shared-lede]');
		if (found === 0 && hidden === 0) {
			lede.textContent = 'None of the listings in this collection are available on itchgrep now.';
		} else {
			lede.textContent = 'A shared collection of ' + plural(shared.ids.length, 'listing', 'listings') + ', kept in this link.';
		}
		announce(plural(found, 'listing', 'listings') + ' shown.' + (missing ? ' ' + missing + ' no longer available.' : ''));
		if (focusExplicit) {
			var again = $('[data-shared-explicit]', region);
			(again || $('h1')).focus();
		}
	}

	document.addEventListener('click', function (e) {
		var toggle = e.target.closest('[data-shared-explicit]');
		if (toggle) {
			shared.explicit = toggle.getAttribute('data-shared-explicit') === 'show';
			loadShared(true);
			return;
		}
		if (e.target.closest('[data-shared-retry]')) {
			loadShared(false);
			return;
		}
		if (e.target.closest('[data-shared-copy]')) copyShared();
	});

	// Makes a collection in this browser from the cards on the page: it saves the
	// listings that are not saved yet, then lists them. Nothing is changed if any
	// of it can't be done.
	function copyShared() {
		var status = $('[data-shared-copy-status]');
		function fail(message) {
			status.textContent = message;
			announce(message);
		}
		var entries = $$('[data-shared-grid] .asset').map(cardEntry).filter(function (e) {
			return e && ID_PATTERN.test(e.id);
		});
		if (!entries.length) return fail('There are no listings to copy.');
		var saved = readSavedStore();
		var fresh = entries.filter(function (e) {
			return !Object.prototype.hasOwnProperty.call(saved, e.id);
		});
		if (Object.keys(saved).length + fresh.length > SAVED_CAP) {
			return fail('Saving this copy would go over the limit of ' + SAVED_CAP + ' saved listings. Remove some saved listings first.');
		}
		var before = readCollections();
		if (before.status === 'newer' || before.status === 'unavailable') return fail(TEXT[before.status]);
		if (before.list.length >= MAX_COLLECTIONS) return fail('You can have up to ' + MAX_COLLECTIONS + ' collections.');
		var now = Date.now();
		fresh.forEach(function (entry, i) {
			entry.savedAt = now - i;
			saveGame(entry);
		});
		var missingSave = entries.some(function (e) {
			return !isGameSaved(e.id);
		});
		if (missingSave) return fail(saveFailureText());
		var madeId = '';
		var result = mutate(function (list) {
			var name = findByName(list, shared.name, '') ? uniqueName(list, shared.name) : shared.name;
			var c = { id: newId(), name: name, ids: entries.map(function (e) { return e.id; }).slice(0, MAX_LISTINGS) };
			madeId = c.id;
			list.push(c);
		});
		if (!result.ok) return fail(result.message);
		updateSavedCount();
		window.location.assign('/saved#c=' + madeId);
	}

	function openSharedPage() {
		var title = $('[data-shared-title]');
		var parsed = parseShare(window.location.hash);
		if (!parsed.ok) {
			sharedProblem(parsed.title, parsed.text, false);
			return;
		}
		shared.name = parsed.name;
		shared.ids = parsed.ids;
		title.textContent = parsed.name;
		document.title = parsed.name + ' \u2014 itchgrep';
		$('[data-shared-lede]').textContent = 'A shared collection of ' + plural(parsed.ids.length, 'listing', 'listings') + ', kept in this link.';
		loadShared(false);
	}

	// -------------------------------------------------------- follow panel --

	function closeFollow(panel) {
		panel.hidden = true;
		var link = $('[data-follow-open]');
		if (link) {
			link.setAttribute('aria-expanded', 'false');
			link.focus();
		}
	}

	document.addEventListener('click', function (e) {
		var link = e.target.closest('[data-follow-open]');
		if (link) {
			var panel = document.getElementById('follow-panel');
			if (!panel) return;
			e.preventDefault();
			link.setAttribute('aria-controls', 'follow-panel');
			if (panel.hidden) {
				panel.hidden = false;
				link.setAttribute('aria-expanded', 'true');
				var input = $('#feed-url', panel);
				input.focus();
				input.select();
			} else {
				closeFollow(panel);
			}
			return;
		}
		if (e.target.closest('[data-follow-close]')) {
			closeFollow(e.target.closest('[data-follow-panel]'));
			return;
		}
		var copy = e.target.closest('[data-copy]');
		if (copy) {
			var scope = copy.closest('[data-follow-panel]');
			if (scope) copyText(document.getElementById(copy.getAttribute('data-copy')), $('[data-copy-status]', scope));
		}
	});

	// -------------------------------------------------------------- events --

	window.addEventListener('storage', function (e) {
		if (e.key !== KEY && e.key !== null && e.key !== SAVED_KEY) return;
		if (openMenu) buildMenuList();
		if (onSavedPage()) renderSavedPage(true);
	});

	document.addEventListener('DOMContentLoaded', function () {
		if (onSavedPage()) {
			var m = /^#c=([a-z0-9]{1,24})$/.exec(window.location.hash);
			if (m) currentId = m[1];
			renderSavedPage(false);
		}
		if ($('[data-shared-page]')) openSharedPage();
	});

	window.addEventListener('hashchange', function () {
		if ($('[data-shared-page]')) openSharedPage();
		else if (onSavedPage()) {
			var m = /^#c=([a-z0-9]{1,24})$/.exec(window.location.hash);
			currentId = m ? m[1] : '';
			renderSavedPage(false);
		}
	});

	document.documentElement.classList.add('coll-ready');
})();
