package daemoncontrol

import (
	"errors"
	"io"
	"strings"
	"testing"
)

func TestStopSystemdThroughManager(t *testing.T) {
	f := &fakeSystem{os: "linux", paths: map[string]bool{systemdRunDir: true},
		procs: []process{{PID: 13, Exe: bin, Args: []string{bin}}}}
	useFake(t, f)
	f.outputs["systemctl --user show --property=MainPID --value docentd.service"] = "13"
	f.outputs["systemctl --user stop docentd.service"] = ""
	if err := Stop(io.Discard, bin); err != nil {
		t.Fatal(err)
	}
	if len(f.stopped) != 0 || !strings.Contains(strings.Join(f.ran, "|"), "systemctl --user stop") {
		t.Fatalf("bypassed manager: %v", f.ran)
	}
}

func TestStartUnloadedLaunchAgent(t *testing.T) {
	f := &fakeSystem{os: "darwin"}
	useFake(t, f)
	plist := "/home/me/Library/LaunchAgents/com.docent.docentd.plist"
	f.paths[plist] = true
	f.outputs["plutil -extract ProgramArguments.0 raw -o - "+plist] = bin
	f.outputs["launchctl bootstrap gui/501 "+plist] = ""
	if err := Start(io.Discard, StartOptions{Binary: bin, Home: "/home/me"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(f.ran, "|"), "launchctl bootstrap gui/501 "+plist) {
		t.Fatal("retained plist was not bootstrapped")
	}
}

func TestManagerFailureNeverFallsBackToAProcess(t *testing.T) {
	f := &fakeSystem{os: "linux", paths: map[string]bool{systemdRunDir: true}}
	useFake(t, f)
	f.outputs["systemctl --user show --property=MainPID --value docentd.service"] = "0"
	if err := Start(io.Discard, StartOptions{Binary: bin}); err == nil {
		t.Fatal("failed service command reported success")
	}
	if len(f.started) != 0 {
		t.Fatal("started a duplicate unmanaged daemon")
	}
}

func TestManagedOverrideRejectedBeforeStart(t *testing.T) {
	f := &fakeSystem{os: "linux", paths: map[string]bool{systemdRunDir: true}}
	useFake(t, f)
	f.outputs["systemctl --user show --property=MainPID --value docentd.service"] = "0"
	if err := Start(io.Discard, StartOptions{Binary: bin, ConfigOverride: true}); err == nil {
		t.Fatal("managed config override accepted")
	}
	if strings.Contains(strings.Join(f.ran, "|"), "systemctl --user start ") {
		t.Fatal("started before validating override")
	}
}

func TestLaunchDaemonRequiresRootForMutations(t *testing.T) {
	t.Run("start unloaded as non-root suggests sudo bootstrap", func(t *testing.T) {
		f := &fakeSystem{os: "darwin", paths: map[string]bool{launchDaemonPlist: true}}
		useFake(t, f)
		f.outputs["plutil -extract ProgramArguments.0 raw -o - "+launchDaemonPlist] = bin
		err := Start(io.Discard, StartOptions{Binary: bin, Home: "/home/me"})
		if err == nil || !strings.Contains(err.Error(), "sudo launchctl bootstrap system "+launchDaemonPlist) {
			t.Fatalf("Start error = %v; want sudo bootstrap hint", err)
		}
		if strings.Contains(strings.Join(f.ran, "|"), "launchctl bootstrap") {
			t.Fatalf("ran launchctl bootstrap without root: %v", f.ran)
		}
	})

	t.Run("stop and detect running as non-root suggest sudo", func(t *testing.T) {
		f := &fakeSystem{
			os:    "darwin",
			paths: map[string]bool{launchDaemonPlist: true},
			procs: []process{{PID: 13, Exe: bin, Args: []string{bin}}},
		}
		useFake(t, f)
		f.outputs["launchctl print system/com.docent.docentd"] = "state = running\npid = 13\nprogram = " + bin
		f.outputs["plutil -extract ProgramArguments.0 raw -o - "+launchDaemonPlist] = bin

		// Read-only Inspect works without root
		d, err := Inspect(bin)
		if err != nil || !d.Running || d.Manager != ManagerLaunchd || d.launchdDomain != launchdSystemDomain {
			t.Fatalf("Inspect = %+v, %v; want running system launchd", d, err)
		}

		// Detect (used by docent update) fails fast with sudo kickstart + --restart=never hint
		if _, err := Detect(bin); err == nil || !strings.Contains(err.Error(), "sudo launchctl kickstart -k system/com.docent.docentd") || !strings.Contains(err.Error(), "--restart=never") {
			t.Fatalf("Detect error = %v", err)
		}

		// Stop fails with sudo bootout hint
		if err := Stop(io.Discard, bin); err == nil || !strings.Contains(err.Error(), "sudo launchctl bootout system/com.docent.docentd") {
			t.Fatalf("Stop error = %v", err)
		}
	})
}

func TestLaunchDaemonLifecycleAsRoot(t *testing.T) {
	f := &fakeSystem{os: "darwin", root: true, paths: map[string]bool{launchDaemonPlist: true}}
	useFake(t, f)
	f.outputs["plutil -extract ProgramArguments.0 raw -o - "+launchDaemonPlist] = bin
	f.outputs["launchctl bootstrap system "+launchDaemonPlist] = ""
	f.outputs["launchctl kickstart -k system/com.docent.docentd"] = ""
	f.outputs["launchctl bootout system/com.docent.docentd"] = ""

	// Start bootstraps the system LaunchDaemon
	if err := Start(io.Discard, StartOptions{Binary: bin, Home: "/var/root"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if !strings.Contains(strings.Join(f.ran, "|"), "launchctl bootstrap system "+launchDaemonPlist) {
		t.Fatalf("Start commands = %v", f.ran)
	}

	// Restart kickstarts the system LaunchDaemon
	f.ran = nil
	if err := Restart(io.Discard, StartOptions{Binary: bin, Home: "/var/root"}); err != nil {
		t.Fatalf("Restart: %v", err)
	}
	if !strings.Contains(strings.Join(f.ran, "|"), "launchctl kickstart -k system/com.docent.docentd") {
		t.Fatalf("Restart commands = %v", f.ran)
	}

	// Stop boots out the system LaunchDaemon
	f.ran = nil
	if err := Stop(io.Discard, bin); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if !strings.Contains(strings.Join(f.ran, "|"), "launchctl bootout system/com.docent.docentd") {
		t.Fatalf("Stop commands = %v", f.ran)
	}
}

func TestInspectRejectsBothLaunchDaemonAndLaunchAgent(t *testing.T) {
	agentPlist := "/home/me/Library/LaunchAgents/com.docent.docentd.plist"
	f := &fakeSystem{
		os:    "darwin",
		paths: map[string]bool{launchDaemonPlist: true, agentPlist: true},
	}
	useFake(t, f)
	f.outputs["plutil -extract ProgramArguments.0 raw -o - "+launchDaemonPlist] = bin
	f.outputs["plutil -extract ProgramArguments.0 raw -o - "+agentPlist] = bin

	if _, err := inspect(StartOptions{Binary: bin, Home: "/home/me"}); err == nil || !strings.Contains(err.Error(), "both LaunchDaemon and LaunchAgent") {
		t.Fatalf("inspect error = %v; want conflict error", err)
	}
}

func TestStartLaunchAgentWithoutGUIDomainHintsLaunchDaemon(t *testing.T) {
	agentPlist := "/home/me/Library/LaunchAgents/com.docent.docentd.plist"
	bootstrapCmd := "launchctl bootstrap gui/501 " + agentPlist
	f := &fakeSystem{
		os:    "darwin",
		paths: map[string]bool{agentPlist: true},
		outputs: map[string]string{
			"plutil -extract ProgramArguments.0 raw -o - " + agentPlist: bin,
			bootstrapCmd: "Bootstrap failed: 125: Domain does not support specified action",
		},
		errs: map[string]error{bootstrapCmd: errors.New("exit status 125")},
	}
	useFake(t, f)
	err := Start(io.Discard, StartOptions{Binary: bin, Home: "/home/me"})
	if err == nil || !strings.Contains(err.Error(), "--launch-daemon") {
		t.Fatalf("Start error = %v; want --launch-daemon hint", err)
	}
}
