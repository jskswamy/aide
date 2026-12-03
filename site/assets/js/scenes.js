// Homepage behaviour: the install copy button, the fade-in of text blocks,
// and the scene player. Each terminal arrives with its finished text in the
// page and its steps in a JSON script element (partials/terminal.html). The
// player clears a terminal and retypes it once it is on screen. Nothing here
// is global.
(function () {
  // The clipboard API exists only on https and localhost.
  var copy = document.getElementById('copy');
  if (copy && navigator.clipboard) {
    copy.hidden = false;
    copy.onclick = function () {
      navigator.clipboard.writeText(document.getElementById('cmd').textContent).then(function () {
        copy.textContent = 'copied';
        setTimeout(function () { copy.textContent = 'copy'; }, 1400);
      });
    };
  }

  // Without the observer the page keeps its finished terminals and visible
  // text. The "js" class hides text blocks until they scroll in; it is set
  // here, not inline, so the text stays visible if this script never loads.
  if (!('IntersectionObserver' in window)) return;
  document.documentElement.classList.add('js');

  var io = new IntersectionObserver(function (es) { es.forEach(function (e) { if (e.isIntersecting) { e.target.classList.add('in'); io.unobserve(e.target); } }); }, { threshold: 0.15 });
  document.querySelectorAll('.reveal').forEach(function (el) { io.observe(el); });

  // With reduced motion nothing is typed: the finished terminals stay.
  if (window.matchMedia('(prefers-reduced-motion: reduce)').matches) return;

  function sleep(ms) { return new Promise(function (r) { setTimeout(r, ms); }); }
  function steps(term) { return term.steps || (term.steps = JSON.parse(term.querySelector('script[type="application/json"]').textContent)); }
  function line(screen, cls) { var d = document.createElement('span'); d.className = 'l' + (cls ? ' ' + cls : ''); screen.appendChild(d); return d; }
  // Clearing a terminal keeps its finished height, so the page below does not jump while it retypes.
  function reset(term, wait) { var s = term.querySelector('.screen'); s.style.minHeight = s.offsetHeight + 'px'; s.textContent = ''; term.classList.remove('done'); term.classList.toggle('wait', !!wait); }

  // Types one scene; returns false when tok.id changed (a replay took over).
  async function play(term, tok, id) {
    var scene = steps(term), screen = term.querySelector('.screen');
    reset(term, false);
    for (var i = 0; i < scene.length; i++) {
      var s = scene[i];
      if (s.cmd !== undefined) {
        var d = line(screen), p = document.createElement('span'), t = document.createElement('span'), c = document.createElement('span');
        p.className = 'p'; p.textContent = '$ '; c.className = 'cur';
        d.appendChild(p); d.appendChild(t); d.appendChild(c);
        await sleep(350);
        for (var j = 0; j < s.cmd.length; j++) { if (tok.id !== id) return false; t.textContent += s.cmd[j]; await sleep(16 + Math.random() * 30); }
        await sleep(260);
        d.removeChild(c);
      } else if (s.cap) {
        if (i > 0) await sleep(450);
        line(screen, 'capl').textContent = s.cap;
        await sleep(s.pause || 650);
      } else if (s.key) {
        var k = document.createElement('span'); k.className = 'key'; k.textContent = s.key; line(screen).appendChild(k);
        await sleep(s.pause);
      } else {
        line(screen, s.cls).textContent = s.out;
        await sleep(s.pause || 110);
      }
      if (tok.id !== id) return false;
    }
    term.classList.add('done');
    return true;
  }

  // Resolves once the whole terminal is on screen (or 90% of the window, if it is taller than that).
  function whenVisible(el) {
    return new Promise(function (res) {
      var th = Math.min(1, (window.innerHeight * 0.9) / (el.offsetHeight || 1)) * 0.97;
      var ob = new IntersectionObserver(function (es) { if (es[0].isIntersecting && es[0].intersectionRatio >= th) { ob.disconnect(); res(); } }, { threshold: th });
      ob.observe(el);
    });
  }
  // Shows a scene's finished text at once, with no typing.
  function fill(term) {
    var screen = term.querySelector('.screen'); screen.textContent = '';
    steps(term).forEach(function (s) {
      if (s.cmd !== undefined) { var d = line(screen), p = document.createElement('span'), t = document.createElement('span'); p.className = 'p'; p.textContent = '$ '; t.textContent = s.cmd; d.appendChild(p); d.appendChild(t); }
      else if (s.cap) line(screen, 'capl').textContent = s.cap;
      else if (s.key) { var k = document.createElement('span'); k.className = 'key'; k.textContent = s.key; line(screen).appendChild(k); }
      else if (s.out !== undefined) line(screen, s.cls).textContent = s.out;
    });
  }
  // A kept height is for one width only; a rotated or resized page measures again.
  window.addEventListener('resize', function () { document.querySelectorAll('.term .screen').forEach(function (s) { s.style.minHeight = ''; }); });
  // The hero plays once and has no replay.
  document.querySelectorAll('.term[data-auto]').forEach(function (t) { fill(t); whenVisible(t).then(function () { play(t, { id: 0 }, 0); }); });

  // In a section every terminal plays at the same time, each once it is on
  // screen. Until then it shows its finished text.
  document.querySelectorAll('section.story').forEach(function (sec) {
    var terms = sec.querySelectorAll('.term[data-scene]'), tok = { id: 0 };
    function story() {
      var id = ++tok.id;
      terms.forEach(function (t) {
        reset(t, false); fill(t);
        whenVisible(t).then(function () { if (tok.id === id) play(t, tok, id); });
      });
    }
    story();
    sec.querySelectorAll('.replay').forEach(function (b) { b.hidden = false; b.onclick = story; });
  });
})();
