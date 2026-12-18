package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const (
	slotAIsolateMkinitcpioPath = "/etc/mkinitcpio.conf.d/99-slot-a-isolate.conf"
	slotAIsolateMkinitcpioBody = "# Managed by lab-agent ab-prep: isolate Slot A from Slot B's stock OMARCHY_BOOT UUID.\nHOOKS=(${HOOKS[@]/omarchy-mac-encrypt/})\n"
	slotAPendingRebuildPath    = "/var/lib/maclab/ab-prep-pending-rebuild"

	slotADefaultESPUUID  = "4F4D-58A1"
	slotADefaultESPFATID = "4f4d58a1"
	slotADefaultESPLabel = "CTRL_ESP"

	slotADefaultBootUUID  = "4f4d5801-424f-4f54-8000-0000000000a1"
	slotADefaultBootLabel = "CTRL_BOOT"
)

// ABPrepOptions controls `lab-agent ab-prep`.
type ABPrepOptions struct {
	RootDir   string // "/" except in unit tests
	CheckOnly bool
	Apply     bool
	Log       func(string, ...any)

	// Injectable hooks for unit tests (nil uses real Linux implementations).
	Inspect      func(ctx context.Context) (*ABPrepStatus, error)
	RelabelESP   func(ctx context.Context, dev string) error
	RelabelBoot  func(ctx context.Context, dev string) error
	RunLimine    func(ctx context.Context) error
	IsRoot       func() bool
	CheckMounted func(mountpoint string) (bool, error)

	// Unexported hooks for unit testing the default mount/relabel command sequences.
	runCmd     func(ctx context.Context, name string, args ...string) ([]byte, error)
	relabelFAT func(ctx context.Context, dev, fatID, label string) error
	runE2fsck  func(ctx context.Context, dev string) error
}

// ABPrepStatus summarizes whether Slot A is safely isolated from Omarchy's
// stock fixed filesystem UUIDs.
type ABPrepStatus struct {
	ESPUUID            string
	BootUUID           string
	RootUUID           string
	ESPDevice          string
	BootDevice         string
	RootDevice         string
	ESPIsolated        bool
	BootIsolated       bool
	RootIsolated       bool
	FstabClean         bool
	MkinitcpioIsolated bool
	Problems           []string
	OfflineRootSteps   []string
}

// Isolated reports whether Slot A has no remaining UUID or hook conflicts with
// a stock Omarchy image installed on Slot B.
func (s ABPrepStatus) Isolated() bool {
	return s.ESPIsolated && s.BootIsolated && s.RootIsolated && s.FstabClean && s.MkinitcpioIsolated && len(s.Problems) == 0
}

// InspectSlotAIsolation reads Slot A's current filesystem UUIDs, /etc/fstab,
// and mkinitcpio drop-in without modifying anything.
func InspectSlotAIsolation(ctx context.Context, rootDir string) (*ABPrepStatus, error) {
	if rootDir == "" {
		rootDir = "/"
	}
	parts, err := listBlockPartitions(ctx)
	if err != nil {
		return nil, err
	}
	return inspectSlotAFromParts(rootDir, parts), nil
}

