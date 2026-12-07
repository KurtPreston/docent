#!/usr/bin/env bash
# Install docentd on Linux (binary + config + systemd --user service).
#
# This is the Linux counterpart to install-docent-macos.sh. It only installs
# docentd (the dashboard/collector daemon); there is no window manager for Linux
# — the wsm window manager (https://github.com/KurtPreston/wsm) + launcher run on
# the Windows/macOS host that connects here.
set -euo pipefail

if [ "$(uname -s)" != "Linux" ]; then
  echo "install-docent-linux.sh must be run on Linux (detected: $(uname -s))." >&2
  echo "On macOS use: scripts/install-docent-macos.sh" >&2
  echo "On Windows use: scripts/install-docent-windows.ps1" >&2
  exit 1
fi

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
BIN_DIR="${DOCENT_BIN_DIR:-$HOME/.local/bin}"
CONFIG_DIR="${DOCENT_CONFIG_DIR:-$HOME/.config/docent}"
CONFIG_PATH="$CONFIG_DIR/docentd.yaml"
WEB_ROOT="$ROOT/apps/docentd/web"
SYSTEMD_DIR="$HOME/.config/systemd/user"
SERVICE_NAME="docentd.service"
SERVICE_PATH="$SYSTEMD_DIR/$SERVICE_NAME"
DOCENT_PORT="${DOCENT_PORT:-39787}"
WSM_PORT="${WSM_PORT:-39788}"

# Source config (the directives + ai) we repurpose into CONFIG_DIR/config.yaml.
SRC_CONFIG="$ROOT/userdata/config.yaml"
SRC_ENV="$ROOT/userdata/.env"

INSTALL_SYSTEMD=1
# Set when systemd was wanted but isn't running (e.g. containers): docentd is
# then started as a plain background process instead.
RUN_BACKGROUND=0
START_ONLY=0
LOG_PATH="$CONFIG_DIR/docentd.log"
SKIP_BUILD=0
ENABLE_LINGER=1
DRY_RUN=0
INSTALL_EXTENSION="${INSTALL_EXTENSION:-ask}"
GO="${DOCENT_GO:-}"
NODE="${DOCENT_NODE:-node}"
# NPM is derived from $NODE's toolchain at build time (see build_frontend) unless
# the user pins DOCENT_NPM, so we never pair a modern node with an ancient npm.
NPM="${DOCENT_NPM:-}"
FROM_SOURCE=0
RELEASE_TAG="${DOCENT_VERSION:-}"

usage() {
  cat <<'EOF'
Usage: install-docent-linux.sh [options]

Downloads the latest docent release (docent CLI and docentd with the dashboard embedded)
into ~/.local/bin, lays down config under ~/.config/docent, and registers a systemd --user service that serves the
dashboard on 127.0.0.1:39787. Lingering is enabled by default so docentd keeps
running — and scheduled automations still fire — even when you're logged out
(pass --no-linger to opt out).

If systemd isn't running (e.g. in a container, where `systemctl` may be a
no-op shim), the unit is skipped and docentd is started as a background
process logging to ~/.config/docent/docentd.log. Nothing restarts it on boot
in that case; run `install-docent-linux.sh --start-only` from your container
or workspace startup script.

config.yaml and .env are canonical real files in ~/.config/docent. On first
run they are seeded from the repo's userdata/ (or the bundled examples) when
missing; an existing config is left untouched. A leftover symlink from an
earlier install is converted into a real file in place.

Go and Node are only needed with --from-source, which builds the dashboard
(Vite/React) and docentd (-tags embed) from this checkout instead. After
installing a release, `docent update` upgrades it in place.

Options:
  --no-systemd      Skip systemd unit install (build + config only)
  --version TAG     Install this release (e.g. v0.1.0) instead of the latest
  --from-source     Build the CLI and daemon from this checkout (needs Go and Node)
  --no-build        Install nothing (reuse existing binaries in BIN_DIR)
  --start-only      Only (re)start the installed docentd (via systemd if it's
                    running, else as a background process), then exit. Use
                    this from a container/workspace startup script.
  --no-linger       Don't enable lingering. docentd then only runs while you
                    have an active login session, so scheduled automations are
                    skipped whenever you're logged out.
  --linger          Enable lingering (default) so docentd survives logout
  --extension       Install the docent IDE extension into detected editors
  --no-extension    Skip the docent IDE extension (default is to ask on a TTY)
  --port N          Dashboard port (default: 39787)
  --bin-dir PATH    Install binaries here (default: ~/.local/bin)
  --dry-run         Print actions without changing the system
  -h, --help        Show this help

