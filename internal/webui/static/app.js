'use strict';
// All page text is set with textContent: model ids and audit messages come from
// providers and are untrusted.
const $ = (id) => document.getElementById(id);
const real = (kids) => kids.filter((k) => k != null);
const el = (tag, props = {}, ...kids) => {
  const e = Object.assign(document.createElement(tag), props);
  e.append(...real(kids));
  return e;
};
const put = (node, ...kids) => node.replaceChildren(...real(kids));
const table = (heads, body) => el('table', {},
  el('thead', {}, el('tr', {}, ...heads.map((t) => el('th', { textContent: t })))), body);
const badge = (text, cls) => el('span', { className: 'badge ' + cls, textContent: text });
const say = (text) => { $('msg').textContent = text || ''; };

async function api(path, opts = {}) {
  const r = await fetch(path, { credentials: 'same-origin', headers: { 'Content-Type': 'application/json' }, ...opts });
  if (r.status === 401 && path !== '/api/login') { showLogin(); throw new Error('Silakan masuk dengan token MCP'); }
  if (r.status === 204) return null;
  const body = await r.json().catch(() => ({}));
  if (!r.ok) throw new Error(body.error || r.statusText);
  return body;
}

function showLogin() {
  $('tabs').hidden = true;
  for (const s of document.querySelectorAll('main section')) s.hidden = true;
  $('login').hidden = false;
  $('token').focus();
}

let current = 'status';
async function show(tab) {
  current = tab;
  $('login').hidden = true;
  $('tabs').hidden = false;
  for (const b of document.querySelectorAll('#tabs [data-tab]')) b.setAttribute('aria-pressed', String(b.dataset.tab === tab));
  for (const s of document.querySelectorAll('main section')) s.hidden = s.id !== tab;
  say('Memuat…');
  try {
    await ({ status, providers, combos, audit })[tab]();
    if (current === tab) say('');
  } catch (e) { if (current === tab) say(e.message); }
}

async function providers() {
  const { counts: c, cooldowns, history } = await api('/api/providers');
  const unchecked = new Set(c.unchecked || []);
  const rows = Object.keys(c.providers).sort().map((alias) => {
    const [served, working] = c.providers[alias];
    const status = unchecked.has(alias) ? badge('belum dicek', 'warn')
      : working === 0 ? badge('tidak ada yang lolos', 'bad') : badge('ok', 'ok');
    return el('tr', {},
      el('td', {}, el('code', { textContent: alias })),
      el('td', { textContent: (c.names || {})[alias] || '' }),
      el('td', { className: 'num', textContent: served }),
      el('td', { className: 'num', textContent: unchecked.has(alias) ? '?' : working }),
      el('td', { className: 'num', textContent: cooldowns[alias] || '' }),
      el('td', {}, trend(history, alias)),
      el('td', {}, status));
  });
  const checked = c.checked_at ? new Date(c.checked_at).toLocaleString() : 'belum pernah';
  put($('providers'),
    el('p', { className: 'muted', textContent: `Cek terakhir (maintain-combos): ${checked}. ${c.combos} combo dilayani.` }),
    table(['Alias', 'Provider', 'Dilayani', 'Lolos cek', 'Cooldown', 'Tren lolos (24 run)', 'Status'], el('tbody', {}, ...rows)),
    c.connected_without_models?.length
      ? el('p', { className: 'warn', textContent: 'Koneksi aktif tanpa model: ' + c.connected_without_models.join(', ') }) : null);
}

