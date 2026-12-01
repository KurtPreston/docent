package daemoncontrol

import (
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

// fakeSystem records what restarting would do instead of doing it.
type fakeSystem struct {
	os       string
	root     bool
	paths    map[string]bool
	outputs  map[string]string // "name args..." -> output; missing means the command fails
	errs     map[string]error  // optional explicit command errors paired with outputs
	procs    []process
	self     int
	dead     bool // started processes exit immediately
	procErr  error
	probeErr error

	ran     []string
	stopped []int
	started []Launch
}

func (f *fakeSystem) goos() string { return f.os }
func (f *fakeSystem) uid() int {
	if f.root {
		return 0
	}
	return 501
}
func (f *fakeSystem) pid() int                         { return f.self }
func (f *fakeSystem) exists(p string) bool             { return f.paths[p] }
func (f *fakeSystem) installed(p string) (bool, error) { return f.paths[p], nil }
func (f *fakeSystem) sleep(time.Duration)              {}
func (f *fakeSystem) alive(int) bool                   { return !f.dead }
func (f *fakeSystem) stop(pid int) error {
	f.stopped = append(f.stopped, pid)
	f.procs = nil
	return nil
}
func (f *fakeSystem) probe(Daemon) error            { return f.probeErr }
func (f *fakeSystem) processes() ([]process, error) { return f.procs, f.procErr }

func (f *fakeSystem) run(name string, args ...string) (string, error) {
	cmd := name + " " + strings.Join(args, " ")
	f.ran = append(f.ran, cmd)
	if cmd == "systemctl --user show --property=LoadState --value docentd.service" {
		if _, ok := f.outputs["systemctl --user show --property=ExecStart --value docentd.service"]; ok {
			return "loaded", nil
		}
		if _, ok := f.outputs["systemctl --user show --property=MainPID --value docentd.service"]; ok {
			return "loaded", nil
		}
		return "not-found", nil
	}
	if cmd == "systemctl --user show --property=ExecStart --value docentd.service" {
		if _, ok := f.outputs[cmd]; !ok {
			return "{ path=" + bin + " ; }", nil
		}
	}
	out, ok := f.outputs[cmd]
	if err, hasErr := f.errs[cmd]; hasErr {
		return out, err
	}
	if !ok {
		return "Could not find service", errors.New("exit status 1")
	}
	if strings.Contains(cmd, " start ") || strings.Contains(cmd, " restart ") || strings.Contains(cmd, " kickstart ") || strings.Contains(cmd, " bootstrap ") {
		if !strings.HasSuffix(cmd, TunnelLabel) {
			f.procs = []process{{PID: 4242, Exe: bin, Args: []string{bin}}}
			f.outputs["systemctl --user show --property=MainPID --value docentd.service"] = "4242"
			if strings.Contains(cmd, " system") {
				f.outputs["launchctl print system/com.docent.docentd"] = "program = " + bin + "\nstate = running\npid = 4242"
			} else {
				f.outputs["launchctl print gui/501/com.docent.docentd"] = "program = " + bin + "\nstate = running\npid = 4242"
			}
		}
	}
	if strings.Contains(cmd, " stop ") || strings.Contains(cmd, " bootout ") {
		f.procs = nil
		f.outputs["systemctl --user show --property=MainPID --value docentd.service"] = "0"
		if strings.Contains(cmd, " system/") {
			delete(f.outputs, "launchctl print system/com.docent.docentd")
		} else {
			delete(f.outputs, "launchctl print gui/501/com.docent.docentd")
		}
	}
	return out, nil
}

func (f *fakeSystem) start(l Launch) (int, error) {
	f.started = append(f.started, l)
	if !f.dead {
		f.procs = []process{{PID: 4242, Exe: l.Args[0], Args: l.Args, Dir: l.Dir, Env: l.Env, Stdout: l.LogPath}}
	}
	return 4242, nil
}

func useFake(t *testing.T, f *fakeSystem) {
	t.Helper()
	if f.paths == nil {
		f.paths = map[string]bool{}
	}
	f.paths[bin] = true
	if f.outputs == nil {
		f.outputs = map[string]string{}
	}
	old := sys
	sys = f
	t.Cleanup(func() { sys = old })
}

const bin = "/home/me/.local/bin/docentd"

func TestDetectActiveSystemdUnit(t *testing.T) {
	f := &fakeSystem{os: "linux"}
	useFake(t, f)
	f.paths[systemdRunDir] = true
	f.procs = []process{{PID: 13, Exe: bin, Args: []string{bin}}}
	f.outputs["systemctl --user show --property=MainPID --value docentd.service"] = "13\n"
	f.outputs["systemctl --user restart docentd.service"] = ""

	d, err := Detect(bin)
	if err != nil {
		t.Fatal(err)
	}
	if d.Manager != ManagerSystemd {
		t.Fatalf("Manager = %s, want systemd", d.Manager)
	}
	if err := d.Restart(io.Discard, false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(f.ran, "|"), "systemctl --user restart docentd.service") {
		t.Fatalf("ran %v", f.ran)
	}
}

func TestDetectIgnoresSystemctlShimWithoutSystemd(t *testing.T) {
	// A container's systemctl shim may exit 0, but /run/systemd/system is absent
	f := &fakeSystem{os: "linux"}
	useFake(t, f)
	f.outputs["systemctl --user is-active docentd.service"] = "active\n"

	if d, err := Detect(bin); err != nil || d.Manager != ManagerNone {
		t.Fatalf("Detect = %+v, %v; want none", d, err)
	}
}

func TestDetectLaunchAgentRestartsTunnelWhenUpdated(t *testing.T) {
	f := &fakeSystem{os: "darwin"}
	useFake(t, f)
	f.outputs["launchctl print gui/501/com.docent.docentd"] = "state = running\npid = 13\nprogram = " + bin
	f.procs = []process{{PID: 13, Exe: bin, Args: []string{bin}}}
	f.outputs["launchctl print gui/501/com.docent.docent-tunnel"] = "state = running\nprogram = /home/me/.local/bin/docent-tunnel"
	f.outputs["launchctl kickstart -k gui/501/com.docent.docentd"] = ""
	f.outputs["launchctl kickstart -k gui/501/com.docent.docent-tunnel"] = ""

	d, err := Detect(bin)
	if err != nil {
		t.Fatal(err)
	}
	if d.Manager != ManagerLaunchd || !d.TunnelAgent {
		t.Fatalf("Detect = %+v, want launchd with tunnel", d)
	}
	f.ran = nil
	if err := d.Restart(io.Discard, true); err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"launchctl kickstart -k gui/501/com.docent.docentd", "launchctl kickstart -k gui/501/com.docent.docent-tunnel"} {
		if !strings.Contains(strings.Join(f.ran, "|"), command) {
			t.Fatalf("missing %s in %v", command, f.ran)
		}
	}
}

