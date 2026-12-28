#!/usr/bin/env bash
# Memasang pemindai grup Facebook di VPS amd64 yang sudah memakai install-vps.sh:
# sudo bash install-facebook.sh [nama-instance] (default claude-radar).
# Chrome hanya hidup selama satu pemindaian, dalam unit terpisah yang dibatasi.
set -euo pipefail

[[ $EUID -eq 0 ]] || { echo 'Jalankan dengan sudo.' >&2; exit 1; }
name=${1:-claude-radar}
[[ $# -le 1 && $name =~ ^[a-z][a-z0-9-]{0,27}$ ]] || { echo 'Pakai: sudo bash install-facebook.sh [nama-instance].' >&2; exit 1; }
app=/opt/$name/$name
[[ -x $app ]] || { echo "Pasang $name dulu dengan install-vps.sh." >&2; exit 1; }

# Jangan me-restart layanan lain di VPS yang sama.
export DEBIAN_FRONTEND=noninteractive NEEDRESTART_SUSPEND=1
apt-get update -qq
if ! command -v google-chrome-stable >/dev/null; then
  deb=$(mktemp --suffix=.deb)
  trap 'rm -f "$deb"' EXIT
  curl -fsSL -o "$deb" https://dl.google.com/linux/direct/google-chrome-stable_current_amd64.deb
  chmod 644 "$deb"
  apt-get install -y -qq --no-install-recommends --no-upgrade "$deb"
fi
apt-get install -y -qq --no-install-recommends --no-upgrade nodejs xvfb xauth
[[ $(node -p 'typeof WebSocket') == function ]] || { echo 'Butuh Node.js 22 atau lebih baru.' >&2; exit 1; }

user=$name-fb
id "$user" >/dev/null 2>&1 || useradd --system --home-dir "/var/lib/$user" --shell /usr/sbin/nologin "$user"

cat > "/etc/systemd/system/$user.socket" <<EOF
[Unit]
Description=Permintaan pemindaian grup Facebook ($name)

[Socket]
ListenStream=/run/$user.sock
SocketUser=radar
SocketMode=0600
Accept=yes
MaxConnections=1

[Install]
WantedBy=sockets.target
EOF

cat > "/etc/systemd/system/$user@.service" <<EOF
[Unit]
Description=Pemindaian grup Facebook ($name)
CollectMode=inactive-or-failed

[Service]
User=$user
StateDirectory=$user
StateDirectoryMode=0700
Environment=HOME=/var/lib/$user
ExecStart=/usr/bin/xvfb-run -a -s "-screen 0 1280x900x24 -nolisten tcp" $app --fbscan
StandardInput=socket
StandardOutput=socket
StandardError=journal
RuntimeMaxSec=140
UMask=0077
NoNewPrivileges=yes
PrivateTmp=yes
ProtectHome=yes
ProtectSystem=strict
# Layanan lain didahulukan; kalau RAM lewat batas, hanya pemindaian ini yang mati.
MemoryMax=900M
MemorySwapMax=400M
TasksMax=400
CPUWeight=1
IOWeight=1
EOF

systemctl daemon-reload
systemctl enable --now "$user.socket"
echo "Terpasang. Isi RADAR_FB_SOCKET=/run/$user.sock dan RADAR_FB_GROUPS di /etc/$name.env setelah profil Chrome di /var/lib/$user/chrome login Facebook, lalu restart $name."
