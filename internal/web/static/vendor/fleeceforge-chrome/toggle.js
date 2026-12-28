// FleeceForge theme toggle. Wires #theme-toggle (aria-pressed = dark is showing), saves the choice in localStorage ('theme'), and follows
// system changes while no choice is saved. Load with defer or inline at the end of <body>. Plain script text: it can be linked or inlined (CSP nonce).
// On fleeceforge.com and tools.fleeceforge.com a click also sets the shared ff_theme cookie (owner decision D10, 2026-11-13): first party, for all of
// fleeceforge.com, holding only "light" or "dark", one year, Secure, SameSite=Lax. Nothing sets it on page load; theme.js reads it before first paint.
(function () {
  var root = document.documentElement, key = 'theme';
  var system = matchMedia('(prefers-color-scheme: dark)');
  var shared = /^(tools\.)?fleeceforge\.com$/.test(location.hostname);
  function isDark() { return root.dataset.theme ? root.dataset.theme === 'dark' : system.matches; }
  function init() {
    var btn = document.getElementById('theme-toggle');
    if (!btn) return;
    var sync = function () { btn.setAttribute('aria-pressed', String(isDark())); };
    btn.addEventListener('click', function () {
      var next = isDark() ? 'light' : 'dark';
      root.dataset.theme = next;
      try { localStorage.setItem(key, next); } catch (e) {}
      if (shared) try { document.cookie = 'ff_theme=' + next + '; Domain=fleeceforge.com; Path=/; Max-Age=31536000; Secure; SameSite=Lax'; } catch (e) {}
      sync();
    });
    system.addEventListener('change', sync);
    sync();
    // The knob has no transition until the first state is set, so a dark-theme visitor doesn't see it slide on load.
    requestAnimationFrame(function () { requestAnimationFrame(function () { btn.classList.add('is-ready'); }); });
  }
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', init); else init();
})();
