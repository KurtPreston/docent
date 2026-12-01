package daemoncontrol

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Detect preflights an update restart without requiring one for a stopped daemon.
func Detect(binary string) (Daemon, error) {
	d, err := Inspect(binary)
	if err != nil {
		return d, err
	}
	if !d.Running {
		d.Manager = ManagerNone
		return d, nil
	}
	return d, d.restartable()
}

// Inspect is read-only and does not require recoverable relaunch metadata.
func Inspect(binary string) (Daemon, error) {
	return inspect(StartOptions{Binary: binary})
}

func inspect(opts StartOptions) (Daemon, error) {
	d := Daemon{Binary: opts.Binary, Manager: ManagerNone}
	if sys.goos() != "linux" && sys.goos() != "darwin" {
		return d, fmt.Errorf("local daemon lifecycle is unsupported on %s", sys.goos())
	}
	var err error
	d.Installed, err = sys.installed(opts.Binary)
	if err != nil {
		return d, fmt.Errorf("inspect daemon executable: %w", err)
	}
	procs, err := sys.processes()
	if err != nil {
		return d, fmt.Errorf("cannot inspect running daemons: %w; use --restart=never for updates", err)
	}
	for _, p := range procs {
		if p.PID == sys.pid() || !sameFile(p.Exe, opts.Binary) || len(p.Args) == 0 || isSubcommand(p.Args) {
			continue
		}
		d.PIDs = append(d.PIDs, p.PID)
		d.Launch = Launch{Args: append([]string{opts.Binary}, p.Args[1:]...), Dir: p.Dir, Env: p.Env, LogPath: p.Stdout}
		d.launchError = p.LaunchError
	}
	if len(d.PIDs) > 1 {
		return d, fmt.Errorf("multiple daemons use %s; refuse ambiguous control; use --restart=never for updates", opts.Binary)
	}
	if len(d.PIDs) == 1 {
		d.Running, d.Manager = true, ManagerProcess
	}
	if sys.goos() == "linux" && sys.exists(systemdRunDir) {
		return inspectSystemd(d)
	}
	if sys.goos() == "darwin" {
		return inspectLaunchd(d, opts.Home)
	}
	return d, nil
}

func inspectSystemd(d Daemon) (Daemon, error) {
	state, err := sys.run("systemctl", "--user", "show", "--property=LoadState", "--value", SystemdUnit)
	if trimmed(state) == "not-found" {
		return d, nil
	}
	if err != nil {
		return d, fmt.Errorf("cannot inspect user service: %w: %s", err, trimmed(state))
	}
	if err := checkSystemdBinary(d.Binary); err != nil {
		return d, err
	}
	pidText, err := sys.run("systemctl", "--user", "show", "--property=MainPID", "--value", SystemdUnit)
	if err != nil {
		return d, fmt.Errorf("cannot inspect service pid: %w", err)
	}
	pid, err := strconv.Atoi(trimmed(pidText))
	if err != nil || pid < 0 {
		return d, fmt.Errorf("invalid service pid %q", trimmed(pidText))
	}
	if d.Running && d.PIDs[0] != pid {
		return d, fmt.Errorf("matching daemon is not owned by %s; refuse ambiguous control", SystemdUnit)
	}
	if pid > 0 && !d.Running {
		return d, fmt.Errorf("service pid %d does not identify this installation", pid)
	}
	d.Manager, d.loaded = ManagerSystemd, true
	return d, nil
}

type launchdEntry struct {
	domain   string
	plist    string
	kind     string
	loaded   bool
	hasPlist bool
}

func (e launchdEntry) present() bool {
	return e.loaded || e.hasPlist
}

func inspectLaunchd(d Daemon, home string) (Daemon, error) {
	if home == "" {
		var err error
		home, err = os.UserHomeDir()
		if err != nil {
			return d, err
		}
	}

	// Inspect both system LaunchDaemon and user LaunchAgent installations
	daemonEntry, err := inspectLaunchdEntry(d, launchdEntry{
		domain: launchdSystemDomain,
		plist:  launchDaemonPlist,
		kind:   "LaunchDaemon",
	})
	if err != nil {
		return d, err
	}
	agentEntry, err := inspectLaunchdEntry(d, launchdEntry{
		domain: launchdGUIDomain(),
		plist:  filepath.Join(home, "Library", "LaunchAgents", LaunchdLabel+".plist"),
		kind:   "LaunchAgent",
	})
	if err != nil {
		return d, err
	}
	if daemonEntry.present() && agentEntry.present() {
		return d, fmt.Errorf("both LaunchDaemon and LaunchAgent are installed for %s; remove one before managing the daemon", LaunchdLabel)
	}

	// Select whichever launchd service is present
	found := agentEntry
	if daemonEntry.present() {
		found = daemonEntry
	}
	if !found.present() {
		return d, nil
	}
	if !found.loaded && d.Manager == ManagerProcess {
		return d, fmt.Errorf("unmanaged daemon and installed %s conflict", found.kind)
	}
	d.Manager = ManagerLaunchd
	d.loaded = found.loaded
	d.plist = found.plist
	d.launchdDomain = found.domain
	if found.loaded && found.domain != launchdSystemDomain {
		tunnel, terr := sys.run("launchctl", "print", launchdTarget(TunnelLabel))
		d.TunnelAgent = terr == nil && serviceValue(tunnel, "state") == "running" &&
			sameFile(serviceValue(tunnel, "program"), filepath.Join(filepath.Dir(d.Binary), "docent-tunnel"))
	}
	return d, nil
}

// inspectLaunchdEntry checks whether a LaunchDaemon or LaunchAgent is loaded or
// installed on disk and verifies its executable matches d.Binary.
func inspectLaunchdEntry(d Daemon, entry launchdEntry) (launchdEntry, error) {
	out, err := sys.run("launchctl", "print", launchdServiceTarget(entry.domain, LaunchdLabel))
	if err == nil {
		if !sameFile(serviceValue(out, "program"), d.Binary) {
			return entry, fmt.Errorf("%s %s belongs to a different installation", entry.kind, LaunchdLabel)
		}
		pid, _ := strconv.Atoi(serviceValue(out, "pid"))
		if d.Running && d.PIDs[0] != pid {
			return entry, fmt.Errorf("matching daemon is not owned by %s; refuse ambiguous control", LaunchdLabel)
		}
		if serviceValue(out, "state") == "running" && (!d.Running || pid <= 0) {
			return entry, fmt.Errorf("%s running pid does not identify this installation", entry.kind)
		}
		entry.loaded = true
	} else if !isLaunchdNotLoaded(out) {
		return entry, fmt.Errorf("cannot inspect %s: %w: %s", entry.kind, err, trimmed(out))
	}
	if sys.exists(entry.plist) {
		program, err := sys.run("plutil", "-extract", "ProgramArguments.0", "raw", "-o", "-", entry.plist)
		if err != nil || !sameFile(trimmed(program), d.Binary) {
			return entry, fmt.Errorf("cannot use %s: executable does not match %s", entry.plist, d.Binary)
		}
		entry.hasPlist = true
	}
	return entry, nil
}

// isLaunchdNotLoaded reports whether launchctl print failed because the service
// is unloaded or the user's GUI login domain is unavailable (such as over SSH
// without an active graphical session).
func isLaunchdNotLoaded(out string) bool {
	lower := strings.ToLower(out)
	return strings.Contains(lower, "could not find service") ||
		strings.Contains(lower, "could not find domain") ||
		strings.Contains(lower, "domain does not support specified action")
}