async function status() {
  const h = await api('/api/health');
  const v = h.version;
  const routes = h.routes.map((r) => el('tr', {},
    el('td', {}, el('code', { textContent: r.route })),
    el('td', {}, r.error ? badge('gagal', 'bad') : badge('ok', 'ok')),
    el('td', { className: 'num', textContent: r.ms + ' ms' }),
    el('td', { textContent: r.error || '' })));
  const broken = h.routes.filter((r) => r.error).length;
  const last = h.last_run;
  put($('status'),
    el('h2', { textContent: '9router' }),
    el('p', {}, v ? `Versi ${v.currentVersion}` + (v.hasUpdate ? ` (tersedia ${v.latestVersion})` : '') + ' ' : 'Versi tidak terbaca. ',
      v && v.currentVersion !== h.tested_version ? badge(`dibangun untuk ${h.tested_version}: cek route di bawah`, 'warn') : null,
      ' ', broken ? badge(`${broken} route gagal`, 'bad') : badge('semua route ok', 'ok')),
    el('details', { open: broken > 0 }, el('summary', { textContent: 'Route yang dipakai 9routermcp' }),
      table(['Route', 'Hasil', 'Waktu', 'Error'], el('tbody', {}, ...routes))),
    el('h2', { textContent: 'Perawatan combo (maintain-combos)' }),
    el('p', { textContent: last
      ? `Run terakhir ${new Date(last.finished).toLocaleString()} (${Math.round((new Date(last.finished) - new Date(last.started)) / 1000)} dtk): ${last.tested} model dites, ${(last.failed || []).length} gagal, ${Object.keys(last.changed || {}).length} combo diubah. Run berikutnya ±${new Date(new Date(last.finished).getTime() + 3600e3).toLocaleTimeString()} (timer per jam).` + (last.error ? ` Error: ${last.error}` : '')
      : 'Belum ada run yang tercatat.' }),
    el('div', { id: 'run' }),
    el('h2', { textContent: 'Tes satu model' }),
    testForm());
  poll();
}

let polling = false;
function showRun(r) {
  const box = $('run');
  if (!box) return;
  const start = (dry) => async () => {
    try { await api('/api/run', { method: 'POST', body: JSON.stringify({ dry_run: dry }) }); poll(); } catch (e) { say(e.message); }
  };
  const btns = el('div', { className: 'row' },
    el('button', { type: 'button', textContent: 'Dry run (tes, tanpa mengubah)', disabled: r.running, onclick: start(true) }),
    el('button', { type: 'button', textContent: 'Jalankan sekarang', disabled: r.running || !r.write, onclick: start(false),
      title: r.write ? 'Tes semua model combo lalu terapkan ke 9router' : 'Butuh -allow-write' }));
  if (r.running) {
    put(box, btns, el('p', {}, `${r.dry_run ? 'Dry run' : 'Run'} berjalan: ${r.done}/${r.total} tes `,
      el('progress', { max: Math.max(r.total, 1), value: r.done })));
    return;
  }
  put(box, btns, r.last ? runReport(r.dry_run, r.last) : null);
}

async function poll() {
  if (polling) return;
  polling = true;
  try {
    for (;;) {
      const r = await api('/api/run');
      if (current !== 'status') break;
      showRun(r);
      if (!r.running) break;
      await new Promise((ok) => setTimeout(ok, 1500));
    }
  } catch (e) { say(e.message); } finally { polling = false; }
}

function runReport(dry, rep) {
  const names = Object.keys(rep.changed || {}).sort();
  const diff = (name) => {
    const before = (rep.before || {})[name] || [];
    const after = rep.changed[name];
    const gone = before.filter((m) => !after.includes(m));
    const added = after.filter((m) => !before.includes(m));
    return el('li', {}, el('strong', { textContent: name + (before.length ? '' : ' (baru)') + ': ' }),
      ...gone.map((m) => el('del', { textContent: ' −' + m })),
      ...added.map((m) => el('ins', { textContent: ' +' + m })),
      gone.length || added.length ? null : el('span', { className: 'muted', textContent: ' urutan berubah' }));
  };
  return el('div', {},
    el('p', {}, `${dry ? 'Dry run' : 'Run'} selesai ${new Date(rep.finished).toLocaleTimeString()}: ${rep.tested} tes, ${(rep.failed || []).length} gagal. `,
      rep.error ? badge(rep.error, 'bad') : null),
    names.length ? el('p', { textContent: dry ? 'Yang akan berubah:' : 'Yang berubah:' }) : el('p', { className: 'muted', textContent: 'Tidak ada combo yang berubah.' }),
    names.length ? el('ul', {}, ...names.map(diff)) : null,
    (rep.empty || []).length ? el('p', { className: 'warn', textContent: 'Tidak diubah, tak satu model pun lolos: ' + rep.empty.join(', ') }) : null,
    (rep.failed || []).length ? el('details', {}, el('summary', { textContent: `Model gagal (${rep.failed.length})` }),
      table(['Model', 'Status', 'Error'], el('tbody', {}, ...rep.failed.map((f) => el('tr', {},
        el('td', {}, el('code', { textContent: f.model })), el('td', { textContent: f.status || '' }), el('td', { textContent: f.error })))))) : null);
}

