//go:build !windows

package selfupdate

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// runInstallerHelper exercises the sourced Bash helper without invoking any
// installer service commands or touching the host's configuration.
func runInstallerHelper(t *testing.T, script string) string {
	t.Helper()
	helper, err := filepath.Abs("../../scripts/lib/release.sh")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "-c", `
set -euo pipefail
log() { printf '%s\n' "$*"; }
run() { "$@"; }
DRY_RUN=0
. "$HELPER"
`+script)
	cmd.Env = append(os.Environ(),
		"HELPER="+helper, "DOCENT_REPO="+testRepo,
		"DOCENT_DOWNLOAD_BASE="+defaultDownloadBase, "BINDIR="+t.TempDir())
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("helper failed: %v\n%s", err, out)
	}
	return string(out)
}

func TestInstallerHelperInstallsVerifiedRelease(t *testing.T) {
	newReleaseServer(t, fullRelease("v0.2.0"))
	runInstallerHelper(t, `
docent_release_fetch "" || exit 1
[ "$DOCENT_RELEASE_TAG" = v0.2.0 ]
docent_release_install "$BINDIR" docent docentd docent-tunnel || exit 1
[ "$(cat "$BINDIR/docent")" = new-cli ]
[ "$(cat "$BINDIR/docentd")" = new-docentd ]
[ -x "$BINDIR/docent-tunnel" ]
`)
}

func TestInstallerHelperRejectsIncompleteReleasesAndRetries(t *testing.T) {
	for _, mode := range []string{"missing manifest", "missing checksum", "wrong checksum", "missing binary", "missing CLI"} {
		t.Run(mode, func(t *testing.T) {
			rel := fullRelease("v0.2.0")
			switch mode {
			case "missing manifest":
				rel.noChecksums = true
			case "missing checksum":
				rel.checksums = func([]byte) string { return "" }
			case "wrong checksum":
				rel.checksums = func([]byte) string { return strings.Repeat("0", 64) + "  " + AssetName() }
			case "missing binary":
				delete(rel.files, "docent-setup")
			case "missing CLI":
				delete(rel.files, "docent")
			}
			newReleaseServer(t, rel)
			runInstallerHelper(t, `
for attempt in 1 2; do
  if docent_release_fetch v0.2.0; then
    echo "invalid release accepted on attempt $attempt" >&2
    exit 1
  fi
  [ -z "$DOCENT_RELEASE_TAG" ]
done
`)
		})
	}
}

func TestInstallerHelperRequiresHashTool(t *testing.T) {
	newReleaseServer(t, fullRelease("v0.2.0"))
	runInstallerHelper(t, `
_rel_sha256() { return 1; }
if docent_release_fetch v0.2.0; then exit 1; fi
[ -z "$DOCENT_RELEASE_TAG" ]
`)
}

func TestInstallerHelperPropagatesInstallFailures(t *testing.T) {
	for _, command := range []string{"cp", "chmod", "mv"} {
		t.Run(command, func(t *testing.T) {
			newReleaseServer(t, fullRelease("v0.2.0"))
			runInstallerHelper(t, `
docent_release_fetch v0.2.0 || exit 1
printf old > "$BINDIR/docentd"
`+command+`() { return 1; }
if docent_release_install "$BINDIR" docentd; then
  echo "installation failure was ignored" >&2
  exit 1
fi
[ "$(cat "$BINDIR/docentd")" = old ]
[ "$(find "$BINDIR" -name '.docentd.*' | wc -l | tr -d ' ')" = 0 ]
`)
		})
	}

}

func TestMacInstallerSelectsLocalOrClientBinaries(t *testing.T) {
	for _, tt := range []struct {
		mode   string
		tunnel int
	}{
		{"local", 0}, {"remote", 0}, {"remote", 1},
	} {
		t.Run(fmt.Sprintf("%s-%d", tt.mode, tt.tunnel), func(t *testing.T) {
			newReleaseServer(t, fullRelease("v0.2.0"))
			runInstallerHelper(t, fmt.Sprintf(`
	DOCENTD_MODE=%s
	USE_TUNNEL=%d
	FROM_SOURCE=0
	SKIP_BUILD=0
	RELEASE_TAG=v0.2.0
	BIN_DIR="$BINDIR"
	stop_previous_docent_services() { :; }
	. "$(dirname "$HELPER")/macos-install-binaries.sh"
	[ "$(cat "$BINDIR/docent")" = new-cli ]
	if [ "$DOCENTD_MODE" = local ]; then
	  [ "$(cat "$BINDIR/docentd")" = new-docentd ]
	else
	  [ ! -e "$BINDIR/docentd" ]
	fi
	[ ! -e "$BINDIR/docent-tunnel" ]
	`, tt.mode, tt.tunnel))
		})
	}

}

func TestMacForwardOwnership(t *testing.T) {
	out := runInstallerHelper(t, `
	. "$(dirname "$HELPER")/macos-forward.sh"
	tunneld() {
	  if [ "$1" = list ]; then
	    printf 'docent-other\tlab\t9000 -> 9000\n%s\n' "$entry"
	  else
	    echo "$*"
	  fi
	}
	SSH_HOST=lab DOCENT_PORT=8000 USE_TUNNEL=1 INSTALL_LAUNCHD=1
	configure_docent_forward
	USE_TUNNEL=0 entry=""
	configure_docent_forward
	entry="docent lab 8000 -> 8000"
	configure_docent_forward
	INSTALL_LAUNCHD=0
	configure_docent_forward
	tunneld() { return 7; }
	if remove_docent_forward; then exit 1; fi
	`)
	if out != "add docent --host lab --local 8000\nremove docent\n" {
		t.Fatalf("unexpected tunneld commands: %s", out)
	}
}
