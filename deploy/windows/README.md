# Deploy 9routermcp di Windows (baremetal)

Padanan `deploy/9routermcp.service` + `9routermcp-combos.timer` untuk Windows:
dua task di Task Scheduler milik user yang menjalankan 9router, tanpa hak admin,
tanpa password tersimpan.

| File | Fungsi |
|------|--------|
| `install.ps1` | pasang, update (jalankan ulang) dan hapus (`-Uninstall`) |
| `run.ps1` | dijalankan task: memuat `9routermcp.env`, menjalankan exe, menulis log; `serve` dijalankan ulang 5 dtk setelah berhenti |
| `envfile.ps1` | pembaca env file: hanya baris `NINEROUTERMCP_*=nilai` |
| `envfile.test.ps1` | self-check pembaca env file (`powershell -NoProfile -File envfile.test.ps1` → `ok`) |

Hasil pemasangan, semuanya di `%LOCALAPPDATA%\9routermcp` (ACL: hanya user ini,
SYSTEM dan Administrators):

```
9routermcp.exe  run.ps1  envfile.ps1
9routermcp.env           token MCP + konfigurasi (dibuat sekali, tidak ditimpa saat update)
logs\serve.{out,err}.log, logs\maintain-combos.{out,err}.log   (+ *.old = run sebelumnya)
state\audit.jsonl, state\combos.json, state\lastcheck.json
```

Task: `9routermcp` (saat user logon, jalan terus) dan `9routermcp-combos`
(`maintain-combos` tiap jam, batas 10 menit). Keduanya hanya jalan selama user
login, sama seperti 9router di desktop.

## Prasyarat

- Windows 10/11, Windows PowerShell 5.1 (bawaan).
- 9router sudah jalan sebagai **user yang sama** dan menjawab di `http://127.0.0.1:20128`.
- `%USERPROFILE%\.9router\machine-id` dan `auth\cli-secret` ada (sumber token CLI
  9router); bila tidak, lihat *Masalah umum*.

## 1. Build exe

Di Linux/mac (repo ini):

```sh
make dist          # dist/9routermcp-windows-amd64.exe (juga platform lain)
```

Salin folder `deploy\windows\` dan exe itu ke mesin Windows.

## 2. Pasang

Di PowerShell **biasa** (bukan "Run as administrator"), sebagai user pemilik 9router:

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File deploy\windows\install.ps1 -Exe C:\path\9routermcp-windows-amd64.exe
```

`-ExecutionPolicy Bypass` hanya berlaku untuk proses itu (script tidak ditandatangani).
Tanpa `-Exe`, script mengambil `dist\9routermcp-windows-amd64.exe` dari repo.

Install membuat token acak (24 byte) di `9routermcp.env`, mendaftarkan kedua task,
menyalakan `9routermcp`, lalu menunggu `GET /healthz` menjawab. Gagal → lihat
`%LOCALAPPDATA%\9routermcp\logs\serve.err.log`.

Default (dari binary): listen `127.0.0.1:8092`, **baca saja**. Env file hanya berisi
token dan lokasi audit/state; sisanya baris komentar.

## 3. Konfigurasi

```powershell
notepad $env:LOCALAPPDATA\9routermcp\9routermcp.env
Stop-ScheduledTask 9routermcp; Start-ScheduledTask 9routermcp   # restart
```

`Stop-ScheduledTask` saja **tidak** mematikan server (hanya wrapper-nya); `Start`
berikutnya yang mengakhiri exe lama. Untuk benar-benar mematikan:
`Stop-ScheduledTask 9routermcp; Get-Process 9routermcp | Stop-Process`.

Variabel sama dengan versi Linux (`9routermcp help`). Yang sering diubah:

- `NINEROUTERMCP_ALLOW_WRITE=true`: AI boleh mengubah combo, model, routing.
- `NINEROUTERMCP_AGENT_COMBOS=Agent,ds-harness`: combo untuk agent (lihat README utama).
- `NINEROUTERMCP_ROUTER_API_KEY=...`: bila 9router mewajibkan API key di `/v1`.
- `NINEROUTERMCP_ALLOW_UPDATE` biarkan `false`: updater bawaan 9router memakai
  `npm i -g` + relaunch, belum diuji di Windows.

