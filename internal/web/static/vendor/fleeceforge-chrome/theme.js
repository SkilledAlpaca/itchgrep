// Runs blocking in <head>, before first paint: marks the page as scripted (.js, which shows the theme toggle and the pricing and legal
// tabs) and applies a saved light or dark choice. The toggle itself is toggle.js. Plain script text: it can be linked or inlined (CSP nonce).
// Shared choice (owner decision D10, 2026-11-13): on fleeceforge.com and tools.fleeceforge.com the ff_theme cookie (Domain=fleeceforge.com, set
// only by the toggle) wins, so a choice made on either site shows on both. Otherwise this site's own localStorage 'theme' applies (cookies blocked,
// or a host that isn't one of the two sites, such as a review server). With neither, the system setting applies.
(function () {
  var root = document.documentElement, saved = null, m;
  root.classList.add('js');
  if (/^(tools\.)?fleeceforge\.com$/.test(location.hostname)) {
    try { m = document.cookie.match(/(?:^|;\s*)ff_theme=(light|dark)(?:;|$)/); } catch (e) {}
    if (m) saved = m[1];
  }
  if (!saved) try { saved = localStorage.getItem('theme'); } catch (e) {}
  if (saved === 'light' || saved === 'dark') root.dataset.theme = saved;
})();
