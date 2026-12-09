# 9routermcp

MCP server berbasis Go untuk memeriksa dan mengelola **9router** (AI proxy lokal,
dashboard di `http://127.0.0.1:20128`) dari AI agent (Claude Code, ZeroClaw, dll.):
cek versi & update, daftar provider dan modelnya, model mana yang aktif dalam satu
panggilan, membuat/mengubah combo, dan pengaturan routing.

```
AI agent ──MCP/HTTP + Bearer──► 9routermcp ──x-9r-cli-token──► 9router /api/*
```

Kerangka meniru `osmcp`/`wazuhmcp`: satu `tools_<domain>.go` per domain, anotasi
`readOnly/changing`, tool pengubah **tidak terdaftar** sampai flag-nya dinyalakan,
`dry_run` + audit JSON-lines, activity log tanpa isi, config flag > env.

## Tool

| Tool | Aktif bila | Fungsi |
|---|---|---|
| `overview` | selalu | versi & update tersedia, kesehatan koneksi, jumlah model aktif & combo, model cooldown |
| `active_models` | selalu | semua model yang dilayani 9router sekarang, dikelompokkan per provider, + combo + cooldown |
| `model_counts` | selalu | per provider: `[jumlah dilayani, jumlah lolos cek terakhir]` + nama provider + waktu cek; ±0,7 KB vs ±8,5 KB `active_models`, untuk pertanyaan "berapa model valid" |
| `provider_list` | selalu | koneksi provider: aktif, prioritas, status tes, error terakhir (tanpa kredensial) |
| `provider_models` | selalu | model yang ditawarkan satu koneksi (live dari provider) |
| `provider_test` | selalu | tes satu koneksi atau grup (`all/oauth/free/apikey/compatible/provider`) |
| `model_search` | selalu | cari id model di katalog 9router untuk combo; `served` = bisa dipakai sekarang |
| `model_test` | selalu | kirim request kecil sungguhan ke model/combo (memakai sedikit kuota) |
| `model_check` | selalu | tes banyak model sekaligus (semua model aktif, per provider/query, isi combo, atau daftar) → `working` per provider + `failed` beserta alasannya; ±1 menit untuk ~220 model, 4 tes paralel per provider. `tools: true` = juga wajib tool call sungguhan (pilih model untuk agent) |
| `combo_list`, `routing_settings` | selalu | combo + strategi; strategi default & sticky limit |
| `usage_stats` | selalu | statistik pemakaian per periode |
| `combo_upsert`, `combo_delete` | `-allow-write` | buat/ubah/rename combo + strategi (`fallback/round-robin/smart/fusion`) + model juri fusion (`judge_model`); memperingatkan model yang tidak dilayani; combo baru dan nama baru (rename) diberi prefix `valid-` kecuali `keep_name:true`; rename ikut memindahkan state combo |
| `model_toggle` | `-allow-write` | disable/enable model |
| `provider_update` | `-allow-write` | aktif/nonaktifkan koneksi, prioritas, default model |
| `cooldown_clear` | `-allow-write` | lepas cooldown model |
| `routing_update` | `-allow-write` | strategi combo default, sticky round-robin limit |
| `update_9router` | `-allow-update` | update 9router ke versi terbaru (9router restart sebentar) |

## Web UI

`-ui-addr 127.0.0.1:8094` (atau `NINEROUTERMCP_UI_ADDR`) membuka halaman kelola untuk
yang hanya diketahui 9routermcp; sisanya tetap di dashboard 9router:

- **Status**: versi 9router vs versi acuan (0.5.119), cek semua route `/api/*` yang dipakai
  (status, latensi, token ditolak), run terakhir (`lastrun.json`). **Dry run** (tes semua model
  combo, tampilkan diff, tidak menulis apa pun) dan **Jalankan sekarang** (`-allow-write`), dengan
  progres; ditolak selama timer sedang jalan. **Tes satu model** (ping + opsional tool call).
- **Provider**: model dilayani vs lolos cek terakhir, cooldown per provider, tren lolos 24 run
  terakhir (`history.json`, disimpan 168 run), provider yang belum dicek.