Baris selain `NINEROUTERMCP_NAMA=nilai` (atau komentar `#`) membuat task gagal start:
env file tidak bisa dipakai untuk mengubah `PATH` atau variabel lain.

## 4. Daftarkan klien

Token: `Select-String '^NINEROUTERMCP_TOKEN=' $env:LOCALAPPDATA\9routermcp\9routermcp.env`

Claude Code (di mesin yang sama):

```powershell
claude mcp add --transport http 9router http://127.0.0.1:8092/mcp --header "Authorization: Bearer <token>"
```

ZeroClaw/agent di **Docker Desktop**: url `http://host.docker.internal:8092/mcp`,
nama server tetap `ninerouter` (harus diawali huruf; lihat README utama). Docker
Desktop meneruskan `host.docker.internal` ke host, jadi `127.0.0.1:8092` biasanya
cukup. Bila tidak terjangkau, ganti `NINEROUTERMCP_ADDR` ke alamat adapter
`vEthernet (WSL)` lalu buka firewall **hanya** untuk subnet itu:

```powershell
# sebagai admin; ganti 172.x.x.0/20 dengan subnet vEthernet (WSL) Anda
New-NetFirewallRule -DisplayName 9routermcp -Direction Inbound -Protocol TCP -LocalPort 8092 -RemoteAddress 172.x.x.0/20 -Action Allow
```

Jangan listen di `0.0.0.0` tanpa TLS (`NINEROUTERMCP_TLS_CERT`/`_KEY`): token
dikirim sebagai header biasa.

## 5. Cek

```powershell
Get-ScheduledTask 9routermcp* | Get-ScheduledTaskInfo      # LastTaskResult, NextRunTime
Invoke-WebRequest -UseBasicParsing http://127.0.0.1:8092/healthz
Get-Content -Tail 30 $env:LOCALAPPDATA\9routermcp\logs\serve.err.log
Start-ScheduledTask 9routermcp-combos                        # paksa satu run maintain-combos
```

Log slog ada di `*.err.log`; `*.out.log` biasanya kosong.

## Update

Jalankan `install.ps1` lagi dengan `-Exe` baru (env file dan `state\` tetap).

## Hapus

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File deploy\windows\install.ps1 -Uninstall
Remove-Item -Recurse $env:LOCALAPPDATA\9routermcp   # opsional: token, log, state
```

Setelah folder dihapus, hapus juga entri MCP di klien (token lama tidak berlaku lagi).

## Masalah umum

- **`read 9router machine-id: ... cannot find the file`**: data 9router tidak di
  `%USERPROFILE%\.9router`. Cari foldernya (berisi `db\`, `auth\`) dan isi
  `NINEROUTERMCP_DATA_DIR`. Bila tidak ada `machine-id`, 9router versi itu menurunkan
  token dengan cara lain: isi `NINEROUTERMCP_ROUTER_TOKEN` dengan nilai header
  `x-9r-cli-token` yang dikirim CLI 9router.
- **`Register-ScheduledTask : Access is denied`**: kebijakan perusahaan melarang user
  biasa membuat task logon. Jalankan install sekali sebagai admin; task tetap jalan
  sebagai user Anda.
- **Port 8092 dipakai**: ganti `NINEROUTERMCP_ADDR`, lalu restart task.
- **9routermcp tidak jalan setelah login**: task hanya jalan saat user ini logon
  (`LogonType Interactive`). Untuk jalan tanpa login, 9router juga perlu jadi service;
  belum disediakan.

## Keamanan

Folder hanya terbaca user ini/SYSTEM/Administrators, task tanpa admin dan tanpa
password, listen hanya loopback. Risiko yang tersisa: siapa pun yang berjalan sebagai
user ini bisa membaca token (sama seperti `~/.9router` di Linux).