func TestDetectBackgroundProcessAndRelaunch(t *testing.T) {
	f := &fakeSystem{os: "linux", self: 10}
	useFake(t, f)
	f.procs = []process{
		{PID: 10, Exe: bin, Args: []string{bin, "update"}},                 // this command
		{PID: 11, Exe: bin, Args: []string{bin, "doctor"}},                 // another one-shot command
		{PID: 12, Exe: "/usr/bin/other", Args: []string{"/usr/bin/other"}}, // unrelated
		{PID: 13, Exe: bin, Args: []string{"docentd", "-config", "/c/docentd.yaml", "-port", "39787"},
			Dir: "/c", Env: []string{"DOCENT_TOKEN=x"}, Stdout: "/c/docentd.log"},
	}

	d, err := Detect(bin)
	if err != nil {
		t.Fatal(err)
	}
	if d.Manager != ManagerProcess || len(d.PIDs) != 1 || d.PIDs[0] != 13 {
		t.Fatalf("Detect = %+v, want process pid 13", d)
	}
	if err := d.Restart(io.Discard, false); err != nil {
		t.Fatal(err)
	}

	// It stops the daemon and relaunches the same command line, dir, env, and log
	if len(f.stopped) != 1 || f.stopped[0] != 13 {
		t.Fatalf("stopped %v, want [13]", f.stopped)
	}
	l := f.started[0]
	if got := strings.Join(l.Args, " "); got != bin+" -config /c/docentd.yaml -port 39787" {
		t.Fatalf("relaunched %q", got)
	}
	if l.Dir != "/c" || l.LogPath != "/c/docentd.log" || len(l.Env) != 1 {
		t.Fatalf("relaunch = %+v", l)
	}
}