func inspectSlotAFromParts(rootDir string, parts []lsblkDevice) *ABPrepStatus {
	st := &ABPrepStatus{}
	var walk func(d lsblkDevice, parentDev string)
	walk = func(d lsblkDevice, parentDev string) {
		dev := d.Path
		if dev == "" {
			dev = parentDev
		}
		for _, mp := range d.allMountPoints() {
			switch mp {
			case "/boot/efi":
				st.ESPUUID = strings.TrimSpace(d.UUID)
				st.ESPDevice = dev
			case "/boot":
				st.BootUUID = strings.TrimSpace(d.UUID)
				st.BootDevice = dev
			case "/":
				st.RootUUID = strings.TrimSpace(d.UUID)
				st.RootDevice = dev
			}
		}
		for _, c := range d.Children {
			walk(c, dev)
		}
	}
	for _, p := range parts {
		walk(p, p.Path)
	}

	st.ESPIsolated = st.ESPUUID != "" && !strings.EqualFold(st.ESPUUID, OmarchyStockESPUUID)
	if !st.ESPIsolated {
		st.Problems = append(st.Problems, fmt.Sprintf("/boot/efi uses stock Omarchy ESP UUID %s (%s)", OmarchyStockESPUUID, st.ESPDevice))
	}
	st.BootIsolated = st.BootUUID != "" && !strings.EqualFold(st.BootUUID, OmarchyStockBootUUID)
	if !st.BootIsolated {
		st.Problems = append(st.Problems, fmt.Sprintf("/boot uses stock Omarchy Boot UUID %s (%s)", OmarchyStockBootUUID, st.BootDevice))
	}
	st.RootIsolated = st.RootUUID != "" && !strings.EqualFold(st.RootUUID, OmarchyStockRootUUID)
	if !st.RootIsolated {
		st.Problems = append(st.Problems, fmt.Sprintf("/ uses stock Omarchy Root btrfs FSID %s (%s)", OmarchyStockRootUUID, st.RootDevice))
		st.OfflineRootSteps = offlineRootFSIDSteps(st.RootDevice)
	}

	fstabPath := filepath.Join(rootDir, "etc/fstab")
	if b, err := os.ReadFile(fstabPath); err == nil {
		st.FstabClean = !fstabHasStockUUID(string(b))
		if !st.FstabClean {
			st.Problems = append(st.Problems, "/etc/fstab still references a stock Omarchy UUID (4F4D-5801 or 4f4d5801-*)")
		}
	} else {
		st.Problems = append(st.Problems, fmt.Sprintf("could not read %s: %v", fstabPath, err))
	}

	dropinPath := filepath.Join(rootDir, strings.TrimPrefix(slotAIsolateMkinitcpioPath, "/"))
	pendingPath := filepath.Join(rootDir, strings.TrimPrefix(slotAPendingRebuildPath, "/"))
	if _, perr := os.Stat(pendingPath); perr == nil {
		st.Problems = append(st.Problems, "Slot A initramfs/UKI rebuild is pending (limine-update did not finish; re-run `sudo lab-agent ab-prep --apply`)")
	} else if b, err := os.ReadFile(dropinPath); err == nil && strings.Contains(string(b), "omarchy-mac-encrypt") {
		st.MkinitcpioIsolated = true
	} else {
		st.Problems = append(st.Problems, fmt.Sprintf("%s is missing (Slot A initramfs still includes omarchy-mac-encrypt)", slotAIsolateMkinitcpioPath))
	}

	return st
}

func fstabHasStockUUID(fstab string) bool {
	lower := strings.ToLower(fstab)
	for _, line := range strings.Split(lower, "\n") {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		if strings.Contains(t, strings.ToLower(OmarchyStockESPUUID)) ||
			strings.Contains(t, strings.ToLower(OmarchyStockBootUUID)) ||
			strings.Contains(t, strings.ToLower(OmarchyStockRootUUID)) {
			return true
		}
	}
	return false
}

// RewriteFstabUUID replaces occurrences of oldUUID with newUUID (case-insensitive)
// in non-comment lines of /etc/fstab.
func RewriteFstabUUID(fstab, oldUUID, newUUID string) string {
	lines := strings.Split(fstab, "\n")
	oldLower := strings.ToLower(oldUUID)
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		idx := strings.Index(strings.ToLower(line), oldLower)
		for idx >= 0 {
			line = line[:idx] + newUUID + line[idx+len(oldUUID):]
			next := strings.Index(strings.ToLower(line[idx+len(newUUID):]), oldLower)
			if next < 0 {
				break
			}
			idx = idx + len(newUUID) + next
		}
		lines[i] = line
	}
	return strings.Join(lines, "\n")
}

func offlineRootFSIDSteps(rootDev string) []string {
	if rootDev == "" {
		rootDev = "/dev/mapper/root"
	}
	return []string{
		"Mounted btrfs root FSID cannot be changed online; from another boot (e.g. Slot B with init=/bin/bash):",
		fmt.Sprintf("  1. If LUKS-encrypted, unlock Slot A: cryptsetup open /dev/nvme0n1pX slotA (else use %s directly)", rootDev),
		"  2. Assign a unique FSID: btrfstune -f -u /dev/mapper/slotA",
		"  3. Clear any stale btrfs log tree: btrfs rescue zero-log /dev/mapper/slotA",
		"  4. Update Slot A /etc/fstab and limine.conf if they referenced root=UUID=" + OmarchyStockRootUUID + " (prefer root=/dev/mapper/root for LUKS or the new FSID).",
	}
}

