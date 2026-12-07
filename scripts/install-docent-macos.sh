#!/usr/bin/env bash
# Install docentd on macOS (binary, launchd, Hammerspoon launcher, Cursor hooks
# when Cursor is installed). The local window manager is a separate project --
# install it from https://github.com/KurtPreston/wsm (default port 39788).
set -euo pipefail

if [ "$(uname -s)" != "Darwin" ]; then
  echo "install-docent-macos.sh must be run on macOS (detected: $(uname -s))." >&2
  echo "On Linux use: scripts/install-docent-linux.sh" >&2
  echo "On Windows use: scripts/install-docent-windows.ps1" >&2
  exit 1
fi

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
BIN_DIR="${DOCENT_BIN_DIR:-$HOME/.local/bin}"
LAUNCH_AGENTS="$HOME/Library/LaunchAgents"
LAUNCH_DAEMONS="/Library/LaunchDaemons"
LOG_DIR="$HOME/Library/Logs"
# launchd starts services with a minimal PATH; Homebrew and ~/.local/bin are not included.
DOCENT_SERVICE_PATH="$HOME/.local/bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
CONFIG_DIR="${DOCENT_CONFIG_DIR:-$HOME/.config/docent}"
CONFIG_PATH="$CONFIG_DIR/docentd.yaml"
# Installer-owned record of the last remote install (real endpoint + tunnel
# choice), so a re-run can reuse it. The runtime .env keeps DOCENT_URL pointed at
# the tunnel loopback, so the real host can't be recovered from it.
REMOTE_STATE="$CONFIG_DIR/remote.conf"
LEGACY_CONFIG_DIR="$ROOT/userdata"
WEB_ROOT="$ROOT/apps/docentd/web"
DOCENT_PORT=39787
WSM_PORT=39788

INSTALL_HOOKS=auto
INSTALL_HAMMERSPOON=1
INSTALL_LAUNCHD=1
LAUNCH_DAEMON=auto  # auto | 1 (--launch-daemon: /Library/LaunchDaemons) | 0 (LaunchAgent)
INSTALL_EXTENSION="${INSTALL_EXTENSION:-ask}"
SKIP_BUILD=0
FROM_SOURCE=0
RELEASE_TAG="${DOCENT_VERSION:-}"
DRY_RUN=0
DOCENTD_MODE=""  # local | remote (resolved after arg parse)
DOCENTD_URL="${DOCENTD_URL:-}"
DOCENTD_TOKEN="${DOCENTD_TOKEN:-${DOCENT_TOKEN:-}}"
USE_TUNNEL=auto  # auto (default: forward a remote docentd via docent-tunnel) | 0 (--no-tunnel)
SSH_HOST="${DOCENT_TUNNEL_HOST:-}"
SSH_IDENTITY="${DOCENT_TUNNEL_IDENTITY:-}"
NODE="${DOCENT_NODE:-node}"
NPM="${DOCENT_NPM:-npm}"

# Populated by read_saved_remote_state from $REMOTE_STATE (last remote install).
SAVED_URL=""
SAVED_TOKEN=""
SAVED_USE_TUNNEL=""
SAVED_SSH_HOST=""
SAVED_SSH_IDENTITY=""

. "$ROOT/scripts/lib/macos-usage.sh"

log() { printf '==> %s\n' "$*"; }
run() {
  if [ "$DRY_RUN" -eq 1 ]; then
    printf '[dry-run]'; printf ' %q' "$@"; printf '\n'
  else
    "$@"
  fi
}

while [ $# -gt 0 ]; do
  case "$1" in
    --hooks) INSTALL_HOOKS=1 ;;
    --no-hooks) INSTALL_HOOKS=0 ;;
    --extension) INSTALL_EXTENSION=yes ;;
    --no-extension) INSTALL_EXTENSION=no ;;
    --no-hammerspoon) INSTALL_HAMMERSPOON=0 ;;
    --no-launchd) INSTALL_LAUNCHD=0 ;;
    --launch-daemon) LAUNCH_DAEMON=1 ;;
    --no-build) SKIP_BUILD=1 ;;
    --from-source) FROM_SOURCE=1 ;;
    --version) shift; RELEASE_TAG="${1:?--version requires a tag}" ;;
    --bin-dir) shift; BIN_DIR="${1:?--bin-dir requires a path}" ;;
    --ssh-host) shift; SSH_HOST="${1:?--ssh-host requires a host}" ;;
    --ssh-identity) shift; SSH_IDENTITY="${1:?--ssh-identity requires a path}" ;;
    --no-tunnel) USE_TUNNEL=0 ;;
    --dry-run) DRY_RUN=1 ;;
    -h|--help) usage; exit 0 ;;
    *) echo "unknown option: $1" >&2; usage >&2; exit 2 ;;
  esac
  shift
done

if [ "$FROM_SOURCE" -eq 1 ] && [ "$SKIP_BUILD" -eq 0 ]; then
  command -v go >/dev/null 2>&1 || { echo "go is required on PATH for --from-source" >&2; exit 1; }
fi

# shellcheck source=lib/release.sh
. "$ROOT/scripts/lib/release.sh"
. "$ROOT/scripts/lib/macos-binaries.sh"

cursor_installed() {
  for candidate in /Applications/Cursor.app "$HOME/Applications/Cursor.app"; do
    [ -d "$candidate" ] && return 0
  done
  return 1
}