func TestRelaunchReportsAnImmediateExit(t *testing.T) {
	f := &fakeSystem{os: "linux", dead: true}
	useFake(t, f)
	d := Daemon{Manager: ManagerProcess, PIDs: []int{13}, Launch: Launch{Args: []string{bin}, LogPath: "/c/docentd.log"}}
	err := d.Restart(io.Discard, false)
	if err == nil || !strings.Contains(err.Error(), "exited right after starting") {
		t.Fatalf("Restart error = %v", err)
	}
}

func TestStartPrefersAnInstalledService(t *testing.T) {
	f := &fakeSystem{os: "linux"}
	useFake(t, f)
	f.paths[systemdRunDir] = true
	f.paths["/home/me/.config/systemd/user/docentd.service"] = true
	f.outputs["systemctl --user start docentd.service"] = ""
	f.outputs["systemctl --user show --property=MainPID --value docentd.service"] = "0"
	f.outputs["systemctl --user show --property=ExecStart --value docentd.service"] = "{ path=" + bin + " ; argv[]=" + bin + " ; }"

	if err := Start(io.Discard, StartOptions{Binary: bin, ConfigDir: "/c", Home: "/home/me"}); err != nil {
		t.Fatal(err)
	}
	if len(f.started) != 0 || !strings.Contains(strings.Join(f.ran, "|"), "systemctl --user start docentd.service") {
		t.Fatalf("ran %v, started %v", f.ran, f.started)
	}

}

func TestDetectDoesNotStartStoppedOrUnrelatedLaunchAgents(t *testing.T) {
	for _, output := range []string{
		"state = not running\nprogram = " + bin,
		"state = running\nprogram = /other/docentd",
	} {
		t.Run(output, func(t *testing.T) {
			f := &fakeSystem{os: "darwin"}
			useFake(t, f)
			f.outputs["launchctl print gui/501/com.docent.docentd"] = output
			d, err := Detect(bin)
			if strings.Contains(output, "/other/") {
				if err == nil {
					t.Fatal("unrelated LaunchAgent not rejected")
				}
				return
			}
			if err != nil || d.Manager != ManagerNone {
				t.Fatalf("Detect = %+v, %v; want none", d, err)
			}
		})
	}
}

func TestDetectDoesNotRestartUnrelatedSystemdService(t *testing.T) {
	f := &fakeSystem{os: "linux", paths: map[string]bool{systemdRunDir: true}}
	useFake(t, f)
	f.outputs["systemctl --user show --property=MainPID --value docentd.service"] = "99"
	f.procs = []process{{PID: 13, Exe: bin, Args: []string{bin}}}
	d, err := Detect(bin)
	if err == nil {
		t.Fatalf("Detect = %+v; should refuse an unrelated service", d)
	}
}

func TestDetectRefusesUnsafeRelaunch(t *testing.T) {
	p := process{PID: 13, Exe: bin, Args: []string{bin}}
	tests := []struct {
		name string
		fake fakeSystem
	}{
		{"enumeration failure", fakeSystem{os: "linux", procErr: errors.New("unreadable")}},
		{"multiple instances", fakeSystem{os: "linux", procs: []process{p, {PID: 14, Exe: bin, Args: []string{bin}}}}},
		{"macOS plain process", fakeSystem{os: "darwin", procs: []process{p}}},
		{"incomplete metadata", fakeSystem{os: "linux", procs: []process{{PID: 13, Exe: bin, Args: []string{bin}, LaunchError: errors.New("environ unreadable")}}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			useFake(t, &tt.fake)
			if _, err := Detect(bin); err == nil || !strings.Contains(err.Error(), "--restart=never") {
				t.Fatalf("Detect error = %v", err)
			}
		})
	}
}