// ReconcileFstab rewrites any stock Omarchy UUIDs still present in /etc/fstab
// to the live isolated UUIDs reported in st (self-healing after a partial
// ab-prep --apply where a partition was relabeled before a later step failed).
func ReconcileFstab(fstab string, st *ABPrepStatus) (string, bool) {
	if st == nil {
		return fstab, false
	}
	out := fstab
	if st.ESPIsolated && st.ESPUUID != "" {
		out = RewriteFstabUUID(out, OmarchyStockESPUUID, st.ESPUUID)
	}
	if st.BootIsolated && st.BootUUID != "" {
		out = RewriteFstabUUID(out, OmarchyStockBootUUID, st.BootUUID)
	}
	if st.RootIsolated && st.RootUUID != "" {
		out = RewriteFstabUUID(out, OmarchyStockRootUUID, st.RootUUID)
	}
	return out, out != fstab
}

func runE2fsck(ctx context.Context, dev string) error {
	if _, err := exec.LookPath("e2fsck"); err != nil {
		return nil
	}
	cmd := exec.CommandContext(ctx, "e2fsck", "-f", "-p", dev)
	out, err := cmd.CombinedOutput()
	if err == nil {
		return nil
	}
	// e2fsck exit code 1 means filesystem errors were corrected cleanly.
	if ee, ok := err.(*exec.ExitError); ok && ee.ExitCode() == 1 {
		return nil
	}
	return fmt.Errorf("e2fsck -f -p %s: %v: %s", dev, err, strings.TrimSpace(string(out)))
}