- **Combo**: isi `combos.json` per combo: urutan lengkap, model aktif/dipangkas, model yang
  dibuang, context combo. Dengan `-allow-write`: ubah urutan, buang, kembalikan, tandai combo
  sebagai **agent** (sama seperti `-agent-combos`; yang dari env tak bisa dimatikan di UI).
  Disimpan ke state dan diterapkan oleh run `maintain-combos` berikutnya; edit ditolak (409)
  selama run berjalan (flock bersama, Unix saja).
- **Audit**: 500 entri `audit.jsonl` terbaru, filter per tool.

Keamanan: hanya alamat loopback (alamat lain ditolak saat start; dari mesin lain pakai
`ssh -L`), login dengan token MCP → cookie HMAC `HttpOnly; SameSite=Strict` 12 jam,
cek `Host` (DNS rebinding) dan `Origin` di setiap perubahan, CSP tanpa inline script,
tidak ada kredensial di halaman. Belum didukung di kontainer (loopback kontainer tak
terjangkau dari host).

## Keamanan

- **Auth ke 9router**: token CLI 9router (`x-9r-cli-token`) diturunkan dari
  `~/.9router/machine-id` + `~/.9router/auth/cli-secret`, persis cara CLI 9router.
  Karena itu 9routermcp harus jalan sebagai user yang sama dengan 9router. Bila
  tidak bisa (mis. di kontainer), isi `NINEROUTERMCP_ROUTER_TOKEN`.
  Bila 9router mewajibkan API key di `/v1` (token CLI ditolak 401 saat uji tool call),
  isi `NINEROUTERMCP_ROUTER_API_KEY`; key itu hanya dikirim ke `/v1/*`.
- **Tidak ada kredensial yang keluar**: data provider dan settings di-decode ke
  struct yang tidak punya field API key/token/cookie/password, jadi tidak mungkin
  bocor ke AI. `routing_update` hanya bisa menulis field routing.
- Sengaja **tidak ada** tool untuk menambah provider/API key, membuat API key
  9router, password, tunnel, atau hapus koneksi: kredensial tidak boleh lewat chat AI.
  Lakukan itu di dashboard 9router.
- Token MCP wajib (Bearer); dibuat acak bila kosong. Pakai TLS atau VPN bila listen
  di luar loopback/bridge Docker.

## Jalankan

```sh
make build
./9routermcp serve                                   # baca saja, 127.0.0.1:8092
./9routermcp serve -allow-write -allow-update        # boleh mengubah
export NINEROUTERMCP_TOKEN=<token dari banner>
scripts/mcpcall.py overview
scripts/mcpcall.py active_models '{"provider":"cc"}'
```

Sebagai service: ikuti komentar di `deploy/9routermcp.service`
(`deploy/9routermcp.env.example` → `~/.config/9routermcp/9routermcp.env`, chmod 600).

Windows (baremetal, Task Scheduler tanpa admin): lihat `deploy/windows/README.md`.

Bila 9router sendiri jalan di Docker: lihat `deploy/docker/Dockerfile` (kontainer di
jaringan 9router, data 9router di-mount read-only, uid pemilik data).

### Claude Code

```sh
claude mcp add --transport http 9router http://127.0.0.1:8092/mcp \
  --header "Authorization: Bearer $NINEROUTERMCP_TOKEN"
```

### ZeroClaw (Docker)

`NINEROUTERMCP_ADDR=172.17.0.1:8092`, lalu (format sama dengan entri `wazuh`/`host`):

```toml
[[mcp.servers]]
name = "ninerouter"   # bukan "9router": lihat catatan di bawah
transport = "http"
url = "http://172.17.0.1:8092/mcp"
tool_timeout_secs = 120

[mcp.servers.headers]
Authorization = "Bearer <NINEROUTERMCP_TOKEN>"
```

dan tambahkan `"ninerouter"` ke `servers` di `[mcp_bundles.<nama>]` yang dipakai.

Nama server **harus diawali huruf**. ZeroClaw menamai tool `<server>__<tool>`, dan
jalur gaya Gemini di 9router (Antigravity, Gemini) mengganti nama yang diawali angka
menjadi `_9router__…` tanpa mengembalikannya, sehingga ZeroClaw menolak panggilan itu.
Gejalanya: agent bilang tool 9router "tidak tersedia".

Model agent ZeroClaw sebaiknya combo **fallback** berisi model kuat yang bisa
tool-call (mis. `Agent`), bukan `Valid-All` round-robin: tiap langkah agent loop
bisa jatuh ke model kecil/khusus (copilot-search) yang tidak memanggil tool.