function testForm() {
  const model = el('input', { type: 'text', placeholder: 'mis. gh/gpt-4.1 atau nama combo', ariaLabel: 'Model' });
  const tools = el('input', { type: 'checkbox' });
  const out = el('p', { role: 'status' });
  const run = async (ev) => {
    ev.preventDefault();
    out.textContent = 'Mengetes…';
    try {
      const r = await api('/api/test', { method: 'POST', body: JSON.stringify({ model: model.value.trim(), tools: tools.checked }) });
      out.textContent = (r.error ? `Gagal (${r.status || '-'}, ${r.ms} ms): ${r.error}` : `Menjawab (${r.ms} ms).`) +
        (r.tool_ms ? (r.tool_error ? ` Tool call gagal: ${r.tool_error}` : ` Tool call ok (${r.tool_ms} ms).`) : '');
    } catch (e) { out.textContent = e.message; }
  };
  return el('form', { onsubmit: run }, el('div', { className: 'row' }, model,
    el('label', {}, tools, ' juga tes tool call'), el('button', { type: 'submit', textContent: 'Tes' })),
    el('p', { className: 'muted', textContent: 'Memakai sedikit kuota; tes gagal bisa memicu cooldown 9router.' }), out);
}

// trend: working models of a provider per run (the server sends the last 24), as bars scaled to its maximum.
function trend(history, alias) {
  const pts = history.map((h) => (h.working || {})[alias] || 0);
  const top = Math.max(...pts, 1);
  const bars = '▁▂▃▄▅▆▇█';
  return el('span', { className: 'spark', title: pts.join(' → '),
    textContent: pts.map((n) => (n ? bars[Math.min(7, Math.round((n / top) * 7))] : '·')).join('') });
}

async function combos() {
  const { write, combos: list } = await api('/api/combos');
  put($('combos'),
    el('p', { className: 'muted', textContent: write
      ? 'Urutan, buang, dan kembalikan disimpan ke state; diterapkan ke 9router pada run maintain-combos berikutnya (tiap jam). Model “dipangkas” sedang gagal dan otomatis kembali saat pulih; model yang dibuang tidak akan dikembalikan.'
      : 'Hanya baca: jalankan 9routermcp dengan -allow-write untuk mengubah.' }),
    ...list.map((c) => comboCard(c, write)));
}