Environment:
  DOCENT_BIN_DIR     Same as --bin-dir
  DOCENT_CONFIG_DIR  Config root (default: ~/.config/docent)
  DOCENT_PORT        Same as --port
  DOCENT_VERSION     Same as --version
  DOCENT_REPO        GitHub repo to download releases from (default: KurtPreston/docent)
  DOCENT_GO          Path to a Go >= 1.22 toolchain (auto-detected otherwise)
  DOCENT_NODE        Node binary for the dashboard build (default: node; needs >= 18)
  DOCENT_NPM         npm binary (default: npm from $DOCENT_NODE's toolchain; needs >= 7)
EOF
}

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
    --no-systemd) INSTALL_SYSTEMD=0 ;;
    --no-build) SKIP_BUILD=1 ;;
    --from-source) FROM_SOURCE=1 ;;
    --version) shift; RELEASE_TAG="${1:?--version requires a tag}" ;;
    --start-only) START_ONLY=1; SKIP_BUILD=1 ;;
    --linger) ENABLE_LINGER=1 ;;
    --no-linger) ENABLE_LINGER=0 ;;
    --extension) INSTALL_EXTENSION=yes ;;
    --no-extension) INSTALL_EXTENSION=no ;;
    --port) shift; DOCENT_PORT="${1:?--port requires a number}" ;;
    --bin-dir) shift; BIN_DIR="${1:?--bin-dir requires a path}" ;;
    --dry-run) DRY_RUN=1 ;;
    -h|--help) usage; exit 0 ;;
    *) echo "unknown option: $1" >&2; usage >&2; exit 2 ;;
  esac
  shift
done

# systemctl's exit status can't be trusted for this: some container images ship
# a /usr/local/bin/systemctl shim that prints a notice and exits 0.
has_systemd() { [ -d /run/systemd/system ]; }

if [ "$INSTALL_SYSTEMD" -eq 1 ] && ! has_systemd; then
  log "systemd is not running here (container?); skipping the systemd unit and"
  log "  starting docentd as a background process instead"
  INSTALL_SYSTEMD=0
  RUN_BACKGROUND=1
fi

# --- Go toolchain selection (go.mod needs >= 1.22) ----------------------------
go_version() { "$1" version 2>/dev/null | awk '{print $3}' | sed 's/^go//'; }
go_ge_122() {
  local mm="$1" major minor rest
  [ -n "$mm" ] || return 1
  major="${mm%%.*}"; rest="${mm#*.}"; minor="${rest%%.*}"
  [ "$major" -gt 1 ] && return 0
  [ "$major" -eq 1 ] && [ "$minor" -ge 22 ] && return 0
  return 1
}
choose_go() {
  if [ -n "$GO" ]; then
    command -v "$GO" >/dev/null 2>&1 || [ -x "$GO" ] || { echo "DOCENT_GO=$GO not executable" >&2; exit 1; }
    go_ge_122 "$(go_version "$GO")" || { echo "DOCENT_GO=$GO is older than 1.22" >&2; exit 1; }
    return
  fi
  local cand
  for cand in go /usr/lib/go-1.23/bin/go /usr/lib/go-1.22/bin/go /usr/local/go/bin/go; do
    command -v "$cand" >/dev/null 2>&1 || [ -x "$cand" ] || continue
    if go_ge_122 "$(go_version "$cand")"; then GO="$cand"; return; fi
  done
  echo "need Go >= 1.22 on PATH (or set DOCENT_GO). Found:" >&2
  command -v go >/dev/null 2>&1 && echo "  go -> $(go_version go)" >&2
  exit 1
}

