package agent

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/omacom/omarchy-maclab/internal/api"
)

type abProvisionStatus struct {
	OK    bool   `json:"ok"`
	User  string `json:"user,omitempty"`
	Error string `json:"error,omitempty"`
}

// RunABDeadline runs early on Slot B (maclab-ab-deadline.service). It opens
// the hardware watchdog (/dev/watchdog0) and feeds it while PID 1 answers up
// to the run's hard deadline, then forces a reboot back to Slot A if the test
// runner has not already rebooted.
func RunABDeadline(ctx context.Context, specPath string) error {
	spec, err := loadABRunSpec(specPath)
	if err != nil {
		spec = &ABRunSpec{RunDeadlineSec: defaultABRunDeadlineSec}
	}
	deadline := time.Duration(spec.RunDeadlineSec) * time.Second
	if deadline <= 0 {
		deadline = defaultABRunDeadlineSec * time.Second
	}

	sys := &Linux{WorkDir: abSlotBStateDir}
	var wd *labWatchdog
	wdCtx, wdCancel := context.WithCancel(ctx)
	defer wdCancel()

	// Keep trying to open /dev/watchdog0 until the deadline or cancellation so
	// apple_wdt is picked up even if it probes later than 30s into first boot.
	// Note: watchdog.open_timeout only protects once apple_wdt probes; earlier
	// Stage 2 or pre-driver hangs require an oobd hard reset or manual power cycle.
	go func() {
		var w ioWriterCloser
		for {
			if wdCtx.Err() != nil {
				return
			}
			f, oerr := sys.OpenWatchdog()
			if oerr == nil {
				if c, ok := f.(ioWriterCloser); ok {
					w = c
				}
				wd = newLabWatchdog(f, time.Now)
				done := wd.test(time.Now(), deadline)
				defer done()
				go wd.watchPID1(wdCtx, sys.PingInit)
				wd.feed(wdCtx)
				if w != nil {
					_ = w.Close()
				}
				return
			}
			select {
			case <-wdCtx.Done():
				return
			case <-time.After(time.Second):
			}
		}
	}()

	timer := time.NewTimer(deadline)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		_ = os.MkdirAll(abSlotBLogDir, 0o755)
		msg := fmt.Sprintf("maclab-ab-deadline: Slot B run %s exceeded %s ceiling at %s; forcing reboot to Slot A\n",
			spec.RunID, deadline, time.Now().UTC().Format(time.RFC3339))
		_ = os.WriteFile(filepath.Join(abSlotBLogDir, "deadline.txt"), []byte(msg), 0o644)
		_ = exec.Command("sync").Run()
		_ = exec.Command("systemctl", "reboot", "--force").Run()
		return nil
	}
}

type ioWriterCloser interface {
	Write([]byte) (int, error)
	Close() error
}

// RunABProvision runs on Slot B after omarchy-mac-first-boot.service and
// before display-manager.service. It creates the disposable `labtest` user,
// runs Omarchy's user finalization step, configures SDDM autologin, and turns
// on Omarchy stay-awake so GUI tests find an unlocked Wayland session.
func RunABProvision(ctx context.Context, specPath string) error {
	spec, err := loadABRunSpec(specPath)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(abSlotBLogDir, 0o755); err != nil {
		return err
	}
	logPath := filepath.Join(abSlotBLogDir, "provision.log")
	logf, _ := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if logf != nil {
		defer logf.Close()
	}
	say := func(format string, args ...any) {
		line := fmt.Sprintf("[%s] "+format+"\n", append([]any{time.Now().UTC().Format(time.RFC3339)}, args...)...)
		if logf != nil {
			_, _ = logf.WriteString(line)
		}
	}

	if spec.NoGUI {
		say("no_gui=true: skipping disposable GUI user provisioning")
		writeProvisionStatus(abProvisionStatus{OK: true})
		return nil
	}

	if err := provisionDisposableGUIUser(ctx, abSlotBUser, say); err != nil {
		say("ERROR: %v", err)
		writeProvisionStatus(abProvisionStatus{OK: false, User: abSlotBUser, Error: err.Error()})
		// Exit 0 so maclab-ab-runner.service still runs, records ProvisionError
		// into result.json, and reboots cleanly back to Slot A.
		return nil
	}
	say("disposable GUI user %s provisioned and autologin configured", abSlotBUser)
	writeProvisionStatus(abProvisionStatus{OK: true, User: abSlotBUser})
	return nil
}

