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

let current = 'providers';
async function show(tab) {
  current = tab;
  $('login').hidden = true;
  $('tabs').hidden = false;
  for (const b of document.querySelectorAll('#tabs [data-tab]')) b.setAttribute('aria-pressed', String(b.dataset.tab === tab));
  for (const s of document.querySelectorAll('main section')) s.hidden = s.id !== tab;
  say('Memuat…');
  try {
    await ({ providers, combos, audit })[tab]();
    if (current === tab) say('');
  } catch (e) { if (current === tab) say(e.message); }
}

async function providers() {
  const c = await api('/api/providers');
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
      el('td', {}, status));
  });
  const checked = c.checked_at ? new Date(c.checked_at).toLocaleString() : 'belum pernah';
  put($('providers'),
    el('p', { className: 'muted', textContent: `Cek terakhir (maintain-combos): ${checked}. ${c.combos} combo dilayani.` }),
    table(['Alias', 'Provider', 'Dilayani', 'Lolos cek', 'Status'], el('tbody', {}, ...rows)),
    c.connected_without_models?.length
      ? el('p', { className: 'warn', textContent: 'Koneksi aktif tanpa model: ' + c.connected_without_models.join(', ') }) : null);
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
        c.agent ? badge('agent: wajib tool call', 'warn') : null,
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