# --- Node toolchain (the dashboard is a Vite/React build, embedded via -tags embed) --
node_major() { "$1" -v 2>/dev/null | sed -E 's/^v([0-9]+).*/\1/'; }
build_frontend() {
  local NPM_BIN
  if [ "$DRY_RUN" -eq 0 ]; then
    command -v "$NODE" >/dev/null 2>&1 || { echo "need Node >= 18 on PATH to build the dashboard (set DOCENT_NODE, or e.g. 'nvm use 20')" >&2; exit 1; }
    local node_bin nmajor
    node_bin="$(command -v "$NODE")"
    nmajor="$(node_major "$NODE")"
    if [ -z "$nmajor" ] || [ "$nmajor" -lt 18 ]; then
      echo "need Node >= 18 to build the dashboard (found $("$NODE" -v 2>/dev/null || echo none)); set DOCENT_NODE or run 'nvm use 20'" >&2
      exit 1
    fi

    # Resolve npm from the SAME toolchain as $NODE. npm 6 (bundled with Node 14,
    # a common nvm default) can't parse this repo's lockfileVersion 3
    # package-lock.json and dies with "Cannot read property 'react' of undefined".
    if [ -n "$NPM" ]; then
      NPM_BIN="$(command -v "$NPM" 2>/dev/null || printf '%s' "$NPM")"
    else
      NPM_BIN="$(dirname "$node_bin")/npm"
      [ -x "$NPM_BIN" ] || NPM_BIN="$(command -v npm 2>/dev/null || true)"
    fi
    [ -n "$NPM_BIN" ] && [ -e "$NPM_BIN" ] || { echo "could not find npm for $NODE (set DOCENT_NPM)" >&2; exit 1; }

    # Run npm THROUGH $NODE so npm's `#!/usr/bin/env node` shebang can't pick up a
    # different (e.g. older) node earlier on PATH.
    local npmmajor
    npmmajor="$("$NODE" "$NPM_BIN" -v 2>/dev/null | sed -E 's/^([0-9]+).*/\1/')"
    if [ -z "$npmmajor" ] || [ "$npmmajor" -lt 7 ]; then
      echo "need npm >= 7 to build the dashboard (package-lock.json is lockfileVersion 3); found npm $("$NODE" "$NPM_BIN" -v 2>/dev/null || echo none) for $("$NODE" -v). Use Node >= 18's npm (e.g. 'nvm use 20') or set DOCENT_NPM." >&2
      exit 1
    fi
    log "building dashboard with Node $("$NODE" -v) / npm $("$NODE" "$NPM_BIN" -v)"
  else
    NPM_BIN="${NPM:-npm}"
    log "building dashboard (requires Node >= 18 with npm >= 7)"
  fi
  run "$NODE" "$NPM_BIN" --prefix "$WEB_ROOT" ci
  run "$NODE" "$NPM_BIN" --prefix "$WEB_ROOT" run build
}

# shellcheck source=lib/release.sh
. "$ROOT/scripts/lib/release.sh"

if [ "$SKIP_BUILD" -eq 0 ] && [ "$FROM_SOURCE" -eq 1 ]; then
  choose_go
  log "using Go $(go_version "$GO") ($GO)"
fi

DOCENTD_BIN="$BIN_DIR/docentd"
DOCENT_BIN="$BIN_DIR/docent"

# stop_previous_docent_services clears the way for a reinstall: stop the
# systemd --user unit (if any), then kill stray processes from manual runs.
stop_previous_docent_services() {
  log "stopping previous docentd services"

  if has_systemd && systemctl --user cat "$SERVICE_NAME" &>/dev/null; then
    log "stopping systemd --user unit $SERVICE_NAME"
    run systemctl --user stop "$SERVICE_NAME" || true
  fi

  if pgrep -x docentd >/dev/null 2>&1; then
    log "stopping running docentd process(es)"
    run pkill -x docentd || true
  fi

  if [ "$DRY_RUN" -eq 0 ]; then
    sleep 0.5
  fi
}

