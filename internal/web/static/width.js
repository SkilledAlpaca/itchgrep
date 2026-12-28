// Runs blocking in <head>, before first paint, as the kit's theme.js does: a
// saved "full width" choice goes on <html> before anything is drawn, so the
// page does not jump from the narrow layout to the wide one. The button that
// changes it is in app.js. Storage can throw (blocked cookies), and then the
// page keeps its default width.
(function () {
  try {
    if (localStorage.getItem('itchgrep-width') === 'full') document.documentElement.dataset.width = 'full';
  } catch (e) {}
})();

// Controls that only app.js can work are hidden until it has started, and the
// no-script forms (the Apply buttons, the "?" link) are hidden while it is
// expected. app.js ends by adding js-ready to <html>. This waits for the load
// event, which comes after every deferred script has run, and if the class is
// still missing then (the file did not load, or it failed part way) marks the
// page js-late, which swaps the two sets over.
window.addEventListener('load', function () {
  var root = document.documentElement;
  if (!root.classList.contains('js-ready')) root.classList.add('js-late');
});
