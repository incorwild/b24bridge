#!/bin/sh
# Runs b24bridge on this Mac all the time, as a launchd agent of your user: it
# starts at login, restarts after a crash and listens on the Tailscale address
# only, so other machines on your tailnet (and nothing else) can reach it.
#
#   deploy/macos/install.sh --portal https://example.bitrix24.ru
#   deploy/macos/install.sh --portal … --print      # show the agent, change nothing
#   deploy/macos/install.sh --uninstall
#
# Needs: the b24bridge binary (go install ./cmd/b24bridge), the API token in
# ~/.config/b24bridge/token and a browser Cookie header in DATA/cookies.txt.
set -eu

LABEL="com.b24bridge"
PORT=3077
PORTAL="${B24_PORTAL:-}"
DATA="$HOME/b24bridge-data"
BIN=""
LISTEN=""
HOSTS=""
PRINT=0
UNINSTALL=0
URLHOST=""

die() { echo "install.sh: $*" >&2; exit 1; }

while [ $# -gt 0 ]; do
	case "$1" in
	--portal) PORTAL="${2:?--portal needs a value}"; shift 2 ;;
	--data) DATA="${2:?--data needs a value}"; shift 2 ;;
	--bin) BIN="${2:?--bin needs a value}"; shift 2 ;;
	--listen) LISTEN="${2:?--listen needs a value}"; shift 2 ;;
	--hosts) HOSTS="${2:?--hosts needs a value}"; shift 2 ;;
	--port) PORT="${2:?--port needs a value}"; shift 2 ;;
	--print) PRINT=1; shift ;;
	--uninstall) UNINSTALL=1; shift ;;
	-h | --help) sed -n '2,12p' "$0"; exit 0 ;;
	*) die "unknown option $1" ;;
	esac
done

PLIST="$HOME/Library/LaunchAgents/$LABEL.plist"
DOMAIN="gui/$(id -u)"

if [ "$UNINSTALL" = 1 ]; then
	launchctl bootout "$DOMAIN/$LABEL" 2>/dev/null || true
	rm -f "$PLIST"
	echo "Removed $LABEL. $DATA (cookies, inbox) is left in place."
	exit 0
fi

[ -n "$PORTAL" ] || die "give the portal: --portal https://example.bitrix24.ru"
case "$PORTAL" in http://* | https://*) ;; *) die "--portal must start with https://" ;; esac

if [ -z "$BIN" ]; then
	BIN="$(command -v b24bridge || true)"
	[ -n "$BIN" ] || BIN="$HOME/go/bin/b24bridge"
fi
[ -x "$BIN" ] || die "no b24bridge binary at $BIN (cd the repo and run: go install ./cmd/b24bridge)"

TS="$(command -v tailscale || true)"
[ -n "$TS" ] || [ ! -x /Applications/Tailscale.app/Contents/MacOS/Tailscale ] || TS=/Applications/Tailscale.app/Contents/MacOS/Tailscale
if [ -z "$LISTEN" ] || [ -z "$HOSTS" ]; then
	[ -n "$TS" ] || die "tailscale not found: install it, or pass --listen and --hosts"
	IP="$("$TS" ip -4 | head -n 1)"
	[ -n "$IP" ] || die "this Mac has no Tailscale address: log in to Tailscale first"
	NAME="$("$TS" status --json | sed -n 's/.*"DNSName": *"\([^"]*\)\.".*/\1/p' | head -n 1)"
	SHORT="${NAME%%.*}"
	URLHOST="${NAME:-$IP}"
	[ -n "$LISTEN" ] || LISTEN="$IP:$PORT"
	if [ -z "$HOSTS" ]; then
		HOSTS="$IP"
		[ -z "$NAME" ] || HOSTS="$HOSTS,$NAME,$SHORT"
	fi
fi
case "$LISTEN" in 0.0.0.0:* | :*) die "refusing to listen on every interface ($LISTEN)" ;; esac

TOKEN_FILE="$HOME/.config/b24bridge/token"
if [ "$PRINT" = 0 ]; then
	[ -s "$TOKEN_FILE" ] || die "no API token: mkdir -p ~/.config/b24bridge && openssl rand -hex 24 > $TOKEN_FILE && chmod 600 $TOKEN_FILE"
	[ -s "$DATA/cookies.txt" ] || die "no cookies: put the browser Cookie header into $DATA/cookies.txt (chmod 600)"
	mkdir -p "$DATA" "$HOME/Library/LaunchAgents"
	chmod 700 "$DATA"
fi

esc() { printf '%s' "$1" | sed -e 's/&/\&amp;/g' -e 's/</\&lt;/g' -e 's/>/\&gt;/g'; }

plist() {
	cat <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key><string>$LABEL</string>
	<key>ProgramArguments</key>
	<array><string>$(esc "$BIN")</string></array>
	<key>WorkingDirectory</key><string>$(esc "$DATA")</string>
	<key>EnvironmentVariables</key>
	<dict>
		<key>B24_PORTAL</key><string>$(esc "$PORTAL")</string>
		<key>B24_COOKIE_FILE</key><string>$(esc "$DATA")/cookies.txt</string>
		<key>INBOX_DB</key><string>$(esc "$DATA")/inbox.db</string>
		<key>LISTEN_ADDR</key><string>$(esc "$LISTEN")</string>
		<key>API_ALLOWED_HOSTS</key><string>$(esc "$HOSTS")</string>
	</dict>
	<key>RunAtLoad</key><true/>
	<key>KeepAlive</key><true/>
	<key>ThrottleInterval</key><integer>10</integer>
	<key>StandardOutPath</key><string>$(esc "$DATA")/bridge.log</string>
	<key>StandardErrorPath</key><string>$(esc "$DATA")/bridge.log</string>
</dict>
</plist>
PLIST
}

if [ "$PRINT" = 1 ]; then
	plist
	exit 0
fi

plist >"$PLIST"
chmod 600 "$PLIST"
plutil -lint "$PLIST" >/dev/null || die "the generated $PLIST is not valid"
launchctl bootout "$DOMAIN/$LABEL" 2>/dev/null || true
launchctl bootstrap "$DOMAIN" "$PLIST"
launchctl kickstart -k "$DOMAIN/$LABEL"
echo "Started $LABEL: listening on $LISTEN, allowed hosts: $HOSTS"
echo "Log: $DATA/bridge.log"
URLHOST="${URLHOST:-${HOSTS%%,*}}"
echo "On the machine that uses it, put the address in ~/.config/b24bridge/url: http://$URLHOST:$PORT"