function comboCard(c, write) {
  const known = [...c.full, ...c.dropped];
  const full = [...c.full];
  const card = el('div', { className: 'combo' });
  const render = () => {
    const changed = full.join('\n') !== c.full.join('\n');
    const live = new Set(c.current);
    const dropped = known.filter((m) => !full.includes(m));
    const save = el('button', { type: 'button', textContent: 'Simpan', disabled: full.length === 0 });
    save.onclick = async () => {
      save.disabled = true;
      try {
        await api('/api/combos/' + encodeURIComponent(c.name), { method: 'PUT', body: JSON.stringify({ full }) });
        c.full = [...full];
        say(`Combo ${c.name} disimpan; berlaku pada run berikutnya.`);
      } catch (e) { say(e.message); }
      render();
    };
    const move = (i, d) => { [full[i], full[i + d]] = [full[i + d], full[i]]; render(); };
    const btn = (text, label, fn, off) => el('button', { type: 'button', textContent: text, title: label, ariaLabel: label, disabled: !!off, onclick: fn });
    put(card,
      el('h3', {}, el('span', { textContent: c.name }),
        c.context ? el('span', { className: 'muted', textContent: `context ${Math.round(c.context / 1000)}K` }) : null,
        agentToggle(c, write),
        write && changed ? save : null),
      el('ol', {}, ...full.map((m, i) => el('li', {},
        el('code', { textContent: m }),
        live.has(m) ? badge('aktif', 'ok') : badge('dipangkas', 'bad'),
        write ? btn('↑', 'Naikkan ' + m, () => move(i, -1), i === 0) : null,
        write ? btn('↓', 'Turunkan ' + m, () => move(i, 1), i === full.length - 1) : null,
        write ? btn('Buang', 'Buang ' + m, () => { full.splice(i, 1); render(); }) : null))),
      ...(dropped.length ? [
        el('p', { className: 'muted', textContent: 'Dibuang (tidak ditambahkan otomatis):' }),
        el('ul', {}, ...dropped.map((m) => el('li', {},
          el('code', { textContent: m }),
          write ? btn('Kembalikan', 'Kembalikan ' + m, () => { full.push(m); render(); }) : null)))] : []));
  };
  render();
  return card;
}

function agentToggle(c, write) {
  const box = el('input', { type: 'checkbox', checked: c.agent, disabled: !write || c.agent_env });
  box.onchange = async () => {
    try {
      await api('/api/combos/' + encodeURIComponent(c.name) + '/agent', { method: 'PUT', body: JSON.stringify({ agent: box.checked }) });
      c.agent = box.checked;
      say(`Combo ${c.name}: agent ${c.agent ? 'aktif' : 'mati'} mulai run berikutnya.`);
    } catch (e) { box.checked = c.agent; say(e.message); }
  };
  return el('label', { className: 'badge warn', title: c.agent_env ? 'Diatur oleh NINEROUTERMCP_AGENT_COMBOS' : 'Anggota wajib lolos tool call; model kuat dari provider yang belum ada ditambahkan' },
    box, ' agent' + (c.agent_env ? ' (env)' : ''));
}

async function audit() {
  const entries = await api('/api/audit');
  const tools = [...new Set(entries.map((e) => e.tool))].sort();
  const pick = el('select', { ariaLabel: 'Filter tool' }, el('option', { value: '', textContent: 'semua tool' }),
    ...tools.map((t) => el('option', { value: t, textContent: t })));
  const body = el('tbody');
  const fill = () => body.replaceChildren(...entries.filter((e) => !pick.value || e.tool === pick.value).map((e) => el('tr', {},
    el('td', { textContent: new Date(e.time).toLocaleString() }),
    el('td', {}, el('code', { textContent: e.tool })),
    el('td', {}, e.ok ? badge(e.dry_run ? 'dry-run' : 'ok', 'ok') : badge('gagal', 'bad')),
    el('td', { className: 'params', textContent: e.params === undefined ? '' : JSON.stringify(e.params) }),
    el('td', { textContent: e.message || '' }))));
  pick.onchange = fill;
  fill();
  put($('audit'),
    el('p', {}, pick, el('span', { className: 'muted', textContent: ` ${entries.length} entri terbaru` })),
    table(['Waktu', 'Tool', 'Hasil', 'Parameter', 'Pesan'], body));
}

$('login').onsubmit = async (ev) => {
  ev.preventDefault();
  try {
    await api('/api/login', { method: 'POST', body: JSON.stringify({ token: $('token').value }) });
    $('token').value = '';
    show(current);
  } catch (e) { say(e.message); }
};
$('logout').onclick = async () => { await api('/api/logout', { method: 'POST' }).catch(() => {}); showLogin(); };
for (const b of document.querySelectorAll('#tabs [data-tab]')) b.onclick = () => show(b.dataset.tab);
show(current);