resolve_install_hooks() {
  case "$INSTALL_HOOKS" in
    auto)
      if cursor_installed; then
        INSTALL_HOOKS=1
      else
        INSTALL_HOOKS=0
        log "Cursor not installed — skipping hooks (--hooks to install anyway)"
      fi
      ;;
  esac
}

# read_saved_remote_state loads the last remote install's endpoint/tunnel choice
# from $REMOTE_STATE (written by write_remote_config) into SAVED_* globals.
read_saved_remote_state() {
  [ -f "$REMOTE_STATE" ] || return 0
  local line key val
  while IFS= read -r line || [ -n "$line" ]; do
    case "$line" in
      \#*|"") continue ;;
    esac
    key="${line%%=*}"; val="${line#*=}"
    case "$key" in
      DOCENTD_URL) SAVED_URL="$val" ;;
      DOCENTD_TOKEN) SAVED_TOKEN="$val" ;;
      USE_TUNNEL) SAVED_USE_TUNNEL="$val" ;;
      SSH_HOST) SAVED_SSH_HOST="$val" ;;
      SSH_IDENTITY) SAVED_SSH_IDENTITY="$val" ;;
    esac
  done <"$REMOTE_STATE"
}

# offer_reuse_config offers to reuse a previous install before asking anything,
# restoring the prior local/remote choice (and the remote URL/token/tunnel host).
# Sets DOCENTD_MODE when the config is reused; leaves it unset otherwise.
offer_reuse_config() {
  local ans
  read_saved_remote_state
  if [ -n "$SAVED_URL" ] || [ -n "$SAVED_SSH_HOST" ]; then
    echo ""
    echo "Found existing docent config (remote docentd):"
    if [ "$SAVED_USE_TUNNEL" != 1 ]; then echo "  URL    $SAVED_URL"; fi
    if [ -n "$SAVED_TOKEN" ]; then echo "  token  set"; else echo "  token  (none)"; fi
    if [ "$SAVED_USE_TUNNEL" = 1 ] && [ -n "$SAVED_SSH_HOST" ]; then echo "  tunnel via $SAVED_SSH_HOST"; fi
    printf "Reuse this config? [Y/n]: "
    read -r ans
    case "${ans:-Y}" in
      n|N|no|No) return 0 ;;
    esac
    DOCENTD_MODE=remote
    DOCENTD_URL="$SAVED_URL"
    [ -n "$DOCENTD_TOKEN" ] || DOCENTD_TOKEN="$SAVED_TOKEN"
    if [ "$SAVED_USE_TUNNEL" = 0 ]; then USE_TUNNEL=0; else USE_TUNNEL=1; fi
    [ -n "$SSH_HOST" ] || SSH_HOST="$SAVED_SSH_HOST"
    [ -n "$SSH_IDENTITY" ] || SSH_IDENTITY="$SAVED_SSH_IDENTITY"
  elif [ -f "$CONFIG_PATH" ]; then
    echo ""
    echo "Found existing docent config (local docentd)."
    printf "Reuse this config? [Y/n]: "
    read -r ans
    case "${ans:-Y}" in
      n|N|no|No) return 0 ;;
    esac
    DOCENTD_MODE=local
  fi
}

resolve_docentd_location() {
  if [ -n "$DOCENTD_URL" ] || [ -n "$SSH_HOST" ]; then
    DOCENTD_MODE=remote
    return 0
  fi
  if [ "$DRY_RUN" -eq 1 ] || [ ! -t 0 ]; then
    DOCENTD_MODE=local
    return 0
  fi
  offer_reuse_config
  [ -n "$DOCENTD_MODE" ] && return 0
  echo ""
  echo "Where does docentd run?"
  echo "  1) This Mac (install + launchd docentd locally) [default]"
  echo "  2) Remote machine (configure hooks/launcher for a remote docentd)"
  printf "Choice [1]: "
  read -r choice
  case "${choice:-1}" in
    2|remote|Remote) DOCENTD_MODE=remote ;;
    *) DOCENTD_MODE=local ;;
  esac
}

# prompt_remote_endpoint asks for the docentd URL + token when connecting
# directly (--no-tunnel); tunnel mode picks an SSH host instead.
prompt_remote_endpoint() {
  if [ -n "$DOCENTD_URL" ]; then
    return 0
  fi
  if [ "$DRY_RUN" -eq 1 ]; then
    DOCENTD_URL="https://docent.example.invalid"
    DOCENTD_TOKEN="${DOCENTD_TOKEN:-dry-run-token}"
    return 0
  fi
  printf "Remote docentd base URL (e.g. http://devbox:39787): "
  read -r DOCENTD_URL
  DOCENTD_URL="${DOCENTD_URL%/}"
  if [ -z "$DOCENTD_URL" ]; then
    echo "remote docentd URL is required" >&2
    exit 2
  fi
  if [ -z "$DOCENTD_TOKEN" ]; then
    printf "Bearer token for %s: " "$DOCENTD_URL"
    read -r DOCENTD_TOKEN
  fi
}

# url_host extracts the bare hostname from a base URL (http://desktop:39787 -> desktop).
url_host() {
  local u="$1"
  u="${u#*://}"   # strip scheme
  u="${u%%/*}"    # strip path
  u="${u%%:*}"    # strip port
  printf '%s' "$u"
}