# start_docentd_background runs docentd detached from this shell for hosts
# without systemd. Mirrors the unit's PATH/WorkingDirectory.
start_docentd_background() {
  if [ "$DRY_RUN" -eq 0 ] && [ ! -x "$DOCENTD_BIN" ]; then
    echo "docentd not found at $DOCENTD_BIN; run the installer without --start-only first" >&2
    exit 1
  fi
  if pgrep -x docentd >/dev/null 2>&1; then
    log "stopping running docentd process(es)"
    run pkill -x docentd || true
    [ "$DRY_RUN" -eq 1 ] || sleep 0.5
  fi
  log "starting docentd in the background (log: $LOG_PATH)"
  if [ "$DRY_RUN" -eq 1 ]; then
    run printf '%s\n' "nohup $DOCENTD_BIN -config $CONFIG_PATH -port $DOCENT_PORT >>$LOG_PATH 2>&1 &"
    return
  fi
  mkdir -p "$CONFIG_DIR"
  local detach=()
  command -v setsid >/dev/null 2>&1 && detach=(setsid)
  (
    cd "$CONFIG_DIR"
    PATH="$HOME/.local/bin:/usr/local/bin:/usr/bin:/bin:$PATH" \
      nohup "${detach[@]}" "$DOCENTD_BIN" -config "$CONFIG_PATH" -port "$DOCENT_PORT" \
      >>"$LOG_PATH" 2>&1 </dev/null &
  )
}

health_check() {
  local fail_hint="$1" _
  log "health check"
  for _ in 1 2 3 4 5; do
    sleep 1
    if curl -sf "http://127.0.0.1:$DOCENT_PORT/health" >/dev/null; then
      echo "  docentd     http://127.0.0.1:$DOCENT_PORT/  ok"
      return 0
    fi
  done
  echo "  docentd     FAIL — $fail_hint" >&2
  return 1
}

if [ "$START_ONLY" -eq 1 ]; then
  if [ "$INSTALL_SYSTEMD" -eq 1 ]; then
    log "restarting $SERVICE_NAME"
    run systemctl --user restart "$SERVICE_NAME"
    hint="journalctl --user -u $SERVICE_NAME -n 50"
  else
    start_docentd_background
    hint="tail -n 50 $LOG_PATH"
  fi
  if [ "$DRY_RUN" -eq 0 ]; then
    health_check "$hint" || exit 1
  fi
  exit 0
fi

# Download the release before stopping anything, so a failed download leaves
# the running docentd alone
if [ "$SKIP_BUILD" -eq 0 ] && [ "$FROM_SOURCE" -eq 0 ]; then
  docent_release_fetch "$RELEASE_TAG" || exit 1
fi

stop_previous_docent_services

# --- Install ------------------------------------------------------------------
# Releases and source builds both embed the Vite output (apps/docentd/web/dist)
# into docentd with the `embed` build tag, so the binary is self-contained.
if [ "$SKIP_BUILD" -eq 1 ]; then
  log "skipping install (--no-build)"
elif [ "$FROM_SOURCE" -eq 0 ]; then
  docent_release_install "$BIN_DIR" docent docentd || exit 1
else
  build_frontend
  log "building docentd -> $DOCENTD_BIN"
  run mkdir -p "$BIN_DIR"
  run "$GO" build -o "$DOCENT_BIN" "$ROOT/apps/docent"
  run "$GO" build -tags embed -o "$DOCENTD_BIN" "$ROOT/apps/docentd"
fi

# --- Config -------------------------------------------------------------------
# Seed dst as a real file (from the first existing source) when missing. An
# existing real file is left untouched. A leftover symlink (from an earlier
# install that symlinked into the repo) is converted to a real file in place.
seed_real_file() {
  local dst="$1"; shift
  if [ -L "$dst" ]; then
    local target; target="$(readlink -f "$dst" 2>/dev/null || true)"
    log "converting symlink $dst -> real file"
    if [ "$DRY_RUN" -eq 0 ]; then
      if [ -n "$target" ] && [ -f "$target" ]; then
        cp "$target" "$dst.tmp.$$" && rm -f "$dst" && mv "$dst.tmp.$$" "$dst"
      else
        rm -f "$dst"
      fi
    fi
  fi
  if [ -f "$dst" ] && [ ! -L "$dst" ]; then
    log "$(basename "$dst") present (leaving as-is)"
    return 0
  fi
  local src
  for src in "$@"; do
    [ -n "$src" ] && [ -f "$src" ] || continue
    log "seed $dst from $src"
    run cp "$src" "$dst"
    return 0
  done
  log "no source for $dst (skipping)"
  return 0
}

