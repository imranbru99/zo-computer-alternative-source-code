(() => {
  const $ = (s, r = document) => r.querySelector(s), $$ = (s, r = document) => [...r.querySelectorAll(s)];
  $$('[data-toggle]').forEach(b => b.onclick = () => document.getElementById(b.dataset.toggle).classList.toggle('open'));
  $$('[data-submit]').forEach(s => s.onchange = () => s.form.submit());
  $$('[data-print]').forEach(b => b.onclick = () => print());
  const sent = new WeakMap();
  document.addEventListener('submit', e => {
    const b = e.submitter, f = e.target; if (b && b.dataset.confirm && !confirm(b.dataset.confirm)) return e.preventDefault();
    if (e.defaultPrevented || f.getAttribute('method') !== 'post') return;
    const what = [b?.getAttribute('formaction') || f.getAttribute('action'), ...[...new FormData(f)].map(([k, v]) => k + '=' + (v.name ?? v)), b?.name, b?.value].join('\n');
    if (sent.get(f) === what) return e.preventDefault(); // a double click sends the same form only once
    setTimeout(() => { if (!e.defaultPrevented) { sent.set(f, what); setTimeout(() => sent.delete(f), 10000); } });
  });
  const links = $$('aside nav a').filter(a => location.pathname === a.pathname || (!['/app', '/admin'].includes(a.pathname) && location.pathname.startsWith(a.pathname + '/')));
  if (links.length) links.at(-1).classList.add('on');
  if (document.body.classList.contains('app')) {
    const es = new EventSource('/app/live'); window.live = es;
    addEventListener('pagehide', () => es.close()); addEventListener('pageshow', e => { if (e.persisted) location.reload(); });
    es.addEventListener('notification', e => {
      const d = JSON.parse(e.data), u = $('#unread'); u.hidden = false; u.textContent = +(u.textContent || 0) + 1;
      const t = document.createElement('a'); t.className = 'toast'; t.textContent = d.title; t.href = d.href || '/app/notifications'; document.body.append(t); setTimeout(() => t.remove(), 6000);
    });
  }
})();
(() => {
  const $ = (s, r = document) => r.querySelector(s), $$ = (s, r = document) => [...r.querySelectorAll(s)];
  document.documentElement.classList.add('js');
  $$('[data-copy]').forEach(b => b.onclick = async () => { try { await navigator.clipboard.writeText(b.dataset.copy); b.textContent = 'Copied'; } catch { b.textContent = 'Select and copy'; } });
  $$('[data-all]').forEach(a => a.onchange = () => $$('tbody .pick input', a.closest('form')).forEach(i => i.checked = a.checked));
  $$('[data-enter]').forEach(t => t.onkeydown = e => { if (e.key === 'Enter' && !e.shiftKey && !e.isComposing && t.value.trim()) { e.preventDefault(); t.form.requestSubmit(); } });
  $$('[data-keep]').forEach(t => { const first = t.value; let sent = false; t.form.addEventListener('submit', () => sent = true); addEventListener('beforeunload', e => { if (!sent && t.value !== first) e.preventDefault(); }); });
  const busy = $('[data-busy]');
  if (busy && window.live) {
    window.live.addEventListener(busy.dataset.busy, () => location.reload());
    // the answer may have arrived while the page was loading
    const look = async () => { const t = await (await fetch(location.pathname)).text().catch(() => ''); if (t && !t.includes('data-busy=')) location.reload(); else setTimeout(look, 4000); };
    setTimeout(look, 1200);
  }
  if (location.hash === '#last') $('#last')?.scrollIntoView({ block: 'center' });
  const drop = $('[data-drop]'); if (!drop) return;
  const list = $('#ups'), input = $('input[type=file]', drop), size = +drop.dataset.chunk, most = +drop.dataset.max;
  const post = async (url, body) => { const r = await fetch(url, { method: 'POST', body }); let d = {}; try { d = await r.json(); } catch { } if (!r.ok) throw Object.assign(new Error(d.error || 'The server did not answer.'), { status: r.status, got: d.got }); return d; };
  const send = async (file, name) => {
    const li = document.createElement('li'), n = document.createElement('span'), p = document.createElement('progress'), s = document.createElement('small'); n.textContent = name; p.max = file.size || 1; p.value = 0; s.textContent = 'waiting'; li.append(n, p, s); list.append(li);
    return async () => {
      try {
        if (file.size > most) throw new Error('The file is too large.');
        const f = new FormData(); f.append('dir', drop.dataset.dir); f.append('name', name); f.append('size', file.size);
        const { token } = await post('/app/upload', f); let at = 0, bad = 0;
        do {
          try { const d = await post(`/app/upload/${token}?at=${at}`, file.slice(at, at + size)); at = d.got; bad = 0; } catch (e) { if (e.status === 409 && e.got >= 0) at = e.got; else if (e.status || ++bad > 4) throw e; await new Promise(r => setTimeout(r, 800 * bad)); }
          p.value = at; s.textContent = Math.round(100 * at / (file.size || 1)) + ' %';
        } while (at < file.size);
        s.textContent = 'done'; return true;
      } catch (e) { li.classList.add('bad'); s.textContent = e.message; return false; }
    };
  };
  const all = async items => { const jobs = await Promise.all(items.map(([f, n]) => send(f, n))); let ok = true; for (const j of jobs) ok = await j() && ok; if (ok) location.reload(); };
  input.onchange = () => { if (input.files.length) all([...input.files].map(f => [f, f.name])); input.value = ''; };
  const walk = async (e, pre = '') => { if (e.isFile) return [[await new Promise((a, b) => e.file(a, b)), pre + e.name]]; const r = e.createReader(), out = []; for (;;) { const es = await new Promise((a, b) => r.readEntries(a, b)); if (!es.length) return out; for (const x of es) out.push(...await walk(x, pre + e.name + '/')); } };
  addEventListener('dragover', e => { e.preventDefault(); drop.classList.add('over'); });
  addEventListener('dragleave', e => { if (!e.relatedTarget) drop.classList.remove('over'); });
  addEventListener('drop', async e => { e.preventDefault(); drop.classList.remove('over'); const es = [...e.dataTransfer.items].map(i => i.webkitGetAsEntry?.()).filter(Boolean); const fs = []; for (const x of es) fs.push(...await walk(x)); if (fs.length) all(fs); });
})();