func provisionDisposableGUIUser(ctx context.Context, username string, say func(string, ...any)) error {
	groups := collectProvisioningGroups("/var/lib/omarchy/provisioning/groups")
	groupArg := strings.Join(groups, ",")
	say("creating user %s with groups=%s", username, groupArg)

	if err := exec.CommandContext(ctx, "id", "-u", username).Run(); err != nil {
		if out, err := exec.CommandContext(ctx, "useradd", "-m", "-G", groupArg, "-s", "/bin/bash", "-c", "Omarchy Lab Test", username).CombinedOutput(); err != nil {
			return fmt.Errorf("useradd %s: %v: %s", username, err, strings.TrimSpace(string(out)))
		}
	} else {
		if out, err := exec.CommandContext(ctx, "usermod", "-aG", groupArg, username).CombinedOutput(); err != nil {
			return fmt.Errorf("usermod %s: %v: %s", username, err, strings.TrimSpace(string(out)))
		}
	}

	// Set a random disposable password for the test boot.
	var pwBytes [12]byte
	_, _ = rand.Read(pwBytes[:])
	pw := hex.EncodeToString(pwBytes[:])
	chp := exec.CommandContext(ctx, "chpasswd")
	chp.Stdin = strings.NewReader(fmt.Sprintf("%s:%s\n", username, pw))
	if out, err := chp.CombinedOutput(); err != nil {
		return fmt.Errorf("chpasswd %s: %v: %s", username, err, strings.TrimSpace(string(out)))
	}

	// Ensure wheel sudoers drop-in matches omarchy-provision-owner.
	if err := os.MkdirAll("/etc/sudoers.d", 0o750); err != nil {
		return err
	}
	if err := os.WriteFile("/etc/sudoers.d/00-omarchy-wheel", []byte("%wheel ALL=(ALL:ALL) ALL\n"), 0o440); err != nil {
		return err
	}

	// Run Omarchy's offline user finalization if present.
	omarchyPath := "/usr/share/omarchy"
	provBin := filepath.Join(omarchyPath, "bin/omarchy-provision-user")
	if _, err := os.Stat(provBin); err == nil {
		home := "/home/" + username
		say("running %s --force --first-install", provBin)
		cmd := exec.CommandContext(ctx, "runuser", "-u", username, "--", "env",
			"HOME="+home,
			"USER="+username,
			"LOGNAME="+username,
			"SHELL=/bin/bash",
			"OMARCHY_PATH="+omarchyPath,
			"OMARCHY_INSTALL="+omarchyPath+"/install",
			"OMARCHY_SETUP_CONTEXT=provision-owner",
			"OMARCHY_USER_NAME=Omarchy Lab Test",
			"OMARCHY_USER_EMAIL=labtest@omarchy.local",
			"OMARCHY_INSTALL_LOG_FILE="+filepath.Join(abSlotBLogDir, "provision-user.log"),
			"OMARCHY_LOG_TO_STDOUT=1",
			provBin, "--force", "--first-install",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			say("omarchy-provision-user returned error (continuing): %v\n%s", err, lastLines(string(out), 30))
		}
	} else {
		say("warning: %s not found; skipping omarchy-provision-user", provBin)
	}

	// Configure autologin for both greetd (current Omarchy images) and SDDM
	// (older Omarchy images) before display-manager.service starts.
	if err := configureSlotBAutologin(username, say); err != nil {
		return err
	}

	// Disable idle lock / screensaver via Omarchy stay-awake indicator.
	stayDir := filepath.Join("/home", username, ".local/state/omarchy/indicators")
	if err := exec.CommandContext(ctx, "runuser", "-u", username, "--", "sh", "-c",
		"mkdir -p '"+stayDir+"' && touch '"+stayDir+"/stay-awake'").Run(); err != nil {
		say("warning: could not set stay-awake for %s: %v", username, err)
	}
	return nil
}

// renderGreetdAutologinConfig produces /etc/greetd/config.toml matching
// omarchy-system-login's format with [initial_session] autologin for username.
func renderGreetdAutologinConfig(username string) string {
	return fmt.Sprintf(`# Managed by lab-agent ab-provision: disposable Slot B GUI autologin.

[terminal]
vt = 1
text_mode = false

[general]
service = "omarchy-login"

[default_session]
command = "/usr/share/omarchy/default/splash/greeter %s"
user = "greeter"

[initial_session]
command = "/usr/share/omarchy/default/splash/login-session"
user = "%s"
`, username, username)
}