bootstrap_config() {
  log "docent config at $CONFIG_DIR"
  run mkdir -p "$CONFIG_DIR"

  if [ ! -f "$CONFIG_PATH" ]; then
    log "writing $CONFIG_PATH"
    if [ "$DRY_RUN" -eq 1 ]; then
      run printf '%s\n' "write daemon config $CONFIG_PATH"
    else
      cat >"$CONFIG_PATH" <<EOF
# docentd daemon settings (generated by install-docent-linux.sh).
port: $DOCENT_PORT
refreshSec: 30
wsmUrl: http://127.0.0.1:$WSM_PORT
configDir: $CONFIG_DIR
# Collector directives + optional ai live in $CONFIG_DIR/config.yaml
# Secrets (credential_refs) live in $CONFIG_DIR/.env
EOF
    fi
  else
    log "daemon config present at $CONFIG_PATH (leaving as-is)"
  fi

  seed_real_file "$CONFIG_DIR/config.yaml" "$SRC_CONFIG" "$ROOT/config/docent/config.yaml.example"

  seed_real_file "$CONFIG_DIR/.env" "$SRC_ENV"
  if [ ! -f "$CONFIG_DIR/.env" ] && [ "$DRY_RUN" -eq 0 ]; then
    touch "$CONFIG_DIR/.env"
  fi
  [ -f "$CONFIG_DIR/.env" ] && [ "$DRY_RUN" -eq 0 ] && chmod 600 "$CONFIG_DIR/.env"
  return 0
}

# configure_open_trigger picks the dashboard's open trigger and live-window
# poller. There is no default: if Cursor's CLI is on PATH (this box's `cursor`
# forwards to the local Cursor GUI over the Remote-SSH IPC socket) we set
# open_trigger.provider: cursor (clickable open/focus deep links) and append a
# cursor collector directive so live windows are listed via `cursor --status`.
# Otherwise both are left unset (no session column, no links). An existing
# open_trigger block is left untouched, so users can switch to wsm.
#
# NOTE: the cursor directive is appended as a list item under the seeded
# config.yaml's trailing `directives:` block, then open_trigger is appended as a
# top-level key. This assumes `directives:` is the last block (true for the
# seeded example).
configure_open_trigger() {
  local cfg="$CONFIG_DIR/config.yaml"
  [ -f "$cfg" ] || return 0
  if grep -Eq '^[[:space:]]*open_trigger:' "$cfg"; then
    log "open_trigger already set in config.yaml (leaving as-is)"
    return 0
  fi
  if command -v cursor >/dev/null 2>&1; then
    log "detected cursor — setting open_trigger.provider: cursor + cursor directive"
    if [ "$DRY_RUN" -eq 0 ]; then
      cat >>"$cfg" <<'EOF'

  # Live Cursor windows via `cursor --status` (added at install; Cursor CLI found).
  - id: local-cursor
    name: Cursor sessions
    collector: cursor
    enabled: true
    config:
      machine: local
    state:
      poll:
        on_request: true
        on_load: true

# Open trigger auto-detected at install (Cursor CLI found on PATH). Drives the
# dashboard's clickable open/focus deep links. Switch to `wsm` for reliable
# exact-window focus, or remove this block for no clickable links.
open_trigger:
  provider: cursor
EOF
    fi
  else
    log "no cursor on PATH — leaving open_trigger unset (no session column)"
  fi
}

bootstrap_config
configure_open_trigger

# --- docent IDE extension ----------------------------------------------------
# ide_user_dir maps an editor CLI to its Linux user-settings directory.
ide_user_dir() {
  case "$1" in
    cursor) printf '%s' "$HOME/.config/Cursor/User" ;;
    code)   printf '%s' "$HOME/.config/Code/User" ;;
  esac
}

write_ide_settings() {
  local editor="$1" dir file url token tmp
  dir="$(ide_user_dir "$editor")"
  file="$dir/settings.json"
  url="http://127.0.0.1:$DOCENT_PORT"
  token="${DOCENT_TOKEN:-}"
  if [ -z "$token" ] && [ -f "$CONFIG_DIR/.env" ]; then
    # `|| true`: a missing DOCENT_TOKEN is expected (the daemon token may live
    # in docentd.yaml instead), and under `set -euo pipefail` a no-match grep
    # would otherwise abort the whole install — leaving docentd stopped since
    # the service was already halted above.
    token="$(grep -E '^DOCENT_TOKEN=' "$CONFIG_DIR/.env" | tail -1 | cut -d= -f2- | tr -d '\r' || true)"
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
    run env DOCENT_NODE="$NODE" bash "$ROOT/scripts/build-extension.sh" >/dev/null \
      || { echo "  extension build failed; skipping" >&2; return 0; }
  fi
  for editor in cursor code; do
    command -v "$editor" >/dev/null 2>&1 || continue
    log "installing docent extension into $editor"
    run "$editor" --install-extension "$vsix" --force || echo "  $editor extension install failed" >&2
    write_ide_settings "$editor"
  done
}