# resolve_tunnel sets up the launcher/dashboard to reach a remote docentd through
# a local SSH forward (docent-tunnel). This is the default in remote mode; pass
# --no-tunnel to hit a URL directly instead. Interactive runs pick the SSH host
# from ~/.ssh/config (fzf when available) and check docentd answers there,
# asking for a token only if docentd rejects the request without one.
resolve_tunnel() {
  if [ "$USE_TUNNEL" = 0 ]; then
    return 0
  fi
  USE_TUNNEL=1
  if [ -z "$SSH_HOST" ] && [ -n "$DOCENTD_URL" ]; then
    SSH_HOST="$(url_host "$DOCENTD_URL")"
  fi

  # Dry-run and non-interactive runs take the host as given.
  if [ "$DRY_RUN" -eq 1 ]; then
    SSH_HOST="${SSH_HOST:-devbox.example.invalid}"
    return 0
  fi
  if [ ! -t 0 ]; then
    if [ -z "$SSH_HOST" ]; then
      echo "an SSH host is required for docent-tunnel (pass --ssh-host, or --no-tunnel with DOCENTD_URL)" >&2
      exit 2
    fi
    return 0
  fi

  # Pick a host (unless one is set) and retry until docentd answers there.
  local choice
  while :; do
    [ -n "$SSH_HOST" ] || pick_ssh_host
    if check_ssh_host; then
      return 0
    fi
    echo ""
    echo "Could not reach docentd on $SSH_HOST."
    echo "  1) Pick another host [default]"
    echo "  2) Continue anyway (checked again after the build)"
    echo "  3) Abort"
    printf "Choice [1]: "
    read -r choice
    case "${choice:-1}" in
      2) return 0 ;;
      3) echo "aborted." >&2; exit 1 ;;
      *) SSH_HOST="" ;;
    esac
  done
}

# pick_ssh_host sets SSH_HOST from the Host aliases in ~/.ssh/config, using fzf
# when installed and a numbered list otherwise. Typing a name that isn't listed
# (or listing failing) falls back to that typed host.
pick_ssh_host() {
  local list="" sel query i n alias hn
  if ensure_probe_tunnel; then
    list="$("$PROBE_TUNNEL_BIN" -list-hosts 2>/dev/null)"
  fi
  if [ -z "$list" ]; then
    printf "SSH host or ~/.ssh/config alias of the machine running docentd: "
    read -r SSH_HOST
    [ -n "$SSH_HOST" ] || { echo "an SSH host is required" >&2; exit 2; }
    return 0
  fi

  # fzf: first output line is the typed query, the second the selection.
  if command -v fzf >/dev/null 2>&1; then
    sel="$(printf '%s\n' "$list" | fzf --height=40% --reverse --print-query \
      --prompt='docentd host> ' --delimiter='\t' \
      --header='Pick the SSH host running docentd (Enter on no match uses what you typed)')"
    query="$(printf '%s\n' "$sel" | sed -n 1p)"
    sel="$(printf '%s\n' "$sel" | sed -n 2p)"
    SSH_HOST="${sel%%$'\t'*}"
    [ -n "$SSH_HOST" ] || SSH_HOST="$query"
  else
    # Numbered fallback: accept a number or a typed host name.
    local -a aliases=()
    echo ""
    echo "SSH hosts in ~/.ssh/config:"
    while IFS=$'\t' read -r alias hn; do
      aliases+=("$alias")
      printf '  %d) %s%s\n' "${#aliases[@]}" "$alias" "${hn:+  ($hn)}"
    done <<<"$list"
    printf "Host running docentd (number or name): "
    read -r n
    if [[ "$n" =~ ^[0-9]+$ ]] && [ "$n" -ge 1 ] && [ "$n" -le "${#aliases[@]}" ]; then
      i=$((n - 1))
      SSH_HOST="${aliases[$i]}"
    else
      SSH_HOST="$n"
    fi
  fi
  [ -n "$SSH_HOST" ] || { echo "no SSH host selected" >&2; exit 2; }
}

# check_ssh_host runs `docent-tunnel -check` against SSH_HOST. When docentd
# rejects the request for a missing/wrong token (exit 3), it prompts for one and
# retries. Returns non-zero when docentd isn't reachable; skips (returns 0) when
# no docent-tunnel binary is available, leaving the post-build validation.
check_ssh_host() {
  ensure_probe_tunnel || return 0
  local rc token_in
  local -a args=(-check -host "$SSH_HOST" -remote "127.0.0.1:$DOCENT_PORT")
  [ -n "$SSH_IDENTITY" ] && args+=(-identity "$SSH_IDENTITY")
  log "checking for docentd on $SSH_HOST"
  while :; do
    DOCENT_TUNNEL_TOKEN="$DOCENTD_TOKEN" "$PROBE_TUNNEL_BIN" "${args[@]}"
    rc=$?
    case "$rc" in
      0) return 0 ;;
      3)
        printf "docentd on %s requires its token (docentd.yaml token:): " "$SSH_HOST"
        read -rs token_in
        echo ""
        [ -n "$token_in" ] || return 1
        DOCENTD_TOKEN="$token_in"
        ;;
      *) return 1 ;;
    esac
  done
}