func configureSlotBAutologin(username string, say func(string, ...any)) error {
	// 1. greetd (current Omarchy images).
	if _, err := os.Stat("/etc/greetd"); err == nil {
		confPath := "/etc/greetd/config.toml"
		if err := os.WriteFile(confPath, []byte(renderGreetdAutologinConfig(username)), 0o644); err != nil {
			return fmt.Errorf("write %s: %w", confPath, err)
		}
		say("configured greetd autologin in %s for %s", confPath, username)
	} else if _, err := os.Stat("/usr/share/omarchy/default/splash/login-session"); err == nil {
		if err := os.MkdirAll("/etc/greetd", 0o755); err != nil {
			return err
		}
		confPath := "/etc/greetd/config.toml"
		if err := os.WriteFile(confPath, []byte(renderGreetdAutologinConfig(username)), 0o644); err != nil {
			return fmt.Errorf("write %s: %w", confPath, err)
		}
		say("configured greetd autologin in %s for %s", confPath, username)
	}

	// 2. SDDM (older Omarchy images).
	session := "omarchy.desktop"
	if _, err := os.Stat("/usr/share/wayland-sessions/omarchy.desktop"); err != nil {
		if _, err2 := os.Stat("/usr/share/wayland-sessions/hyprland-uwsm.desktop"); err2 == nil {
			session = "hyprland-uwsm.desktop"
		}
	}
	_ = os.MkdirAll("/var/lib/sddm", 0o755)
	_ = os.WriteFile("/var/lib/sddm/state.conf", []byte(fmt.Sprintf("[Last]\nSession=%s\nUser=%s\n", session, username)), 0o644)
	_ = exec.Command("chown", "-R", "sddm:sddm", "/var/lib/sddm").Run()

	if err := os.MkdirAll("/etc/sddm.conf.d", 0o755); err != nil {
		return err
	}
	sddmBody := fmt.Sprintf("# maclab-ab: disposable Slot B GUI autologin\n[Autologin]\nUser=%s\nSession=%s\nRelogin=false\n", username, session)
	if err := os.WriteFile("/etc/sddm.conf.d/zz-maclab-autologin.conf", []byte(sddmBody), 0o644); err != nil {
		return err
	}
	return nil
}

// collectProvisioningGroups mirrors user_groups() in omarchy-provision-owner.
func collectProvisioningGroups(groupsFile string) []string {
	groups := []string{"wheel"}
	seen := map[string]bool{"wheel": true}
	b, err := os.ReadFile(groupsFile)
	if err != nil {
		return groups
	}
	for _, line := range strings.Split(string(b), "\n") {
		g := strings.TrimSpace(line)
		if g == "" || seen[g] || g == "docker" {
			continue
		}
		if g == "input" {
			if exec.Command("pacman", "-Qq", "xpadneo-dkms").Run() != nil &&
				exec.Command("pacman", "-Qq", "ydotool").Run() != nil {
				continue
			}
		}
		if exec.Command("getent", "group", g).Run() != nil {
			continue
		}
		seen[g] = true
		groups = append(groups, g)
	}
	return groups
}

func writeProvisionStatus(st abProvisionStatus) {
	b, _ := json.MarshalIndent(st, "", "  ")
	_ = os.MkdirAll(filepath.Dir(abSlotBProvStatus), 0o755)
	_ = replaceFile(abSlotBProvStatus, append(b, '\n'))
}

