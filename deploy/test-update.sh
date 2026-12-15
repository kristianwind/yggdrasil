#!/usr/bin/env bash
# Run in the repo root. No network, root privileges or running services needed.
set -euo pipefail
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
export FIXTURES="$tmp"
export PATH="$tmp:$PATH"

cat > "$tmp/release" <<'STUB'
#!/usr/bin/env bash
echo 'yggdrasil v0.3.41'
STUB
cat > "$tmp/curl" <<'STUB'
#!/usr/bin/env bash
set -eu
url="${!#}"
case "$url" in
  */releases/latest) echo "https://github.com/example/panel/releases/tag/v0.3.41"; exit 0 ;;
  */download/v0.3.41/yggdrasil-linux-amd64) cp "$FIXTURES/release" "$3" ;;
  */download/v0.3.41/checksums.txt)
    if [ "$#" = 2 ]; then cat "$FIXTURES/sums"; else cp "$FIXTURES/sums" "$3"; fi ;;
  *) exit 1 ;;
esac
STUB
cat > "$tmp/systemctl" <<'STUB'
#!/usr/bin/env bash
echo "$*" >> "$FIXTURES/service-calls"
[ "$1" != restart ] || [ ! -e "$FIXTURES/fail-restart" ]
STUB
printf '#!/bin/sh\necho x86_64\n' > "$tmp/uname"
printf '#!/bin/sh\nexit 0\n' > "$tmp/chown"
chmod +x "$tmp"/{systemctl,curl,uname,chown}

# Exercise only the installer binary step, leaving apt, users and units alone.
sed -n '/^# --- Binary /,/^# --- Config /p' install.sh > "$tmp/installer"
test -s "$tmp/installer"
install_release() (
  set -euo pipefail
  log() { :; }
  die() { exit 1; }
  YGG_VERSION="$1"
  YGG_VER="$YGG_VERSION"
  YGG_BINARY_FILE="" YGG_BINARY_URL="" ARCH=amd64 REPO=example/panel BIN_PATH="$tmp/panel"
  source "$tmp/installer"
  [ "$DEPLOY_REF" = v0.3.41 ]
)

# Use the shipped helper with just its two absolute paths redirected.
sed -e 's|^STATE_DIR=.*|STATE_DIR="$FIXTURES"|' -e 's|^BIN=.*|BIN="$FIXTURES/panel"|' \
  deploy/yggdrasil-update.sh > "$tmp/updater"
grep -Fxq 'STATE_DIR="$FIXTURES"' "$tmp/updater"
grep -Fxq 'BIN="$FIXTURES/panel"' "$tmp/updater"
update() {
  echo v0.3.41 > "$tmp/.update-request"
  bash "$tmp/updater"
}

echo previous > "$tmp/panel"
printf '%064d  yggdrasil-linux-amd64\n' 0 > "$tmp/sums"
if install_release latest; then exit 1; fi
if update; then exit 1; fi
grep -qx previous "$tmp/panel"
grep -q '"state":"error"' "$tmp/.update-status"
test ! -e "$tmp/service-calls"

printf '%s  yggdrasil-linux-amd64\n' "$(sha256sum "$tmp/release" | awk '{print $1}')" > "$tmp/sums"
install_release latest
cmp "$tmp/release" "$tmp/panel"
install_release v0.3.41
touch "$tmp/fail-restart"
if update; then exit 1; fi
grep -q '"state":"error"' "$tmp/.update-status"
rm "$tmp/fail-restart"
update
grep -q '"state":"done"' "$tmp/.update-status"
grep -qx 'is-active --quiet yggdrasil' "$tmp/service-calls"
cmp "$tmp/release" "$tmp/panel"