# remote_connection_ok returns 0 when the launcher can actually reach the remote
# docentd. In tunnel mode it runs `docent-tunnel -check` (the exact SSH + auth +
# host-key path the daemon uses); in direct mode it curls /health then an authed
# endpoint, treating 401 as a bad token. Diagnostics go to stderr.
remote_connection_ok() {
  if [ "$USE_TUNNEL" = 1 ]; then
    if [ ! -x "$DOCENT_TUNNEL_BIN" ]; then
      echo "  docent-tunnel binary not found at $DOCENT_TUNNEL_BIN" >&2
      return 1
    fi
    local -a args=(-check -host "$SSH_HOST" -local "127.0.0.1:$DOCENT_PORT" -remote "127.0.0.1:$DOCENT_PORT")
    [ -n "$SSH_IDENTITY" ] && args+=(-identity "$SSH_IDENTITY")
    DOCENT_TUNNEL_TOKEN="$DOCENTD_TOKEN" "$DOCENT_TUNNEL_BIN" "${args[@]}"
    return $?
  fi
  if ! curl -sf --max-time 8 "$DOCENTD_URL/health" >/dev/null 2>&1; then
    echo "  $DOCENTD_URL/health not reachable" >&2
    return 1
  fi
  local code
  code="$(curl -s -o /dev/null -w '%{http_code}' --max-time 8 -H "Authorization: Bearer $DOCENTD_TOKEN" "$DOCENTD_URL/api/config" 2>/dev/null)"
  if [ "$code" = "401" ]; then
    echo "  $DOCENTD_URL rejected the bearer token (401)" >&2
    return 1
  fi
  return 0
}

# reprompt_tunnel / reprompt_direct re-collect connection details after a failed
# validation attempt.
reprompt_tunnel() {
  local ident_in token_in
  # Re-pick the host from ~/.ssh/config, then optional identity/token overrides
  SSH_HOST=""
  pick_ssh_host
  printf "SSH identity key [%s]: " "${SSH_IDENTITY:-from ~/.ssh/config}"
  read -r ident_in
  [ -n "$ident_in" ] && SSH_IDENTITY="$ident_in"
  printf "Bearer token [%s]: " "$([ -n "$DOCENTD_TOKEN" ] && echo 'keep current' || echo none)"
  read -r token_in
  [ -n "$token_in" ] && DOCENTD_TOKEN="$token_in"
}

reprompt_direct() {
  local url_in token_in
  printf "Remote docentd base URL [%s]: " "$DOCENTD_URL"
  read -r url_in
  [ -n "$url_in" ] && DOCENTD_URL="${url_in%/}"
  printf "Bearer token [%s]: " "$([ -n "$DOCENTD_TOKEN" ] && echo 'keep current' || echo none)"
  read -r token_in
  [ -n "$token_in" ] && DOCENTD_TOKEN="$token_in"
}

# validate_remote_connection blocks the wizard until the remote docentd is
# actually reachable, so an install can never finish in a broken state. Only
# interactive TTY runs loop; dry-run / non-interactive do a single best-effort
# check and warn (keeping CI/automation non-blocking).
validate_remote_connection() {
  if [ "$DRY_RUN" -eq 1 ]; then
    log "dry-run: skipping remote connection check"
    return 0
  fi
  local interactive=1
  [ -t 0 ] || interactive=0

  log "verifying connection to remote docentd"
  while :; do
    if remote_connection_ok; then
      log "remote docentd connection verified"
      return 0
    fi
    if [ "$interactive" -eq 0 ]; then
      echo "  WARNING: could not verify the remote docentd connection (continuing non-interactively)" >&2
      return 0
    fi
    echo ""
    echo "Could not connect to the remote docentd yet."
    echo "  1) Re-enter connection details and retry [default]"
    echo "  2) Skip the SSH forward; connect to the URL directly (--no-tunnel)"
    echo "  3) Continue anyway (write config without a verified connection)"
    echo "  4) Abort"
    printf "Choice [1]: "
    local choice
    read -r choice
    case "${choice:-1}" in
      2) USE_TUNNEL=0; reprompt_direct ;;
      3) echo "  continuing without a verified connection" >&2; return 0 ;;
      4) echo "aborted." >&2; exit 1 ;;
      *) if [ "$USE_TUNNEL" = 1 ]; then reprompt_tunnel; else reprompt_direct; fi ;;
    esac
  done
}

write_remote_config() {
  local env_file="$CONFIG_DIR/.env"
  local sessions_url="$DOCENTD_URL"
  if [ "$USE_TUNNEL" = 1 ]; then
    sessions_url="http://127.0.0.1:$DOCENT_PORT"
  fi
  run mkdir -p "$CONFIG_DIR"
  if [ "$DRY_RUN" -eq 1 ]; then
    run printf '%s\n' "write DOCENT_URL=$sessions_url / DOCENT_TOKEN to $env_file"
    run printf '%s\n' "write $CONFIG_DIR/launcher.lua (url=$sessions_url)"
    run printf '%s\n' "write $REMOTE_STATE (saved connection details for reuse)"
    return 0
  fi
  touch "$env_file"
  upsert_env() {
    local key="$1" val="$2" file="$3"
    if grep -q "^${key}=" "$file" 2>/dev/null; then
      sed -i.bak "s|^${key}=.*|${key}=${val}|" "$file" && rm -f "$file.bak"
    else
      printf '%s=%s\n' "$key" "$val" >>"$file"
    fi
  }
  upsert_env DOCENT_URL "$sessions_url" "$env_file"
  if [ -n "$DOCENTD_TOKEN" ]; then
    upsert_env DOCENT_TOKEN "$DOCENTD_TOKEN" "$env_file"
  fi
  chmod 600 "$env_file"
  cat >"$CONFIG_DIR/launcher.lua" <<EOF
return {
  url = "$sessions_url",
  token = "$DOCENTD_TOKEN",
  wsmPort = $WSM_PORT,
}
EOF

  # Installer-only record of the *real* endpoint + tunnel choice so the next run
  # can reuse it (the .env DOCENT_URL above is the tunnel loopback, not the host).
  ( umask 177
    cat >"$REMOTE_STATE" <<EOF
# Written by install-docent-macos.sh so a re-run can reuse this config.
DOCENTD_URL=$DOCENTD_URL
DOCENTD_TOKEN=$DOCENTD_TOKEN
USE_TUNNEL=$USE_TUNNEL
SSH_HOST=$SSH_HOST
SSH_IDENTITY=$SSH_IDENTITY
EOF
  )
}