# ide_server_dir maps an editor CLI to its Remote-SSH *server* data directory on
# this box (created when a client first connects over Remote-SSH).
ide_server_dir() {
  case "$1" in
    cursor) printf '%s' "$HOME/.cursor-server" ;;
    code)   printf '%s' "$HOME/.vscode-server" ;;
  esac
}

# seed_remote_machine_settings points the docent extension at the local docentd
# for Cursor/VS Code *Remote-SSH* windows. Such a window runs its extension host
# HERE (on the dev box), and reads machine-scoped settings from the server's
# data/Machine/settings.json — the "Remote [SSH: host]" tab — which overrides the
# client's User settings. Without this, the remote extension host inherits the
# client's docent.url (often an SSH alias like `desktop:39787` that resolves on
# the laptop but NOT here), so its session POSTs silently fail and remote windows
# never show up in docentd. docentd is always local to this box, so 127.0.0.1 is
# unconditionally correct here.
seed_remote_machine_settings() {
  local editor server dir file url token tmp
  url="http://127.0.0.1:$DOCENT_PORT"
  token="${DOCENT_TOKEN:-}"
  if [ -z "$token" ] && [ -f "$CONFIG_DIR/.env" ]; then
    # `|| true`: a missing DOCENT_TOKEN is expected (the daemon token may live
    # in docentd.yaml instead), and under `set -euo pipefail` a no-match grep
    # would otherwise abort the whole install — leaving docentd stopped since
    # the service was already halted above.
    token="$(grep -E '^DOCENT_TOKEN=' "$CONFIG_DIR/.env" | tail -1 | cut -d= -f2- | tr -d '\r' || true)"
  fi
  if ! command -v jq >/dev/null 2>&1; then
    echo "  jq not found; set docent.url in the Remote-SSH machine settings manually" >&2
    return 0
  fi
  for editor in cursor code; do
    server="$(ide_server_dir "$editor")"
    # Only seed servers that exist (i.e. you have connected here via Remote-SSH).
    [ -d "$server" ] || continue
    dir="$server/data/Machine"
    file="$dir/settings.json"
    run mkdir -p "$dir"
    if [ "$DRY_RUN" -eq 1 ]; then
      run printf '%s\n' "write docent.url/docent.token into $file (Remote-SSH machine settings)"
      continue
    fi
    [ -f "$file" ] || echo '{}' >"$file"
    tmp="$(mktemp)"
    jq --arg url "$url" --arg token "$token" \
      '. + {"docent.url": $url} + (if $token != "" then {"docent.token": $token} else {} end)' \
      "$file" >"$tmp" && mv "$tmp" "$file"
    log "wrote docent Remote-SSH machine settings to $file"
  done
}

configure_ide_extension
seed_remote_machine_settings

# --- Cursor agent-activity hook ----------------------------------------------
# The hook belongs on the machine where Cursor's *agent* runs, which for a
# Remote-SSH window is this box even though the GUI (and the UI-kind IDE
# extension) live on the client. Skipping it here is what let a hand-copied hook
# rot until it was posting to a route that no longer existed, silently costing
# all agent status while window lifecycle kept working. docent owns the merge so
# this needs no jq.
install_cursor_hooks() {
  if [ ! -d "$HOME/.cursor" ]; then
    log "no ~/.cursor on this host; skipping Cursor hook install"
    return 0
  fi
  log "installing Cursor agent-activity hook"
  run "$DOCENT_BIN" install-hooks || log "warning: hook install failed; run '$DOCENT_BIN install-hooks' manually"
}
install_cursor_hooks

# --- systemd --user service ---------------------------------------------------
if [ "$INSTALL_SYSTEMD" -eq 1 ]; then
  log "writing systemd unit $SERVICE_PATH"
  run mkdir -p "$SYSTEMD_DIR"
  if [ "$DRY_RUN" -eq 1 ]; then
    run printf '%s\n' "write $SERVICE_PATH"
  else
    cat >"$SERVICE_PATH" <<EOF
