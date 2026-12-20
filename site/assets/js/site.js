// Behaviour shared by every page: the theme toggle, a copy button on each
// code block, a link on each section heading, and the "on this page"
// highlight. Nothing here is global.
(function () {
  var root = document.documentElement;

  var toggle = document.getElementById('theme');
  function syncThemeToggle() {
    if (!toggle) return;
    var isDark = root.dataset.theme === 'dark';
    toggle.setAttribute('aria-pressed', isDark ? 'true' : 'false');
    toggle.setAttribute('aria-label', 'Toggle color theme (current: ' + (isDark ? 'dark' : 'light') + ')');
  }
  if (toggle) {
    syncThemeToggle();
    toggle.onclick = function () {
      var theme = root.dataset.theme === 'dark' ? 'light' : 'dark';
      root.dataset.theme = theme;
      syncThemeToggle();
      // Storage can be blocked; the toggle still works for this page view.
      try { localStorage.setItem('aide-theme', theme); } catch (e) {}
    };
  }

  document.querySelectorAll('article pre').forEach(function (pre) {
    var box = document.createElement('div');
    box.className = 'code';
    pre.parentNode.insertBefore(box, pre);
    box.appendChild(pre);
    var code = pre.querySelector('code[data-lang]');
    if (code) {
      var lang = document.createElement('span');
      lang.className = 'lang';
      lang.textContent = code.dataset.lang;
      box.appendChild(lang);
    }
    // The clipboard API exists only on https and localhost.
    if (!navigator.clipboard) return;
    var button = document.createElement('button');
    button.type = 'button';
    button.textContent = 'copy';
    button.onclick = function () {
      navigator.clipboard.writeText(pre.textContent).then(function () {
        button.textContent = 'copied';
        setTimeout(function () { button.textContent = 'copy'; }, 1400);
      }).catch(function () {});
    };
    box.appendChild(button);
  });

  document.querySelectorAll('article h2[id]').forEach(function (h) {
    var a = document.createElement('a');
    a.className = 'anchor';
    a.href = '#' + h.id;
    a.textContent = '#';
    a.setAttribute('aria-label', 'Link to this section');
    h.appendChild(document.createTextNode(' '));
    h.appendChild(a);
  });

  // Highlights the "on this page" entry for the heading nearest the top.
  var links = Object.create(null);
  document.querySelectorAll('.toc a').forEach(function (a) {
    var id = a.hash.slice(1);
    try { id = decodeURIComponent(id); } catch (e) {}
    if (id) links[id] = a;
  });
  if (!('IntersectionObserver' in window)) return;
  var spy = new IntersectionObserver(function (entries) {
    entries.forEach(function (e) {
      if (!e.isIntersecting || !links[e.target.id]) return;
      Object.keys(links).forEach(function (k) { links[k].classList.toggle('on', k === e.target.id); });
    });
  }, { rootMargin: '-70px 0px -70% 0px' });
  document.querySelectorAll('article h2[id], article h3[id]').forEach(function (h) { spy.observe(h); });
})();