resolve_docentd_location
if [ "$DOCENTD_MODE" = remote ]; then
  if [ "$USE_TUNNEL" = 0 ]; then
    prompt_remote_endpoint
  else
    resolve_tunnel
  fi
  # write_remote_config is deferred until after the tunnel binary is built and
  # the connection is validated (see below), so we never persist broken config.
else
  USE_TUNNEL=0 # a local docentd is already on this machine's loopback
fi

DOCENTD_BIN="$BIN_DIR/docentd"
DOCENT_TUNNEL_BIN="$BIN_DIR/docent-tunnel"
PLIST_DOCENTD="$LAUNCH_AGENTS/com.docent.docentd.plist"
PLIST_LAUNCH_DAEMON="$LAUNCH_DAEMONS/com.docent.docentd.plist"
PLIST_TUNNEL="$LAUNCH_AGENTS/com.docent.docent-tunnel.plist"

uid="$(id -u)"

# resolve_launchd_mode selects LaunchDaemon vs LaunchAgent for local installs.
# Existing LaunchDaemons are preserved; without an active GUI session (e.g.
# headless SSH), interactive installs offer a system LaunchDaemon.
resolve_launchd_mode() {
  if [ "$INSTALL_LAUNCHD" -ne 1 ] || [ "$DOCENTD_MODE" != local ]; then
    LAUNCH_DAEMON=0
    return 0
  fi
  if [ "$LAUNCH_DAEMON" != auto ]; then
    return 0
  fi
  if [ -f "$PLIST_LAUNCH_DAEMON" ] || launchctl print system/com.docent.docentd &>/dev/null; then
    LAUNCH_DAEMON=1
    return 0
  fi
  if launchctl print "gui/$uid" &>/dev/null; then
    LAUNCH_DAEMON=0
    return 0
  fi
  if [ -t 0 ] && [ "$DRY_RUN" -eq 0 ]; then
    local ans
    echo ""
    echo "No active macOS GUI session detected (e.g. headless SSH)."
    echo "A LaunchAgent will not start without a GUI login."
    printf "Install a system LaunchDaemon instead (starts at boot without login; requires sudo)? [Y/n]: "
    read -r ans
    case "${ans:-Y}" in
      n|N|no|No) LAUNCH_DAEMON=0 ;;
      *) LAUNCH_DAEMON=1 ;;
    esac
  else
    LAUNCH_DAEMON=0
    log "no active macOS GUI session detected; pass --launch-daemon for a boot-persistent headless install"
  fi
}

resolve_launchd_mode

# unload_daemon boots out a loaded system LaunchDaemon (requires sudo).
unload_daemon() {
  local label="$1" plist="${2:-}"
  if ! launchctl print "system/$label" &>/dev/null; then
    return 0
  fi
  log "unloading system launch daemon $label (requires sudo)"
  if [ -n "$plist" ] && [ -f "$plist" ]; then
    run sudo launchctl bootout system "$plist" 2>/dev/null \
      || run sudo launchctl bootout "system/$label" 2>/dev/null \
      || true
  else
    run sudo launchctl bootout "system/$label" 2>/dev/null || true
  fi
}

# unload_agent boots out a loaded LaunchAgent. Prefer the plist path when it
# exists (works on older launchctl); fall back to domain/label.
unload_agent() {
  local label="$1" plist="${2:-}"
  if ! launchctl print "gui/$uid/$label" &>/dev/null; then
    return 0
  fi
  log "unloading launch agent $label"
  if [ -n "$plist" ] && [ -f "$plist" ]; then
    run launchctl bootout "gui/$uid" "$plist" 2>/dev/null \
      || run launchctl unload "$plist" 2>/dev/null \
      || run launchctl bootout "gui/$uid/$label" 2>/dev/null \
      || true
  else
    run launchctl bootout "gui/$uid/$label" 2>/dev/null || true
  fi
}

