# Manage only the docent mapping. The host service may serve other applications.
remove_docent_forward() {
  if ! command -v tunneld >/dev/null 2>&1; then
    if [ -f "${XDG_CONFIG_HOME:-$HOME/.config}/tunneld/forwards.d/docent.json" ]; then
      echo "Install tunneld to remove the existing docent forward." >&2
      return 1
    fi
    return 0
  fi
  local forwards
  forwards="$(tunneld list)" || return 1
  if printf '%s\n' "$forwards" | grep -q '^docent[[:space:]]'; then
    run tunneld remove docent
  fi
}

configure_docent_forward() {
  if [ "$INSTALL_LAUNCHD" -eq 0 ]; then
    return 0
  elif [ "$USE_TUNNEL" != 1 ]; then
    remove_docent_forward
  else
    run tunneld add docent --host "$SSH_HOST" --local "$DOCENT_PORT"
  fi
}