// PrepSlotA checks or applies one-time Slot A isolation so a stock Omarchy
// image on Slot B can never collide with Slot A's ESP, Boot, or Root UUIDs.
func PrepSlotA(ctx context.Context, o ABPrepOptions) (*ABPrepStatus, error) {
	say := o.Log
	if say == nil {
		say = func(string, ...any) {}
	}
	rootDir := o.RootDir
	if rootDir == "" {
		rootDir = "/"
	}
	inspect := o.Inspect
	if inspect == nil {
		inspect = func(ctx context.Context) (*ABPrepStatus, error) {
			return InspectSlotAIsolation(ctx, rootDir)
		}
	}
	isRoot := o.IsRoot
	if isRoot == nil {
		isRoot = func() bool { return os.Geteuid() == 0 }
	}
	runCmd := o.runCmd
	if runCmd == nil {
		if rootDir != "/" {
			runCmd = func(_ context.Context, name string, args ...string) ([]byte, error) {
				return nil, fmt.Errorf("refusing to invoke real host %s %v with non-root RootDir %q", name, args, rootDir)
			}
		} else {
			runCmd = func(ctx context.Context, name string, args ...string) ([]byte, error) {
				return exec.CommandContext(ctx, name, args...).CombinedOutput()
			}
		}
	}
	relabelFATFn := o.relabelFAT
	if relabelFATFn == nil {
		if rootDir != "/" {
			relabelFATFn = func(_ context.Context, dev, _, _ string) error {
				return fmt.Errorf("refusing to invoke real host relabelFAT on %s with non-root RootDir %q", dev, rootDir)
			}
		} else {
			relabelFATFn = relabelFAT
		}
	}
	runE2fsckFn := o.runE2fsck
	if runE2fsckFn == nil {
		if rootDir != "/" {
			runE2fsckFn = func(_ context.Context, dev string) error {
				return fmt.Errorf("refusing to invoke real host e2fsck on %s with non-root RootDir %q", dev, rootDir)
			}
		} else {
			runE2fsckFn = runE2fsck
		}
	}

	st, err := inspect(ctx)
	if err != nil {
		return nil, err
	}

	if st.Isolated() {
		say("Slot A is already isolated (ESP=%s, Boot=%s, Root=%s)", st.ESPUUID, st.BootUUID, st.RootUUID)
		return st, nil
	}

	if o.CheckOnly || !o.Apply {
		say("Slot A isolation status: NOT isolated")
		for _, p := range st.Problems {
			say("  - %s", p)
		}
		if len(st.OfflineRootSteps) > 0 {
			for _, line := range st.OfflineRootSteps {
				say("  %s", line)
			}
		}
		if !o.CheckOnly {
			say("Re-run with --apply to isolate ESP, /boot, /etc/fstab, and mkinitcpio on Slot A.")
		}
		if o.CheckOnly {
			return st, fmt.Errorf("Slot A is not isolated (%d problem(s))", len(st.Problems))
		}
		return st, nil
	}

	if !isRoot() {
		return st, fmt.Errorf("ab-prep --apply must run as root")
	}

	pendingPath := filepath.Join(rootDir, strings.TrimPrefix(slotAPendingRebuildPath, "/"))
	needLimineUpdate := false
	if _, perr := os.Stat(pendingPath); perr == nil {
		needLimineUpdate = true
	}
	markRebuildPending := func() error {
		needLimineUpdate = true
		if err := os.MkdirAll(filepath.Dir(pendingPath), 0o755); err != nil {
			return err
		}
		return replaceFile(pendingPath, []byte("pending\n"))
	}

	// 1. Write mkinitcpio drop-in stripping omarchy-mac-encrypt (keeps sd-encrypt).
	dropin := filepath.Join(rootDir, strings.TrimPrefix(slotAIsolateMkinitcpioPath, "/"))
	if b, rerr := os.ReadFile(dropin); rerr != nil || !strings.Contains(string(b), "omarchy-mac-encrypt") {
		if err := markRebuildPending(); err != nil {
			return st, fmt.Errorf("record pending rebuild state: %w", err)
		}
		if err := os.MkdirAll(filepath.Dir(dropin), 0o755); err != nil {
			return st, err
		}
		if err := replaceFile(dropin, []byte(slotAIsolateMkinitcpioBody)); err != nil {
			return st, fmt.Errorf("write %s: %w", dropin, err)
		}
		say("wrote %s", slotAIsolateMkinitcpioPath)
	}

	fstabPath := filepath.Join(rootDir, "etc/fstab")
	updateFstab := func(oldUUID, newUUID string) error {
		b, err := os.ReadFile(fstabPath)
		if err != nil {
			return fmt.Errorf("read %s: %w", fstabPath, err)
		}
		updated := RewriteFstabUUID(string(b), oldUUID, newUUID)
		if updated == string(b) {
			return nil
		}
		if err := replaceFile(fstabPath, []byte(updated)); err != nil {
			return fmt.Errorf("update %s: %w", fstabPath, err)
		}
		say("updated %s (%s -> %s)", fstabPath, oldUUID, newUUID)
		return nil
	}

	// Self-heal any /etc/fstab entries that still reference stock UUIDs for
	// partitions already relabeled in an earlier partial run.
	if b, err := os.ReadFile(fstabPath); err == nil {
		if healed, changed := ReconcileFstab(string(b), st); changed {
			if err := markRebuildPending(); err != nil {
				return st, fmt.Errorf("record pending rebuild state: %w", err)
			}
			if err := replaceFile(fstabPath, []byte(healed)); err != nil {
				return st, fmt.Errorf("reconcile %s: %w", fstabPath, err)
			}
			say("reconciled drifted UUIDs in %s", fstabPath)
		}
	} else {
		return st, fmt.Errorf("read %s: %w", fstabPath, err)
	}

	// 2. Re-UUID /boot/efi if it still has stock 4F4D-5801. Record the pending
	//    rebuild marker BEFORE relabeling, commit /etc/fstab immediately after
	//    relabel succeeds, and remount with an uncanceled context so Ctrl-C or
	//    an SSH drop never leaves /boot/efi unmounted. Report both relabel and
	//    remount errors if both fail.
	if !st.ESPIsolated && st.ESPDevice != "" {
		say("re-UUIDing Slot A ESP %s -> %s (%s)", st.ESPDevice, slotADefaultESPUUID, slotADefaultESPLabel)
		if err := markRebuildPending(); err != nil {
			return st, fmt.Errorf("record pending rebuild state: %w", err)
		}
		if o.RelabelESP != nil {
			if err := o.RelabelESP(ctx, st.ESPDevice); err != nil {
				return st, err
			}
			if err := updateFstab(OmarchyStockESPUUID, slotADefaultESPUUID); err != nil {
				return st, err
			}
		} else {
			if out, err := runCmd(ctx, "umount", "/boot/efi"); err != nil {
				return st, fmt.Errorf("umount /boot/efi: %v: %s", err, strings.TrimSpace(string(out)))
			}
			relabelErr := relabelFATFn(ctx, st.ESPDevice, slotADefaultESPFATID, slotADefaultESPLabel)
			var commitErr error
			if relabelErr == nil {
				if err := updateFstab(OmarchyStockESPUUID, slotADefaultESPUUID); err != nil {
					commitErr = err
				}
			}
			var remountErr error
			if mout, merr := runCmd(context.WithoutCancel(ctx), "mount", st.ESPDevice, "/boot/efi"); merr != nil {
				remountErr = fmt.Errorf("remount /boot/efi after relabel (%v): %v: %s", relabelErr, merr, strings.TrimSpace(string(mout)))
			}
			if joined := errors.Join(relabelErr, commitErr, remountErr); joined != nil {
				return st, joined
			}
		}
	}

	// 3. Re-UUID /boot if it still has stock Omarchy Boot UUID. Record the
	//    pending rebuild marker BEFORE relabeling, run e2fsck -f -p before
	//    tune2fs -U, commit /etc/fstab immediately on success, and remount
	//    with an uncanceled context so Ctrl-C never leaves /boot unmounted.
	if !st.BootIsolated && st.BootDevice != "" {
		say("re-UUIDing Slot A /boot %s -> %s (%s)", st.BootDevice, slotADefaultBootUUID, slotADefaultBootLabel)
		if err := markRebuildPending(); err != nil {
			return st, fmt.Errorf("record pending rebuild state: %w", err)
		}
		if o.RelabelBoot != nil {
			if err := o.RelabelBoot(ctx, st.BootDevice); err != nil {
				return st, err
			}
			if err := updateFstab(OmarchyStockBootUUID, slotADefaultBootUUID); err != nil {
				return st, err
			}
		} else {
			unmountedESP := false
			if st.ESPDevice != "" {
				if _, err := runCmd(ctx, "umount", "/boot/efi"); err == nil {
					unmountedESP = true
				}
			}
			if out, err := runCmd(ctx, "umount", "/boot"); err != nil {
				var remountErr error
				if unmountedESP {
					if mout, merr := runCmd(context.WithoutCancel(ctx), "mount", st.ESPDevice, "/boot/efi"); merr != nil {
						remountErr = fmt.Errorf("remount /boot/efi after umount /boot failure: %v: %s", merr, strings.TrimSpace(string(mout)))
					}
				}
				return st, errors.Join(fmt.Errorf("umount /boot: %v: %s", err, strings.TrimSpace(string(out))), remountErr)
			}
			fsckErr := runE2fsckFn(ctx, st.BootDevice)
			var tuneErr error
			if fsckErr == nil {
				if out, err := runCmd(ctx, "tune2fs", "-U", slotADefaultBootUUID, "-L", slotADefaultBootLabel, st.BootDevice); err != nil {
					tuneErr = fmt.Errorf("tune2fs %s: %v: %s", st.BootDevice, err, strings.TrimSpace(string(out)))
				}
			}
			var commitErr error
			if fsckErr == nil && tuneErr == nil {
				if err := updateFstab(OmarchyStockBootUUID, slotADefaultBootUUID); err != nil {
					commitErr = err
				}
			}
			var remountErr error
			remountCtx := context.WithoutCancel(ctx)
			if mout, merr := runCmd(remountCtx, "mount", st.BootDevice, "/boot"); merr != nil {
				remountErr = fmt.Errorf("remount /boot after tune2fs (%v / %v): %v: %s", fsckErr, tuneErr, merr, strings.TrimSpace(string(mout)))
			} else if unmountedESP {
				if mout, merr := runCmd(remountCtx, "mount", st.ESPDevice, "/boot/efi"); merr != nil {
					remountErr = fmt.Errorf("remount /boot/efi after /boot relabel: %v: %s", merr, strings.TrimSpace(string(mout)))
				}
			}
			if joined := errors.Join(fsckErr, tuneErr, commitErr, remountErr); joined != nil {
				return st, joined
			}
		}
	}

	if needLimineUpdate {
		checkMounted := o.CheckMounted
		if checkMounted == nil {
			if rootDir == "/" {
				checkMounted = func(mp string) (bool, error) {
					return isMountpointActive("/proc/self/mountinfo", mp)
				}
			} else {
				checkMounted = func(string) (bool, error) { return true, nil }
			}
		}
		for _, mp := range []string{"/boot", "/boot/efi"} {
			mounted, merr := checkMounted(mp)
			if merr != nil {
				return st, fmt.Errorf("check %s mount state before limine-update: %w", mp, merr)
			}
			if !mounted {
				return st, fmt.Errorf("refusing to run limine-update: %s is not mounted (keeping pending rebuild marker; remount %s and re-run ab-prep --apply)", mp, mp)
			}
		}
		if o.RunLimine != nil {
			if err := o.RunLimine(ctx); err != nil {
				return st, err
			}
		} else if rootDir != "/" {
			return st, fmt.Errorf("refusing to invoke real host limine-update with non-root RootDir %q", rootDir)
		} else if _, err := exec.LookPath("limine-update"); err == nil {
			say("rebuilding Slot A UKI with limine-update...")
			if out, err := exec.CommandContext(ctx, "limine-update").CombinedOutput(); err != nil {
				return st, fmt.Errorf("limine-update: %v: %s", err, lastLines(string(out), 20))
			}
			say("limine-update complete")
		} else {
			return st, fmt.Errorf("limine-update not found on PATH; Slot A initramfs/UKI rebuild could not run")
		}
		_ = os.Remove(pendingPath)
	}

	updated, err := inspect(ctx)
	if err != nil {
		return st, err
	}
	if !updated.RootIsolated {
		for _, line := range updated.OfflineRootSteps {
			say("  %s", line)
		}
	}
	if !updated.Isolated() {
		return updated, fmt.Errorf("Slot A is still not fully isolated (%d problem(s)): %s", len(updated.Problems), strings.Join(updated.Problems, "; "))
	}
	return updated, nil
}

