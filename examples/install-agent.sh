#!/bin/sh
# Install (or update) the LMH MQTT agent as a systemd service.
#
#   sudo LMH_MQTT_HOST=mqtt.example.com LMH_MQTT_PORT=10031 LMH_MQTT_USER=<cpu id> LMH_MQTT_PASS=... [LMH_PORTS=...] [LMH_CAN_LISTEN_ONLY=on|off] ./install-agent.sh [BINARY]
#
# BINARY defaults to lmh-can-linux-arm64 next to this script or in ../dist.
# Broker settings are written to /etc/lmh-can/agent.env; run again without
# LMH_MQTT_HOST to update the binary and keep the existing settings.
#
# LMH_PORTS maps the port labels the backend sends (RS485-1 ... RS485-4) to
# the four channels of the LMH's built-in USB RS485 chip (1a86:55d5 on
# internal USB port 1.3), by their fixed /dev/serial/by-path names: ttyACM
# numbers can change when another USB serial device is present. The default
# below assumes the labels follow the chip's channel order; this is NOT yet
# confirmed against the labels on the case (see README, RS485).
set -eu

here=$(cd "$(dirname "$0")" && pwd)
envfile=/etc/lmh-can/agent.env
unit=/etc/systemd/system/lmh-agent.service

[ "$(id -u)" = 0 ] || { echo "run with sudo" >&2; exit 1; }

bin=${1:-}
if [ -z "$bin" ]; then
	for b in "$here/lmh-can-linux-arm64" "$here/../dist/lmh-can-linux-arm64"; do
		[ -f "$b" ] && bin=$b && break
	done
fi
[ -n "$bin" ] && [ -f "$bin" ] || { echo "binary not found; pass its path" >&2; exit 1; }
[ -f "$here/lmh-agent.service" ] || { echo "lmh-agent.service not found next to this script" >&2; exit 1; }

id -u lmh-can >/dev/null 2>&1 || useradd --system --no-create-home --shell /usr/sbin/nologin lmh-can

install -m 0755 "$bin" /usr/local/bin/lmh-can
install -d -m 0755 /etc/lmh-can

rs485=/dev/serial/by-path/platform-1000480000.usb-usb-0:1.3:1
default_ports="RS485-1=$rs485.0,RS485-2=$rs485.2,RS485-3=$rs485.4,RS485-4=$rs485.6,CAN-1=can1"

if [ -n "${LMH_MQTT_HOST:-}" ]; then
	umask 027
	cat >"$envfile" <<EOF
LMH_MQTT_HOST=$LMH_MQTT_HOST
LMH_MQTT_PORT=${LMH_MQTT_PORT:-1883}
LMH_MQTT_USER=${LMH_MQTT_USER:-}
LMH_MQTT_PASS=${LMH_MQTT_PASS:-}
LMH_TOPIC_PREFIX=${LMH_TOPIC_PREFIX:-lmh}
LMH_HEARTBEAT_S=${LMH_HEARTBEAT_S:-30}
LMH_PORTS=${LMH_PORTS:-$default_ports}
LMH_CAN_LISTEN_ONLY=${LMH_CAN_LISTEN_ONLY:-on}
EOF
	chown root:lmh-can "$envfile"
	chmod 0640 "$envfile"
elif [ ! -f "$envfile" ]; then
	echo "no $envfile yet: set LMH_MQTT_HOST (and LMH_MQTT_USER / LMH_MQTT_PASS)" >&2
	exit 1
fi

install -m 0644 "$here/lmh-agent.service" "$unit"
systemctl daemon-reload
systemctl enable lmh-agent.service
systemctl restart lmh-agent.service

echo "installed $(/usr/local/bin/lmh-can version)"
echo "LMH id: $(awk -F': *' '/^Serial/ {print $2}' /proc/cpuinfo)"
sleep 2
systemctl --no-pager --lines=8 status lmh-agent.service || true