## Catatan

- Nama provider di `model_counts` diambil dari katalog `/api/models` dan `/api/provider-nodes`;
  alias bawaan yang modelnya live-fetch (ag, gc, gh, oc, qd, mmf) ada di `knownAliases`
  (tools_models.go). Alias baru dari versi 9router berikutnya tampil tanpa nama.
- Semua tool menerima argumen tambahan (mis. `reason` dari Gemini) dan mengabaikannya.

- Dibangun terhadap API 9router **0.5.119** (route `/api/*` dashboard). Route
  internal ini bisa berubah antar versi; jalankan `scripts/mcpcall.py overview`
  setelah update 9router.
- `update_9router` memakai updater bawaan 9router (`POST /api/version/update`);
  9router mati lalu hidup lagi, request yang sedang jalan gagal.
- Token CLI diturunkan sekali saat start; restart 9routermcp bila `cli-secret` 9router berubah.

## Perawatan combo berkala

`deploy/9routermcp-combos.{service,timer}` (sebelah `9routermcp.service`, env file
yang sama) menjalankan `9routermcp maintain-combos` tiap jam: semua model di semua
combo dites, combo hanya berisi model yang menjawab, dan model yang pulih (kuota
reset) dimasukkan kembali. Daftar lengkap per combo disimpan di
`~/.local/state/9routermcp/combos.json`; tambah/buang model lewat dashboard atau
`combo_upsert` ikut tercatat. Combo yang tidak punya satu pun model valid dibiarkan.

Combo bernama `Valid-*` **dibuat ulang otomatis** dari semua model yang dilayani:
`Valid-All` = semua model yang lolos, `Valid-<alias provider>` per provider (dibuat
begitu provider punya ≥2 model lolos, lalu tetap dirawat walau tinggal 1), dan
`Valid-Uncensored` = model lolos yang id-nya memuat `uncensored`/`abliterated`
(dibuat walau baru 1 model). Combo yang semua modelnya gagal dibiarkan. Provider baru otomatis dapat combo sendiri
paling lambat 1 jam kemudian. Jangan menamai combo buatan sendiri `Valid-…`: isinya
akan ditimpa. Satu kali jalan menguji semua model (±340, ±1 menit).
Perubahan tercatat di audit log; hasil: `journalctl --user -u 9routermcp-combos`.

### Combo agent (`NINEROUTERMCP_AGENT_COMBOS`, mis. `Agent,ds-harness`)

Untuk combo yang dipakai agent, tiap anggota juga harus lolos **uji tool call**
(model diminta membaca file lewat tool `read_file`); yang menjawab teks saja
dikeluarkan sementara. Selain itu, model **kuat** dari provider yang belum ada di
combo itu ditambahkan otomatis di ujung daftar (urutan fallback yang ada tetap) bila
lolos uji tool. "Kuat" ditebak dari nama: bukan mini/nano/lite/small/search/…, dan
bila ukuran tertulis di nama minimal 70B. Model yang dibuang user dari combo
(dashboard/`combo_upsert`) dicatat di `dropped` dan tidak ditambahkan lagi.

Untuk membuang permanen model yang **sedang gagal** (tidak terlihat di combo),
hapus dari `full` di file state itu.

## 9router sebagai service (tanpa login desktop)

`deploy/9router/` berisi unit systemd `--user` untuk 9router itu sendiri:

- `9router.service`: menjalankan shim pnpm `~/.local/share/pnpm/bin/9router`, jadi
  selalu versi terpasang terbaru; jalan saat boot (butuh `loginctl enable-linger`).
- `9router-update.timer` → `9router-update.service` → `9router-update.sh`
  (dipasang sebagai `~/.local/bin/9router-update`): 3 menit setelah boot lalu tiap
  6 jam, `pnpm add -g 9router@latest`, restart, dan **baru setelah versi baru
  menjawab** menjalankan `pnpm store prune` untuk menghapus versi lama. Bila versi
  baru tidak hidup, kembali ke versi sebelumnya.

Jangan pakai tombol Update di dashboard 9router atau `update_9router`
(`-allow-update`): updater bawaan memakai `npm i -g` dan menyalakan ulang 9router
di luar service. Update manual: `systemctl --user start 9router-update`.
Path node di unit dipin ke versi nvm; sunting setelah ganti versi node default.