# stop_previous_docent_services clears the way for a reinstall: unload any
# LaunchAgent whose program is docentd/docent-tunnel, then kill stray processes
# left from manual runs or a prior KeepAlive race.
stop_previous_docent_services() {
  local plist prog base label
  log "stopping previous docentd / docent-tunnel services"

  if [ -d "$LAUNCH_AGENTS" ]; then
    for plist in "$LAUNCH_AGENTS"/*.plist; do
      [ -f "$plist" ] || continue
      prog="$(/usr/libexec/PlistBuddy -c 'Print :ProgramArguments:0' "$plist" 2>/dev/null)" || continue
      base="$(basename "$prog")"
      case "$base" in
        docentd|docent-tunnel) ;;
        *) continue ;;
      esac
      label="$(/usr/libexec/PlistBuddy -c 'Print :Label' "$plist" 2>/dev/null)" || continue
      unload_agent "$label" "$plist"
    done
  fi

  # Known labels even if their plists were already removed.
  unload_daemon com.docent.docentd "$PLIST_LAUNCH_DAEMON"
  unload_agent com.docent.docentd "$PLIST_DOCENTD"
  unload_agent com.docent.docent-tunnel "$PLIST_TUNNEL"

  for name in docentd docent-tunnel; do
    if pgrep -x "$name" >/dev/null 2>&1; then
      log "stopping running $name process(es)"
      run pkill -x "$name" || true
    fi
  done

  # Give the listen port a moment to release after KeepAlive teardown.
  if [ "$DRY_RUN" -eq 0 ]; then
    sleep 0.5
  fi
}

. "$ROOT/scripts/lib/macos-install-binaries.sh"

# With the tunnel binary in place, block until the remote docentd is actually
# reachable (or the user opts to skip/abort), then persist the validated config.
if [ "$DOCENTD_MODE" = remote ]; then
  validate_remote_connection
  write_remote_config
fi

bootstrap_docent_config() {
  log "docent config at $CONFIG_DIR"
  run mkdir -p "$CONFIG_DIR"

  if [ ! -f "$CONFIG_PATH" ]; then
    if [ -f "$LEGACY_CONFIG_DIR/docentd.yaml" ]; then
      log "migrating $LEGACY_CONFIG_DIR/docentd.yaml → $CONFIG_PATH"
      run cp "$LEGACY_CONFIG_DIR/docentd.yaml" "$CONFIG_PATH"
      if [ "$DRY_RUN" -eq 0 ]; then
        sed -i.bak '/^userdataDir:/d' "$CONFIG_PATH" 2>/dev/null || sed -i '/^userdataDir:/d' "$CONFIG_PATH"
        rm -f "$CONFIG_PATH.bak"
      fi
    elif [ -f "$ROOT/config/docent/docentd.yaml.example" ]; then
      run cp "$ROOT/config/docent/docentd.yaml.example" "$CONFIG_PATH"
    fi
  fi

  local directives="$CONFIG_DIR/config.yaml"
  if [ ! -f "$directives" ]; then
    if [ -f "$LEGACY_CONFIG_DIR/config.yaml" ]; then
      log "migrating $LEGACY_CONFIG_DIR/config.yaml → $directives"
      run cp "$LEGACY_CONFIG_DIR/config.yaml" "$directives"
    elif [ -f "$ROOT/config/docent/config.yaml.example" ]; then
      run cp "$ROOT/config/docent/config.yaml.example" "$directives"
    fi
  fi

  local env_file="$CONFIG_DIR/.env"
  if [ ! -f "$env_file" ] && [ -f "$LEGACY_CONFIG_DIR/.env" ]; then
    log "migrating $LEGACY_CONFIG_DIR/.env → $env_file"
    run cp "$LEGACY_CONFIG_DIR/.env" "$env_file"
  fi
}

# open_trigger is left unset on macOS, and no `cursor` collector directive is
# added. A cursor directive shells `cursor --status` on every dashboard poll;
# from launchd that path does `open -n` and briefly spawns a second Cursor GUI
# (window flicker). Prefer open_trigger.provider: wsm (with the separate wsm
# daemon) plus a `wsm` directive, open_trigger.provider: cursor alone for
# deep-link open only (no cursor directive), or leave unset for no session
# column. Existing config.yaml blocks are left untouched.

bootstrap_docent_config

if [ "$DOCENTD_MODE" = local ]; then
  run_docent_setup_if_needed
fi

reload_agent() {
  local label="$1" plist="$2"
  unload_agent "$label" "$plist"
  run launchctl bootstrap "gui/$uid" "$plist" 2>/dev/null || run launchctl load "$plist"
}

if [ "$INSTALL_LAUNCHD" -eq 1 ] && [ "$DOCENTD_MODE" = local ]; then
  if [ "$LAUNCH_DAEMON" = 1 ]; then
    log "writing system LaunchDaemon plist (requires sudo)"
    run mkdir -p "$LOG_DIR"
    run_user="$(id -un)"
    run_group="$(id -gn)"

    if [ "$DRY_RUN" -eq 0 ]; then
      tmp_plist="$(mktemp)"
      cat >"$tmp_plist" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>com.docent.docentd</string>
  <key>UserName</key><string>$run_user</string>
  <key>GroupName</key><string>$run_group</string>
  <key>ProgramArguments</key>
  <array>
    <string>$DOCENTD_BIN</string>
    <string>-config</string>
    <string>$CONFIG_PATH</string>
  </array>
  <key>WorkingDirectory</key><string>$CONFIG_DIR</string>
  <key>EnvironmentVariables</key>
  <dict>
    <key>HOME</key><string>$HOME</string>
    <key>PATH</key><string>$DOCENT_SERVICE_PATH</string>
  </dict>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>StandardOutPath</key><string>$LOG_DIR/docentd.log</string>
  <key>StandardErrorPath</key><string>$LOG_DIR/docentd.log</string>
</dict>
</plist>
EOF
      run sudo install -o root -g wheel -m 0644 "$tmp_plist" "$PLIST_LAUNCH_DAEMON"
      rm -f "$tmp_plist"
    else
      run printf '%s\n' "sudo install -o root -g wheel -m 0644 <plist> $PLIST_LAUNCH_DAEMON (UserName=$run_user, GroupName=$run_group)"
    fi

    log "loading system LaunchDaemon (requires sudo)"
    unload_daemon com.docent.docentd "$PLIST_LAUNCH_DAEMON"
    run sudo launchctl bootstrap system "$PLIST_LAUNCH_DAEMON"
  else
    log "writing launchd plist"
    run mkdir -p "$LAUNCH_AGENTS" "$LOG_DIR"

    if [ "$DRY_RUN" -eq 0 ]; then
      cat >"$PLIST_DOCENTD" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>com.docent.docentd</string>
  <key>ProgramArguments</key>
  <array>
    <string>$DOCENTD_BIN</string>
    <string>-config</string>
    <string>$CONFIG_PATH</string>
  </array>
  <key>WorkingDirectory</key><string>$CONFIG_DIR</string>
  <key>EnvironmentVariables</key>
  <dict>
    <key>PATH</key><string>$DOCENT_SERVICE_PATH</string>
  </dict>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>StandardOutPath</key><string>$LOG_DIR/docentd.log</string>
  <key>StandardErrorPath</key><string>$LOG_DIR/docentd.log</string>
</dict>
</plist>
EOF
    else
      run printf '%s\n' "write $PLIST_DOCENTD"
    fi

    log "loading launch agent"
    reload_agent com.docent.docentd "$PLIST_DOCENTD"
  fi
fi

if [ "$INSTALL_LAUNCHD" -eq 1 ] && [ "$USE_TUNNEL" = 1 ]; then
  log "writing docent-tunnel launchd plist"
  run mkdir -p "$LAUNCH_AGENTS" "$LOG_DIR"

  if [ "$DRY_RUN" -eq 0 ]; then
    {
      printf '%s\n' '<?xml version="1.0" encoding="UTF-8"?>'
      printf '%s\n' '<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">'
      printf '%s\n' '<plist version="1.0">'
      printf '%s\n' '<dict>'
      printf '%s\n' '  <key>Label</key><string>com.docent.docent-tunnel</string>'
      printf '%s\n' '  <key>ProgramArguments</key>'
      printf '%s\n' '  <array>'
      printf '    <string>%s</string>\n' "$DOCENT_TUNNEL_BIN"
      printf '    <string>-host</string><string>%s</string>\n' "$SSH_HOST"
      printf '    <string>-local</string><string>127.0.0.1:%s</string>\n' "$DOCENT_PORT"
      printf '    <string>-remote</string><string>127.0.0.1:%s</string>\n' "$DOCENT_PORT"
      [ -n "$SSH_IDENTITY" ] && printf '    <string>-identity</string><string>%s</string>\n' "$SSH_IDENTITY"
      printf '%s\n' '  </array>'
      printf '  <key>WorkingDirectory</key><string>%s</string>\n' "$HOME"
      printf '%s\n' '  <key>EnvironmentVariables</key>'
      printf '%s\n' '  <dict>'
      printf '    <key>PATH</key><string>%s</string>\n' "$DOCENT_SERVICE_PATH"
      printf '%s\n' '  </dict>'
      printf '%s\n' '  <key>RunAtLoad</key><true/>'
      printf '%s\n' '  <key>KeepAlive</key><true/>'
      printf '  <key>StandardOutPath</key><string>%s/docent-tunnel.log</string>\n' "$LOG_DIR"
      printf '  <key>StandardErrorPath</key><string>%s/docent-tunnel.log</string>\n' "$LOG_DIR"
      printf '%s\n' '</dict>'
      printf '%s\n' '</plist>'
    } >"$PLIST_TUNNEL"
  else
    run printf '%s\n' "write $PLIST_TUNNEL (host=$SSH_HOST, 127.0.0.1:$DOCENT_PORT -> remote 127.0.0.1:$DOCENT_PORT)"
  fi

  log "loading docent-tunnel launch agent"
  reload_agent com.docent.docent-tunnel "$PLIST_TUNNEL"
fi

# Drop LaunchAgent / LaunchDaemon plists that don't belong in this mode so a
# leftover install does not conflict or come back at next boot/login.
remove_unused_launch_agent() {
  local label="$1" plist="$2"
  unload_agent "$label" "$plist"
  if [ -f "$plist" ]; then
    log "removing unused launch agent $plist"
    run rm -f "$plist"
  fi
}
remove_unused_launch_daemon() {
  local label="$1" plist="$2"
  unload_daemon "$label" "$plist"
  if [ -f "$plist" ]; then
    log "removing unused system launch daemon $plist (requires sudo)"
    run sudo rm -f "$plist"
  fi
}
if [ "$DOCENTD_MODE" != local ] || [ "$LAUNCH_DAEMON" = 1 ]; then
  remove_unused_launch_agent com.docent.docentd "$PLIST_DOCENTD"
fi
if [ "$DOCENTD_MODE" != local ] || [ "$LAUNCH_DAEMON" != 1 ]; then
  remove_unused_launch_daemon com.docent.docentd "$PLIST_LAUNCH_DAEMON"
fi
if [ "$USE_TUNNEL" != 1 ]; then
  remove_unused_launch_agent com.docent.docent-tunnel "$PLIST_TUNNEL"
fi

install_hammerspoon() {
  local hs_dir="$HOME/.hammerspoon"
  local init_lua="$hs_dir/init.lua"
  log "installing Hammerspoon launcher"
  run mkdir -p "$hs_dir"
  run cp "$ROOT/apps/docent-launcher-macos/docent.lua" "$hs_dir/docent.lua"
  if [ "$DRY_RUN" -eq 1 ]; then
    run printf '%s\n' "ensure require(\"docent\") in $init_lua"
    return 0
  fi
  touch "$init_lua"
  if ! grep -q 'require("docent")' "$init_lua" 2>/dev/null; then
    printf '\nrequire("docent")\n' >>"$init_lua"
  fi

  local hs_app=""
  for candidate in /Applications/Hammerspoon.app "$HOME/Applications/Hammerspoon.app"; do
    [ -d "$candidate" ] && hs_app="$candidate" && break
  done
  if [ -z "$hs_app" ]; then
    echo "" >&2
    echo "Hammerspoon is not installed — docent.lua is in place but nothing runs it yet." >&2
    echo "  brew install --cask hammerspoon" >&2
    echo "  open -a Hammerspoon" >&2
    echo "  Then: Hammerspoon menu bar icon → Reload Config" >&2
    echo "  Hotkey: Ctrl+Alt+Space" >&2
    return 0
  fi

  if ! pgrep -x Hammerspoon >/dev/null 2>&1; then
    echo "Starting Hammerspoon…" >&2
    open -a "$hs_app"
    sleep 2
  fi
  echo "Hammerspoon config installed. Hotkey: Ctrl+Alt+Space." >&2
  echo "If the chooser does not appear, use the menu bar icon → Reload Config." >&2
}

# --- docent IDE extension ----------------------------------------------------
# ide_user_dir maps an editor CLI to its macOS user-settings directory.
ide_user_dir() {
  case "$1" in
    cursor) printf '%s' "$HOME/Library/Application Support/Cursor/User" ;;
    code)   printf '%s' "$HOME/Library/Application Support/Code/User" ;;
  esac
}

# docent_url_for_settings picks the docent.url the IDE extension should post to.
# It mirrors write_remote_config's sessions_url: when docentd is local, or reached
# through docent-tunnel's loopback forward, that endpoint is 127.0.0.1 — which is
# also the ONLY value that works for both a Mac-local editor window and a Cursor
# Remote-SSH window, whose extension host runs on the dev box (where the remote
# URL's hostname — often an SSH alias like `desktop` — may not even resolve).
# Only a direct (--no-tunnel) remote install falls back to the raw remote URL.
docent_url_for_settings() {
  if [ "${DOCENTD_MODE:-local}" = remote ] && [ "${USE_TUNNEL:-0}" != 1 ] && [ -n "${DOCENTD_URL:-}" ]; then
    printf '%s' "${DOCENTD_URL%/}"
  else
    printf 'http://127.0.0.1:%s' "$DOCENT_PORT"
  fi
}

write_ide_settings() {
  local editor="$1" dir file url token tmp
  dir="$(ide_user_dir "$editor")"
  file="$dir/settings.json"
  url="$(docent_url_for_settings)"
  token="${DOCENTD_TOKEN:-${DOCENT_TOKEN:-}}"
  if [ -z "$token" ] && [ -f "$CONFIG_DIR/.env" ]; then
    token="$(grep -E '^DOCENT_TOKEN=' "$CONFIG_DIR/.env" | tail -1 | cut -d= -f2- | tr -d '\r')"
  fi
  run mkdir -p "$dir"
  if [ "$DRY_RUN" -eq 1 ]; then
    run printf '%s\n' "write docent.url/docent.token into $file"
    return 0
  fi
  if ! command -v jq >/dev/null 2>&1; then
    echo "  jq not found; set docent.url in $file manually" >&2
    return 0
  fi
  [ -f "$file" ] || echo '{}' >"$file"
  tmp="$(mktemp)"
  jq --arg url "$url" --arg token "$token" \
    '. + {"docent.url": $url} + (if $token != "" then {"docent.token": $token} else {} end)' \
    "$file" >"$tmp" && mv "$tmp" "$file"
  log "wrote docent settings to $file"
}

configure_ide_extension() {
  local vsix="$ROOT/apps/docent-ide-extension/docent-ide-extension.vsix"
  local found=0 editor
  for editor in cursor code; do
    command -v "$editor" >/dev/null 2>&1 && found=1
  done
  if [ "$found" -eq 0 ]; then
    log "no Cursor/VS Code CLI found — skipping IDE extension"
    return 0
  fi

  local do_install=0 ans
  case "$INSTALL_EXTENSION" in
    yes|1) do_install=1 ;;
    no|0) return 0 ;;
    ask)
      if [ -t 0 ]; then
        printf 'Install the docent session-reporter extension into detected editors? [y/N] '
        read -r ans
        case "$ans" in y|Y|yes|Yes) do_install=1 ;; esac
      fi
      ;;
  esac
  [ "$do_install" -eq 1 ] || return 0

  if [ ! -f "$vsix" ]; then
    log "building docent IDE extension"
    run env DOCENT_NODE="$NODE" DOCENT_NPM="$NPM" bash "$ROOT/scripts/build-extension.sh" >/dev/null \
      || { echo "  extension build failed; skipping" >&2; return 0; }
  fi
  for editor in cursor code; do
    command -v "$editor" >/dev/null 2>&1 || continue
    log "installing docent extension into $editor"
    run "$editor" --install-extension "$vsix" --force || echo "  $editor extension install failed" >&2
    write_ide_settings "$editor"
  done
}

resolve_install_hooks

if [ "$INSTALL_HOOKS" -eq 1 ]; then
  install_hooks
fi

configure_ide_extension

if [ "$INSTALL_HAMMERSPOON" -eq 1 ]; then
  install_hammerspoon
fi

# Register docent with sup (personal updater).
sup_tools_dir="${XDG_CONFIG_HOME:-$HOME/.config}/sup/tools.d"
if [ "$DRY_RUN" -eq 0 ]; then
  mkdir -p "$sup_tools_dir"
  cat <<'EOF' > "$sup_tools_dir/docent.json"
{
  "name": "docent",
  "check": "docent update --check --exit-code",
  "update": "docent update"
}
EOF
fi

. "$ROOT/scripts/lib/macos-report.sh"