func TestStartLoadedButStoppedLaunchAgent(t *testing.T) {
	f := &fakeSystem{os: "darwin"}
	useFake(t, f)
	plist := "/home/me/Library/LaunchAgents/com.docent.docentd.plist"
	f.paths[plist] = true
	f.outputs["plutil -extract ProgramArguments.0 raw -o - "+plist] = bin
	f.outputs["launchctl print gui/501/com.docent.docentd"] = "state = not running\nprogram = " + bin
	f.outputs["launchctl kickstart gui/501/com.docent.docentd"] = ""
	if err := Start(io.Discard, StartOptions{Binary: bin, Home: "/home/me"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(f.ran, "|"), "launchctl kickstart gui/501/com.docent.docentd") {
		t.Fatalf("commands = %v", f.ran)
	}
}

func TestStartRejectsUnrelatedService(t *testing.T) {
	f := &fakeSystem{os: "linux"}
	useFake(t, f)
	f.paths[systemdRunDir] = true
	f.paths["/home/me/.config/systemd/user/docentd.service"] = true
	f.outputs["systemctl --user show --property=ExecStart --value docentd.service"] = "{ path=/other/docentd ; }"
	if err := Start(io.Discard, StartOptions{Binary: bin, Home: "/home/me"}); err == nil {
		t.Fatal("started unrelated service")
	}
}

func TestStartFallsBackToABackgroundProcess(t *testing.T) {
	f := &fakeSystem{os: "linux"}
	useFake(t, f)

	if err := Start(io.Discard, StartOptions{Binary: bin, ConfigDir: "/c", Home: "/home/me"}); err != nil {
		t.Fatal(err)
	}
	l := f.started[0]
	if got := strings.Join(l.Args, " "); got != bin+" -config /c/docentd.yaml" || l.Dir != "/c" || l.LogPath != "/c/docentd.log" {
		t.Fatalf("started %+v", l)
	}
}

func TestInspectLaunchdWithoutGUIDomain(t *testing.T) {
	const printCmd = "launchctl print gui/501/com.docent.docentd"
	const plist = "/home/me/Library/LaunchAgents/com.docent.docentd.plist"

	// Unavailable GUI login domain errors should be treated as unloaded
	for _, tc := range []struct {
		name string
		out  string
		err  error
	}{
		{
			name: "domain action unsupported (125)",
			out:  "Could not print domain: 125: Domain does not support specified action",
			err:  errors.New("exit status 125"),
		},
		{
			name: "domain missing (112)",
			out:  "Bad request.\nCould not find domain for user gui: 501",
			err:  errors.New("exit status 112"),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeSystem{
				os:      "darwin",
				paths:   map[string]bool{plist: true},
				outputs: map[string]string{printCmd: tc.out, "plutil -extract ProgramArguments.0 raw -o - " + plist: bin},
				errs:    map[string]error{printCmd: tc.err},
			}
			useFake(t, f)

			d, err := inspect(StartOptions{Binary: bin, Home: "/home/me"})
			if err != nil || d.Running || d.Manager != ManagerLaunchd {
				t.Fatalf("inspect = %+v, %v; want stopped launchd", d, err)
			}
			// Without a running daemon, Detect succeeds with ManagerNone
			f.paths[plist] = false
			if d, err := Detect(bin); err != nil || d.Manager != ManagerNone {
				t.Fatalf("Detect = %+v, %v; want none", d, err)
			}
		})
	}

	// Running unmanaged process still conflicts with an installed plist
	t.Run("running process conflicts with plist", func(t *testing.T) {
		f := &fakeSystem{
			os:      "darwin",
			paths:   map[string]bool{plist: true},
			procs:   []process{{PID: 13, Exe: bin, Args: []string{bin}}},
			outputs: map[string]string{printCmd: "Could not print domain: 125: Domain does not support specified action", "plutil -extract ProgramArguments.0 raw -o - " + plist: bin},
			errs:    map[string]error{printCmd: errors.New("exit status 125")},
		}
		useFake(t, f)
		if _, err := inspect(StartOptions{Binary: bin, Home: "/home/me"}); err == nil {
			t.Fatal("expected conflict between running process and installed plist")
		}
	})

	// Unexpected launchctl errors are still surfaced
	t.Run("unexpected error fails", func(t *testing.T) {
		f := &fakeSystem{
			os:      "darwin",
			outputs: map[string]string{printCmd: "permission denied"},
			errs:    map[string]error{printCmd: errors.New("exit status 1")},
		}
		useFake(t, f)
		if _, err := Inspect(bin); err == nil || !strings.Contains(err.Error(), "cannot inspect LaunchAgent") {
			t.Fatalf("Inspect error = %v; want launchd inspect failure", err)
		}
	})
}
