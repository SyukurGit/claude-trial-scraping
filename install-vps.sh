#!/usr/bin/env bash
# Ubuntu/Debian dengan systemd. Salin isi dist/linux-amd64 (atau linux-arm64) lalu jalankan
# sudo bash install-vps.sh [nama-instance] (default claude-radar). Konfigurasi dan state lama dipertahankan.
set -euo pipefail

[[ $EUID -eq 0 ]] || { echo 'Jalankan dengan sudo.' >&2; exit 1; }
name=${1:-claude-radar}
[[ $# -le 1 && $name =~ ^[a-z][a-z0-9-]{0,31}$ ]] || { echo 'Pakai: sudo bash install-vps.sh [nama-instance] (huruf kecil, angka, minus; contoh opus-bot).' >&2; exit 1; }
src=$(cd "$(dirname "$0")" && pwd)
app=/opt/$name
env_file=/etc/$name.env
unit=/etc/systemd/system/$name.service
wrapper=/usr/local/bin/$name
# Jangan menimpa layanan atau perintah lain yang kebetulan bernama sama.
if systemctl cat "$name.service" >/dev/null 2>&1 && ! grep -qsF "ExecStart=$app/$name" "$unit"; then
  echo "Layanan $name.service sudah ada. Pilih nama instance lain." >&2; exit 1
fi
if command -v "$name" >/dev/null && ! grep -qsF "$app/$name" "$wrapper"; then
  echo "Perintah $name sudah ada. Pilih nama instance lain." >&2; exit 1
fi
binary=$src/claude-radar
[[ -f $binary ]] || { echo 'Binary tidak ada. Jalankan start.ps1 -BuildLinux amd64 di PC, lalu salin isi dist/linux-amd64.' >&2; exit 1; }
case "$(uname -m):$(od -An -tu2 -j18 -N2 "$binary" | tr -d ' ')" in
  x86_64:62|aarch64:183) ;;
  *) echo 'Binary tidak sesuai arsitektur VPS.' >&2; exit 1 ;;
esac
if [[ ! -s /etc/ssl/certs/ca-certificates.crt ]]; then
  apt-get update -qq
  apt-get install -y -qq ca-certificates
fi

id radar >/dev/null 2>&1 || useradd --create-home --shell /usr/sbin/nologin radar
install -d -m 755 "$app"
home=$(getent passwd radar | cut -d: -f6)
install -d -m 700 -o radar "$home/ClaudeRadar"
install -m 755 "$binary" "$app/$name.new"
mv -f "$app/$name.new" "$app/$name"

if [[ ! -e $env_file ]]; then
  install -m 600 /dev/null "$env_file"
  echo "# Claude Radar ($name). Setelah mengubah file ini: sudo systemctl restart $name" > "$env_file"
  cat >> "$env_file" <<'EOF'
# Token bot khusus dari @BotFather. Tanpa token, set RADAR_LOG_ONLY_IF_UNSET=1 untuk memantau saja.
RADAR_LOG_ONLY_IF_UNSET=0
RADAR_TG_TOKEN=
# Lewati pairing jika ID chat pribadi sudah diketahui.
RADAR_TG_CHAT_ID=
# Kuota payload Zstd per hari UTC (MiB). 0 = hanya pencarian HTTP Bluesky.
RADAR_JETSTREAM_MIB_DAY=2048
# Feed RSS/Atom tambahan: URL HTTPS dipisah spasi, dalam tanda kutip.
RADAR_FEEDS=
# Google Alerts: hanya satu URL RSS pribadi per baris. Waktu entri bukan waktu posting.
RADAR_THREADS_RSS=
RADAR_THREADS_LINKS_RSS=
RADAR_THREADS_OFFERS_RSS=
RADAR_FB_RSS=
RADAR_FB_GROUPS_RSS=
RADAR_FB_LINKS_RSS=
RADAR_FB_FOCUS_RSS=
RADAR_X_RSS=
RADAR_REDDIT_RSS=
# Google Alerts lintas negara: satu RSS untuk bahasa lokal dan satu untuk tautan referral.
RADAR_LANGUAGE_RSS=
RADAR_DISCOVERY_RSS=
# Pratinjau kanal Telegram publik, bukan chat pribadi. Kosong = nonaktif.
RADAR_TG_CHANNELS="linuxdo_tg nodeseekc xanllu nodeloc_news"
# Opsional: URL ping healthchecks.io supaya lo dikabari kalau radar atau VPS mati.
RADAR_PING_URL=
# Opsional: halaman status read-only (tanpa token, URL, atau isi post) untuk tunnel lokal, contoh 127.0.0.1:8091.
RADAR_STATUS_ADDR=
# Opsional: key Weir Free untuk X (read:x).
# RADAR_WEIR_KEY=
# Opsional: secret webhook Redlisten untuk Reddit. Butuh RADAR_STATUS_ADDR dan tunnel HTTPS ke /redlisten.
# RADAR_REDLISTEN_SECRET=
# Threads: hanya untuk penggunaan yang diizinkan Meta dengan pencarian publik disetujui.
# Tanpa token, jalur Fediverse tetap berjalan. Reddit OAuth hanya untuk akses lama.
# RADAR_THREADS_TOKEN=
# RADAR_REDDIT_ID=
# RADAR_REDDIT_SECRET=
# RADAR_REDDIT_USER=
# RADAR_FB_TOKEN=
# RADAR_FB_PAGES=
EOF
fi

cat > "$unit" <<EOF
[Unit]
Description=Claude Radar ($name): alert guest pass Claude ke Telegram
Wants=network-online.target
After=network-online.target

[Service]
User=radar
WorkingDirectory=$app
EnvironmentFile=$env_file
Environment=HOME=$home GOMEMLIMIT=96MiB
ExecStart=$app/$name
UMask=0077
NoNewPrivileges=yes
PrivateTmp=yes
ProtectSystem=strict
ReadWritePaths=$home/ClaudeRadar
MemoryHigh=144M
MemoryMax=192M
Restart=on-failure
RestartPreventExitStatus=2
RestartSec=30

[Install]
WantedBy=multi-user.target
EOF

# Perintah sekali jalan (--pair, --check) dengan user dan env yang sama dengan layanan.
cat > "$wrapper" <<EOF
#!/bin/sh
exec systemd-run --quiet --pty --wait --collect --uid=radar --working-directory=$app -p EnvironmentFile=$env_file --setenv=HOME=$home --setenv=GOMEMLIMIT=96MiB $app/$name "\$@"
EOF
chmod 755 "$wrapper"

systemctl daemon-reload
if systemctl is-active --quiet "$name"; then
  systemctl restart "$name"
  echo "$name diperbarui dan di-restart."
else
  cat <<EOF
Terpasang sebagai $name. Langkah berikutnya:
  1. sudo nano $env_file          (isi RADAR_TG_TOKEN)
  2. sudo $name --pair     (buka link lalu tekan Start; selesai otomatis)
  3. sudo $name --check    (cek semua sumber tanpa kirim pesan)
  4. sudo systemctl enable --now $name
Log: journalctl -u $name -f
EOF
fi