func relabelFAT(ctx context.Context, dev, fatIDHex, label string) error {
	if _, err := exec.LookPath("mlabel"); err == nil {
		if out, err := exec.CommandContext(ctx, "mlabel", "-N", fatIDHex, "-i", dev, "::"+label).CombinedOutput(); err != nil {
			return fmt.Errorf("mlabel %s: %v: %s", dev, err, strings.TrimSpace(string(out)))
		}
		return nil
	}
	if _, err := exec.LookPath("fatlabel"); err == nil {
		if out, err := exec.CommandContext(ctx, "fatlabel", "-i", dev, fatIDHex).CombinedOutput(); err != nil {
			return fmt.Errorf("fatlabel -i %s: %v: %s", dev, err, strings.TrimSpace(string(out)))
		}
		if out, err := exec.CommandContext(ctx, "fatlabel", dev, label).CombinedOutput(); err != nil {
			return fmt.Errorf("fatlabel %s: %v: %s", dev, err, strings.TrimSpace(string(out)))
		}
		return nil
	}
	return fmt.Errorf("neither mlabel (mtools) nor fatlabel (dosfstools) is installed to re-UUID %s", dev)
}

func isMountpointActive(mountinfoPath, target string) (bool, error) {
	b, err := os.ReadFile(mountinfoPath)
	if err != nil {
		return false, err
	}
	return isMountpointInMountinfo(string(b), target), nil
}

// isMountpointInMountinfo reports whether target appears as field 5 (mount
// point) in Linux /proc/self/mountinfo content.
func isMountpointInMountinfo(content, target string) bool {
	want := filepath.Clean(target)
	for _, line := range strings.Split(content, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 {
			continue
		}
		if filepath.Clean(fields[4]) == want {
			return true
		}
	}
	return false
}