// RunABTests runs inside Slot B (maclab-ab-runner.service): collects boot-chain
// diagnostics, runs the staged TestSpecs offline, writes structured results to
// /var/log/maclab-ab/result.json (on `@log`), syncs, and reboots back to Slot A.
func RunABTests(ctx context.Context, specPath string) error {
	start := time.Now()
	spec, err := loadABRunSpec(specPath)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(abSlotBLogDir, 0o755); err != nil {
		return err
	}

	res := api.ImageHarvestResult{
		RunID:        spec.RunID,
		ReachedSlotB: true,
	}

	// Wait briefly if omarchy-mac-first-boot.service is still activating.
	for i := 0; i < 60; i++ {
		out, _ := exec.CommandContext(ctx, "systemctl", "is-active", "omarchy-mac-first-boot.service").Output()
		if strings.TrimSpace(string(out)) != "activating" {
			break
		}
		time.Sleep(time.Second)
	}

	// Collect boot-chain diagnostics.
	if out, err := exec.CommandContext(ctx, "uname", "-r").Output(); err == nil {
		res.Kernel = strings.TrimSpace(string(out))
	}
	res.Cmdline = readTrim("/proc/cmdline")
	res.DTEspPartUUID = readDTEspPartUUID("/proc/device-tree/chosen")
	res.EncryptPhase = parseEncryptStatePhase("/boot/omarchy/encrypt.state")
	res.FirstBootDone = checkFirstBootDone()

	if _, err := exec.LookPath("omarchy-apple-silicon-boot-check"); err == nil {
		out, cerr := exec.CommandContext(ctx, "omarchy-apple-silicon-boot-check", "--boot-chain").CombinedOutput()
		res.BootCheckOutput = strings.TrimSpace(string(out))
		res.BootCheckOK = cerr == nil
	}

	if out, err := exec.CommandContext(ctx, "systemctl", "--failed", "--no-legend", "--plain").Output(); err == nil {
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			if t := strings.TrimSpace(line); t != "" {
				res.FailedUnits = append(res.FailedUnits, t)
			}
		}
	}

	// Check provisioning outcome and desktop session readiness if GUI mode.
	if b, err := os.ReadFile(abSlotBProvStatus); err == nil {
		var pst abProvisionStatus
		if json.Unmarshal(b, &pst) == nil && !pst.OK {
			res.ProvisionError = pst.Error
		}
	}
	guiUser := ""
	if !spec.NoGUI {
		guiUser = abSlotBUser
		if _, _, gerr := guiEnv(guiUser, 90*time.Second); gerr == nil {
			res.DesktopReady = true
		}
	}

	// Run requested tests offline using existing Linux.RunTest machinery.
	sys := &Linux{
		WorkDir: filepath.Join(abSlotBStateDir, "work"),
		GUIUser: guiUser,
	}
	offlineFetch := func(ctx context.Context, sha, dst string) error {
		src := filepath.Join(abSlotBInputsDir, sha)
		if _, err := os.Stat(src); err != nil {
			// Also check bench cache if requested by sha.
			alt := filepath.Join(benchCache, sha)
			if _, aerr := os.Stat(alt); aerr == nil {
				src = alt
			} else {
				return fmt.Errorf("offline Slot B input %s not staged", sha)
			}
		}
		return copyFile(src, dst)
	}
	noopQuiet := func(context.Context, time.Duration) error { return nil }

	for _, t := range spec.Tests {
		testOutDir := filepath.Join(abSlotBLogDir, "test-"+t.Name)
		_ = os.MkdirAll(testOutDir, 0o755)
		tr := sys.RunTest(ctx, spec.RunID, t, offlineFetch, noopQuiet, testOutDir)
		res.Tests = append(res.Tests, tr)
	}

	res.DurationSec = time.Since(start).Seconds()

	// Write structured result.json + human-readable summary.txt onto @log.
	if err := writeABResult(abSlotBLogDir, res); err != nil {
		return err
	}
	_ = exec.Command("sync").Run()

	if !spec.NoReboot {
		_ = exec.Command("systemctl", "reboot").Run()
	}
	return nil
}

func loadABRunSpec(path string) (*ABRunSpec, error) {
	if path == "" {
		path = abSlotBSpecPath
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var spec ABRunSpec
	if err := json.Unmarshal(b, &spec); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &spec, nil
}

func readDTEspPartUUID(chosenDir string) string {
	for _, name := range []string{"aurora,efi-system-partition", "asahi,efi-system-partition"} {
		if v := strings.TrimSpace(strings.TrimRight(readTrim(filepath.Join(chosenDir, name)), "\x00")); v != "" {
			return v
		}
	}
	return ""
}

func parseEncryptStatePhase(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "phase="); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func checkFirstBootDone() bool {
	if _, err := os.Stat("/var/lib/omarchy/mac-first-boot/keyring"); err == nil {
		return true
	}
	out, err := exec.Command("systemctl", "show", "-p", "Result", "--value", "omarchy-mac-first-boot.service").Output()
	return err == nil && strings.TrimSpace(string(out)) == "success"
}

func writeABResult(logDir string, res api.ImageHarvestResult) error {
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(res, "", "  ")
	if err != nil {
		return err
	}
	if err := replaceFile(filepath.Join(logDir, "result.json"), append(b, '\n')); err != nil {
		return err
	}
	_ = os.Chmod(filepath.Join(logDir, "result.json"), 0o644)
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "run_id=%s\nkernel=%s\ndt_esp=%s\nencrypt_phase=%s\nfirst_boot_done=%v\nboot_check_ok=%v\ndesktop_ready=%v\nfailed_units=%d\n",
		res.RunID, res.Kernel, res.DTEspPartUUID, res.EncryptPhase, res.FirstBootDone, res.BootCheckOK, res.DesktopReady, len(res.FailedUnits))
	if res.BootCheckOutput != "" {
		fmt.Fprintf(&buf, "boot_check_output=%s\n", res.BootCheckOutput)
	}
	if res.ProvisionError != "" {
		fmt.Fprintf(&buf, "provision_error=%s\n", res.ProvisionError)
	}
	for _, t := range res.Tests {
		fmt.Fprintf(&buf, "test %s: passed=%v exit=%d timed_out=%v sec=%.1f\n", t.Name, t.Passed, t.ExitCode, t.TimedOut, t.Seconds)
	}
	if err := replaceFile(filepath.Join(logDir, "summary.txt"), buf.Bytes()); err != nil {
		return err
	}
	return os.Chmod(filepath.Join(logDir, "summary.txt"), 0o644)
}