[Unit]
Description=docentd (developer activity dashboard + collectors)
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
# gh lives in /usr/bin, cursor-agent/git tooling in ~/.local/bin
Environment=PATH=%h/.local/bin:/usr/local/bin:/usr/bin:/bin
ExecStart=$DOCENTD_BIN -config $CONFIG_PATH -port $DOCENT_PORT
WorkingDirectory=$CONFIG_DIR
Restart=on-failure
RestartSec=3

[Install]
WantedBy=default.target
EOF
  fi

  log "enabling + (re)starting $SERVICE_NAME"
  run systemctl --user daemon-reload
  run systemctl --user enable "$SERVICE_NAME"
  # restart (not just start) so re-runs pick up unit/port changes
  run systemctl --user restart "$SERVICE_NAME"

  # Lingering keeps the systemd --user manager (and docentd with it) alive when
  # you have no active login session. Without it, logging out tears docentd down,
  # so time-based automations (e.g. a 05:00 standup) never fire while you're away.
  if [ "$ENABLE_LINGER" -eq 1 ]; then
    log "enabling linger so docentd keeps running (and scheduled automations fire) while logged out"
    if [ "$DRY_RUN" -eq 1 ]; then
      run loginctl enable-linger "$USER"
    elif ! loginctl enable-linger "$USER"; then
      log "warning: could not enable linger — docentd will only run while you're"
      log "         logged in, so scheduled automations are skipped when you log out."
      log "         Retry manually with: sudo loginctl enable-linger $USER"
    fi
  else
    log "skipping linger (--no-linger): docentd runs only while you have an active"
    log "  login session; scheduled automations are skipped when you're logged out."
  fi
fi

if [ "$RUN_BACKGROUND" -eq 1 ]; then
  start_docentd_background
fi

# --- Register with sup --------------------------------------------------------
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

# --- Doctor + health ----------------------------------------------------------
if [ "$DRY_RUN" -eq 0 ]; then
  log "running doctor"
  "$DOCENT_BIN" doctor -config "$CONFIG_PATH" || true

  if [ "$INSTALL_SYSTEMD" -eq 1 ]; then
    health_check "journalctl --user -u $SERVICE_NAME -n 50" || true
  elif [ "$RUN_BACKGROUND" -eq 1 ]; then
    health_check "tail -n 50 $LOG_PATH" || true
  fi
fi

cat <<EOF

Installed:
  docent       $DOCENT_BIN
  docentd      $DOCENTD_BIN
  config       $CONFIG_DIR/   (canonical, real files)
    docentd.yaml   daemon settings
    config.yaml    collector directives + optional ai
    .env           secrets (credential_refs)
  dashboard    http://127.0.0.1:$DOCENT_PORT/
EOF

if [ "$INSTALL_SYSTEMD" -eq 1 ]; then
  cat <<EOF
  service      $SERVICE_PATH

Manage:
  $DOCENT_BIN status
  $DOCENT_BIN restart
  $DOCENT_BIN stop
  journalctl --user -u $SERVICE_NAME -f
  loginctl show-user $USER -p Linger   # Linger=yes => runs even when logged out
EOF
elif [ "$RUN_BACKGROUND" -eq 1 ]; then
  cat <<EOF
  process      background (no systemd)   log: $LOG_PATH

docentd will NOT restart on its own after a reboot or container restart.
To start it automatically, add this to your container/workspace startup
script (e.g. a Coder template startup script or your dotfiles install script):

  $ROOT/scripts/install-docent-linux.sh --start-only

Manage:
  $DOCENT_BIN restart
  $DOCENT_BIN stop
  tail -f $LOG_PATH
EOF
fi

cat <<'EOF'

Sessions: open triggers and live-window polling are now separate. The installer
sets open_trigger.provider: cursor when the Cursor CLI is present (the default
here) so work items open/focus via cursor:// deep links, and adds a `cursor`
collector directive so the dashboard lists Cursor windows via `cursor --status`.
To use wsm instead (reliable exact-window focus), set open_trigger.provider: wsm
and declare a `wsm` directive in config.yaml; with neither set there is simply
no session column.
EOF
