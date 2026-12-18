package agent

import (
	"archive/zip"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/omacom/omarchy-maclab/internal/agent/tests/bench"
	"github.com/omacom/omarchy-maclab/internal/agent/tests/bench/sets"
	"github.com/omacom/omarchy-maclab/internal/api"
)

const (
	// Paths inside Slot B's `@` root subvolume.
	abSlotBBinPath       = "/usr/local/lib/maclab-ab/lab-agent"
	abSlotBStateDir      = "/var/lib/maclab-ab"
	abSlotBSpecPath      = "/var/lib/maclab-ab/run.json"
	abSlotBInputsDir     = "/var/lib/maclab-ab/inputs"
	abSlotBProvStatus    = "/var/lib/maclab-ab/provision-status.json"
	abSlotBWatchdogReady = "/run/maclab-ab-watchdog-ready"
	abSlotBLogDir        = "/var/log/maclab-ab"
	abSlotBResultPath    = "/var/log/maclab-ab/result.json"
	abSlotBUser          = "labtest"

	// File in Slot A's WorkDir recording the active/last flashed A/B run.
	abActiveStateFile = "ab-active.json"

	defaultABRunDeadlineSec = 900 // 15 minutes hard safety ceiling on Slot B
	defaultABWatchdogOpen   = 180 // 3 minutes kernel watchdog.open_timeout before userspace opens /dev/watchdog0
	streamCopyBufSize       = 4 << 20
)

// ABRunSpec is written to Slot B's /var/lib/maclab-ab/run.json before reboot.
// It contains zero labd credentials or secrets.
type ABRunSpec struct {
	RunID          string         `json:"run_id"`
	JobID          string         `json:"job_id,omitempty"`
	PayloadSHA256  string         `json:"payload_sha256"`
	Lane           string         `json:"lane"`
	NoGUI          bool           `json:"no_gui,omitempty"`
	NoReboot       bool           `json:"no_reboot,omitempty"`
	RunDeadlineSec int            `json:"run_deadline_sec"`
	Tests          []api.TestSpec `json:"tests,omitempty"`
	FlashedAt      time.Time      `json:"flashed_at"`
}

// ABActiveState is kept on Slot A so ab-harvest knows which RunID to expect.
type ABActiveState struct {
	RunID         string    `json:"run_id"`
	JobID         string    `json:"job_id,omitempty"`
	PayloadSHA256 string    `json:"payload_sha256"`
	Lane          string    `json:"lane"`
	SlotBIndex    string    `json:"slot_b_index"`
	FlashedAt     time.Time `json:"flashed_at"`
}

// ABFlasher executes a verified Slot A -> Slot B re-flash. Every OS boundary
// is injectable so unit tests exercise all safety refusals and flash logic
// without real block devices.
type ABFlasher struct {
	ConfigPath    string
	WorkDir       string
	Cache         *ImageCache
	SelfBinary    string // lab-agent binary to inject into Slot B; defaults to os.Executable()
	WiFiDir       string // defaults to /etc/NetworkManager/system-connections
	BenchCache    string // defaults to benchCache (/var/cache/lab-bench)
	Bless         string // defaults to asahi-bless
	AllowLocal    bool   // true for CLI `lab-agent ab-flash`, false for labd commands
	SkipBlessNext bool   // true when daemon arms asahi-bless --next in afterAck.check
	Now           func() time.Time
	Log           func(string, ...any)

	// Injectable system hooks (nil uses real Linux implementations).
	PartDev             func(partUUID string) string
	CheckMounted        func(partUUID string) (bool, string, error)
	CheckSlotAIsolation func(ctx context.Context) (*ABPrepStatus, error)
	InspectPart         func(ctx context.Context, partUUID string) (abPartInfo, error)
	ListVolumes         func(ctx context.Context) ([]blessVolume, error)
	BlessNext           func(ctx context.Context, index string) error
	Mount               func(ctx context.Context, opts, dev, target string) error
	Unmount             func(ctx context.Context, target string) error
	BtrfsResize         func(ctx context.Context, mnt string) error
	Sync                func(ctx context.Context) error
	Reboot              func(ctx context.Context) error
}

type abPartInfo struct {
	PartType string
	FSType   string
	Size     int64
}

func (f *ABFlasher) now() time.Time {
	if f.Now != nil {
		return f.Now()
	}
	return time.Now()
}

func (f *ABFlasher) logf(format string, args ...any) {
	if f.Log != nil {
		f.Log(format, args...)
	}
}

func (f *ABFlasher) configPath() string {
	if f.ConfigPath != "" {
		return f.ConfigPath
	}
	return ABConfigPath
}

func (f *ABFlasher) workDir() string {
	if f.WorkDir != "" {
		return f.WorkDir
	}
	return "/var/lib/maclab"
}

func (f *ABFlasher) partDev(partUUID string) string {
	if f.PartDev != nil {
		return f.PartDev(partUUID)
	}
	return "/dev/disk/by-partuuid/" + strings.ToLower(partUUID)
}

func (f *ABFlasher) checkMounted(partUUID string) (bool, string, error) {
	if f.CheckMounted != nil {
		return f.CheckMounted(partUUID)
	}
	return isPartUUIDMounted(partUUID)
}

func (f *ABFlasher) checkSlotAIsolation(ctx context.Context) (*ABPrepStatus, error) {
	if f.CheckSlotAIsolation != nil {
		return f.CheckSlotAIsolation(ctx)
	}
	return InspectSlotAIsolation(ctx, "/")
}

func (f *ABFlasher) inspectPart(ctx context.Context, partUUID string) (abPartInfo, error) {
	if f.InspectPart != nil {
		return f.InspectPart(ctx, partUUID)
	}
	devs, err := listBlockPartitions(ctx)
	if err != nil {
		return abPartInfo{}, err
	}
	dev, ok := findPartitionByPartUUID(devs, partUUID)
	if !ok {
		return abPartInfo{}, fmt.Errorf("partition PARTUUID %s not found in lsblk", partUUID)
	}
	return abPartInfo{
		PartType: dev.PartType,
		FSType:   dev.FSType,
		Size:     dev.Size,
	}, nil
}

func (f *ABFlasher) listVolumes(ctx context.Context) ([]blessVolume, error) {
	if f.ListVolumes != nil {
		return f.ListVolumes(ctx)
	}
	bless := f.Bless
	if bless == "" {
		bless = "asahi-bless"
	}
	out, err := exec.CommandContext(ctx, bless, "--list-volumes").Output()
	if err != nil {
		return nil, fmt.Errorf("asahi-bless --list-volumes: %w", err)
	}
	return parseVolumes(string(out)), nil
}

func (f *ABFlasher) blessNext(ctx context.Context, index string) error {
	if f.BlessNext != nil {
		return f.BlessNext(ctx, index)
	}
	bless := f.Bless
	if bless == "" {
		bless = "asahi-bless"
	}
	if out, err := exec.CommandContext(ctx, bless, "--next", "--set-boot", index, "--yes").CombinedOutput(); err != nil {
		return fmt.Errorf("asahi-bless --next --set-boot %s: %v: %s", index, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (f *ABFlasher) mount(ctx context.Context, opts, dev, target string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// Run mount with an uncanceled context so a cancel arriving after mount(2)
	// succeeds cannot kill mount(8) and leave Slot B mounted; if mount still
	// fails or ctx canceled during mount, unmount before returning.
	mctx := context.WithoutCancel(ctx)
	var err error
	if f.Mount != nil {
		err = f.Mount(mctx, opts, dev, target)
	} else {
		var args []string
		if opts != "" {
			args = append(args, "-o", opts)
		}
		args = append(args, dev, target)
		if out, cerr := exec.CommandContext(mctx, "mount", args...).CombinedOutput(); cerr != nil {
			err = fmt.Errorf("mount %s -> %s: %v: %s", dev, target, cerr, strings.TrimSpace(string(out)))
		}
	}
	if err != nil {
		_ = f.unmount(context.Background(), target)
		return err
	}
	if cerr := ctx.Err(); cerr != nil {
		_ = f.unmount(context.Background(), target)
		return cerr
	}
	return nil
}

func (f *ABFlasher) unmount(ctx context.Context, target string) error {
	if f.Unmount != nil {
		return f.Unmount(ctx, target)
	}
	if out, err := exec.CommandContext(ctx, "umount", target).CombinedOutput(); err != nil {
		return fmt.Errorf("umount %s: %v: %s", target, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (f *ABFlasher) btrfsResize(ctx context.Context, mnt string) error {
	if f.BtrfsResize != nil {
		return f.BtrfsResize(ctx, mnt)
	}
	if out, err := exec.CommandContext(ctx, "btrfs", "filesystem", "resize", "max", mnt).CombinedOutput(); err != nil {
		return fmt.Errorf("btrfs filesystem resize max %s: %v: %s", mnt, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (f *ABFlasher) syncFS(ctx context.Context) error {
	if f.Sync != nil {
		return f.Sync(ctx)
	}
	return exec.CommandContext(ctx, "sync").Run()
}

// Flash verifies all pre-flash safety invariants, flashes Slot B's ESP, Boot,
// and Root partitions, injects the offline lab runner overlay into Slot B's `@`,
// records active state on Slot A, and arms `asahi-bless --next` for Slot B.
// It does NOT reboot automatically; callers reboot after acknowledging labd
// (or immediately in the CLI `ab-flash` subcommand).
func (f *ABFlasher) Flash(ctx context.Context, jobID string, a api.ImageFlashArgs, fetch Fetcher) (*api.ImageFlashResult, error) {
	start := f.now()
	if err := a.Source.Validate(f.AllowLocal); err != nil {
		return nil, stageUnchanged(err)
	}

	// 1. Load & validate /etc/maclab/ab.json.
	cfg, err := LoadABConfig(f.configPath())
	if err != nil {
		return nil, stageUnchanged(fmt.Errorf("load %s (run `sudo lab-agent ab-setup` first): %w", f.configPath(), err))
	}

	// 1b. Verify Slot A is isolated from the stock image's fixed filesystem UUIDs
	//     so Slot B's root=UUID / /boot / ESP can never collide with Slot A.
	iso, err := f.checkSlotAIsolation(ctx)
	if err != nil {
		return nil, stageUnchanged(fmt.Errorf("check Slot A UUID isolation: %w", err))
	}
	if iso == nil || !iso.Isolated() {
		var problems []string
		if iso != nil {
			problems = iso.Problems
		}
		return nil, stageUnchanged(fmt.Errorf("refusing to flash: Slot A is not isolated from stock Omarchy UUIDs (%s); run `sudo lab-agent ab-prep --apply` first", strings.Join(problems, "; ")))
	}

	// 2. Verify Slot A is still the persistent default Linux volume in asahi-bless and Slot B exists.
	vols, err := f.listVolumes(ctx)
	if err != nil {
		return nil, stageUnchanged(err)
	}
	if err := verifyBlessVolumesForAB(vols, cfg.SlotAIndex, cfg.SlotBIndex, cfg.SlotAName, cfg.SlotBName); err != nil {
		return nil, stageUnchanged(err)
	}

	// 3. Verify NONE of Slot B's partitions are mounted or held, and verify their
	//    GPT partition types (EFI for ESP, Linux filesystem for Boot/Root).
	partInfo := map[string]abPartInfo{}
	for _, want := range []struct {
		label    string
		partUUID string
		partType string
	}{
		{"ESP", cfg.ESPPartUUID, gptTypeEFI},
		{"Boot", cfg.BootPartUUID, gptTypeLinux},
		{"Root", cfg.RootPartUUID, gptTypeLinux},
	} {
		mounted, mp, merr := f.checkMounted(want.partUUID)
		if merr != nil {
			return nil, stageUnchanged(fmt.Errorf("check mount state for Slot B %s (%s): %w", want.label, want.partUUID, merr))
		}
		if mounted {
			return nil, stageUnchanged(fmt.Errorf("refusing to flash: Slot B %s (PARTUUID %s) is currently mounted at %s", want.label, want.partUUID, mp))
		}
		pi, perr := f.inspectPart(ctx, want.partUUID)
		if perr != nil {
			return nil, stageUnchanged(fmt.Errorf("inspect Slot B %s (%s): %w", want.label, want.partUUID, perr))
		}
		if err := validateSlotBPartType(want.label, want.partUUID, pi.PartType, want.partType); err != nil {
			return nil, stageUnchanged(err)
		}
		partInfo[want.label] = pi
	}

	// 4. Inspect Slot B ESP read-only: verify stub VGID matches ab.json and
	//    asahi/ + vendorfw/ are present before modifying anything.
	stubInfo, err := f.inspectSlotBESP(ctx, cfg)
	if err != nil {
		return nil, stageUnchanged(err)
	}

	// 5. Resolve & verify payload image zip (+ installer_data.json if available).
	cache := f.Cache
	if cache == nil {
		cache = &ImageCache{Log: f.logf}
	}
	resolved, err := cache.Resolve(ctx, a.Source, cfg.DeviceIdentifier(), a.AllowUnlistedModel, fetch)
	if err != nil {
		return nil, stageUnchanged(err)
	}
	if resolved.CatalogFallback {
		f.logf("WARNING: device %s is not listed in %s catalog; using unified payload from catalog entry %s (--allow-unlisted-model)",
			cfg.DeviceIdentifier(), a.Source.Channel, resolved.CatalogModel)
	}
	f.logf("resolved image %s (sha256=%s lane=%s)", resolved.ZipPath, resolved.SHA256, resolved.Lane)

	// 6. Inspect zip contents, check stub compatibility, and pre-compute ESP layout.
	zr, err := zip.OpenReader(resolved.ZipPath)
	if err != nil {
		return nil, stageUnchanged(fmt.Errorf("open image zip %s: %w", resolved.ZipPath, err))
	}
	defer zr.Close()

	zipIndex, espMembers, espSizes, err := inspectImageZip(&zr.Reader)
	if err != nil {
		return nil, stageUnchanged(err)
	}
	stubWarning, err := CheckStubCompatibility(stubInfo, cfg.Stage1Mode, resolved.SupportedFW, espMembers, a.ForceStub)
	if err != nil {
		return nil, stageUnchanged(err)
	}
	if stubWarning != "" {
		f.logf("WARNING: %s", stubWarning)
	}
	espLayout, err := ComputeESPLayout(cfg.DeviceClass, cfg.ChipID, cfg.Stage1Mode, espMembers, espSizes)
	if err != nil {
		return nil, stageUnchanged(fmt.Errorf("compute ESP layout: %w", err))
	}

	// Verify uncompressed boot.img and root.img fit inside Slot B's Boot and Root partitions.
	for _, check := range []struct {
		member string
		label  string
	}{
		{"boot.img", "Boot"},
		{"root.img", "Root"},
	} {
		zf := zipIndex[check.member]
		if zf.UncompressedSize64 == 0 {
			return nil, stageUnchanged(fmt.Errorf("%s in image zip is empty", check.member))
		}
		if pi := partInfo[check.label]; pi.Size <= 0 || uint64(pi.Size) < zf.UncompressedSize64 {
			return nil, stageUnchanged(fmt.Errorf("Slot B %s partition (%d bytes) is smaller than %s (%d bytes)", check.label, pi.Size, check.member, zf.UncompressedSize64))
		}
	}

	// Validate test specs before writing anything to Slot B. In daemon mode
	// (!AllowLocal), scripts and payloads must be 64-hex sha256 artifact refs so
	// an arbitrary Slot A path (e.g. /etc/maclab/agent.json) can never be copied
	// onto Slot B's unencrypted root.
	for _, t := range a.Tests {
		if t.Builtin == "omarchy-m-test" {
			return nil, stageUnchanged(fmt.Errorf("test %s: builtin omarchy-m-test is not supported in offline Slot B image runs (requires a staged lab binary)", t.Name))
		}
		if err := t.PayloadError(); err != nil {
			return nil, stageUnchanged(fmt.Errorf("test %s: %w", t.Name, err))
		}
		if t.Script != "" && !f.AllowLocal && !reSHA256.MatchString(t.Script) {
			return nil, stageUnchanged(fmt.Errorf("test %s: script %q must be a 64-hex sha256 artifact", t.Name, t.Script))
		}
	}

	runID := strings.TrimSpace(a.RunID)
	if runID == "" {
		runID = newABRunID()
	}
	openTimeout := a.WatchdogOpenTimeoutSec
	if openTimeout <= 0 {
		openTimeout = defaultABWatchdogOpen
	}
	runDeadline := a.RunDeadlineSec
	if runDeadline <= 0 {
		runDeadline = defaultABRunDeadlineSec
	}

	// Re-verify Slot B partitions are still unmounted/unheld right before
	// writing (the image download above can take up to 30 minutes).
	if err := f.verifySlotBUnmounted(cfg); err != nil {
		return nil, stageUnchanged(err)
	}

	// 7. Flash Slot B ESP (preserving asahi/ and vendorfw/).
	f.logf("flashing Slot B ESP (%s)...", cfg.ESPPartUUID)
	if err := f.flashESP(ctx, cfg, zipIndex, espLayout, resolved.Lane, openTimeout); err != nil {
		return nil, fmt.Errorf("flash Slot B ESP: %w", err)
	}

	// 8. Stream boot.img to Slot B Boot partition.
	if mounted, mp, merr := f.checkMounted(cfg.BootPartUUID); merr != nil {
		return nil, fmt.Errorf("re-check mount state for Slot B Boot (%s): %w", cfg.BootPartUUID, merr)
	} else if mounted {
		return nil, fmt.Errorf("refusing to write boot.img: Slot B Boot (PARTUUID %s) is now mounted at %s", cfg.BootPartUUID, mp)
	}
	f.logf("streaming boot.img to Slot B Boot (%s)...", cfg.BootPartUUID)
	if err := streamZipMemberToDevice(ctx, zipIndex["boot.img"], f.partDev(cfg.BootPartUUID)); err != nil {
		return nil, fmt.Errorf("stream boot.img to %s: %w", cfg.BootPartUUID, err)
	}

	// 9. Stream root.img to Slot B Root partition.
	if mounted, mp, merr := f.checkMounted(cfg.RootPartUUID); merr != nil {
		return nil, fmt.Errorf("re-check mount state for Slot B Root (%s): %w", cfg.RootPartUUID, merr)
	} else if mounted {
		return nil, fmt.Errorf("refusing to write root.img: Slot B Root (PARTUUID %s) is now mounted at %s", cfg.RootPartUUID, mp)
	}
	f.logf("streaming root.img to Slot B Root (%s)...", cfg.RootPartUUID)
	if err := streamZipMemberToDevice(ctx, zipIndex["root.img"], f.partDev(cfg.RootPartUUID)); err != nil {
		return nil, fmt.Errorf("stream root.img to %s: %w", cfg.RootPartUUID, err)
	}

	// 10. Mount Slot B `@`, expand btrfs to partition size, and inject offline lab overlay.
	f.logf("injecting offline lab overlay onto Slot B @...")
	tests := a.Tests
	if len(tests) == 0 {
		tests = []api.TestSpec{{Name: "boot-health", Builtin: "boot-health"}}
	}
	spec := ABRunSpec{
		RunID:          runID,
		JobID:          jobID,
		PayloadSHA256:  resolved.SHA256,
		Lane:           resolved.Lane,
		NoGUI:          a.NoGUI,
		RunDeadlineSec: runDeadline,
		Tests:          tests,
		FlashedAt:      f.now().UTC(),
	}
	if err := f.mountAndInjectOverlay(ctx, cfg, spec, a.CopyWiFi, fetch); err != nil {
		return nil, fmt.Errorf("inject Slot B overlay: %w", err)
	}

	// 11. Save active run state on Slot A so ab-harvest matches RunID after return.
	active := ABActiveState{
		RunID:         runID,
		JobID:         jobID,
		PayloadSHA256: resolved.SHA256,
		Lane:          resolved.Lane,
		SlotBIndex:    cfg.SlotBIndex,
		FlashedAt:     spec.FlashedAt,
	}
	if err := SaveABActiveState(f.workDir(), active); err != nil {
		return nil, fmt.Errorf("save active A/B state: %w", err)
	}

	// 12. Arm one-shot boot to Slot B via asahi-bless --next (skipped in daemon
	//     mode where Agent.imageFlash arms in afterAck.check and cancels on drop).
	if !f.SkipBlessNext {
		f.logf("arming one-shot boot to Slot B (index %s)...", cfg.SlotBIndex)
		if err := f.blessNext(ctx, cfg.SlotBIndex); err != nil {
			return nil, err
		}
	}
	_ = f.syncFS(ctx)

	return &api.ImageFlashResult{
		RunID:            runID,
		PayloadSHA256:    resolved.SHA256,
		EvidenceRevision: resolved.EvidenceRevision,
		CatalogModel:     resolved.CatalogModel,
		CatalogFallback:  resolved.CatalogFallback,
		Lane:             resolved.Lane,
		StubVersion:      stubInfo.SystemVersion.ProductVersion,
		Stage1Mode:       cfg.Stage1Mode,
		SlotBIndex:       cfg.SlotBIndex,
		SlotBESPPartUUID: cfg.ESPPartUUID,
		FlashSeconds:     f.now().Sub(start).Seconds(),
		StubWarning:      stubWarning,
	}, nil
}

func verifyBlessVolumesForAB(vs []blessVolume, slotAIdx, slotBIdx, slotAName, slotBName string) error {
	var foundA, foundB *blessVolume
	for i := range vs {
		if vs[i].Index == slotAIdx {
			foundA = &vs[i]
		}
		if vs[i].Index == slotBIdx {
			foundB = &vs[i]
		}
	}
	if foundA == nil {
		return fmt.Errorf("Slot A index %s not found in asahi-bless --list-volumes (%+v)", slotAIdx, vs)
	}
	if !foundA.Default {
		return fmt.Errorf("refusing to flash: Slot A (index %s, %q) is no longer the persistent default in asahi-bless (%+v)", slotAIdx, foundA.Name, vs)
	}
	if !linuxVolume(foundA.Name) {
		return fmt.Errorf("refusing to flash: Slot A (index %s, %q) does not look like a Linux/Omarchy volume", slotAIdx, foundA.Name)
	}
	if slotAName != "" && foundA.Name != slotAName {
		return fmt.Errorf("refusing to flash: Slot A index %s is now %q, ab.json pins %q (asahi-bless indices may have shifted)", slotAIdx, foundA.Name, slotAName)
	}
	if foundB == nil {
		return fmt.Errorf("Slot B index %s not found in asahi-bless --list-volumes (%+v)", slotBIdx, vs)
	}
	if foundB.Default {
		return fmt.Errorf("refusing to flash: Slot B (index %s, %q) is marked as persistent default", slotBIdx, foundB.Name)
	}
	if !linuxVolume(foundB.Name) {
		return fmt.Errorf("refusing to flash: Slot B (index %s, %q) does not look like a Linux/Omarchy volume (asahi-bless indices may have shifted)", slotBIdx, foundB.Name)
	}
	if slotBName != "" && foundB.Name != slotBName {
		return fmt.Errorf("refusing to flash: Slot B index %s is now %q, ab.json pins %q (asahi-bless indices may have shifted)", slotBIdx, foundB.Name, slotBName)
	}
	return nil
}

// ArmSlotBNext re-verifies asahi-bless volumes against ab.json and sets the
// one-shot next boot to Slot B.
func (f *ABFlasher) ArmSlotBNext(ctx context.Context, slotBIndex string) error {
	cfg, err := LoadABConfig(f.configPath())
	if err != nil {
		return err
	}
	if slotBIndex != "" && slotBIndex != cfg.SlotBIndex {
		return fmt.Errorf("Slot B index %q does not match ab.json (%q)", slotBIndex, cfg.SlotBIndex)
	}
	vols, err := f.listVolumes(ctx)
	if err != nil {
		return err
	}
	if err := verifyBlessVolumesForAB(vols, cfg.SlotAIndex, cfg.SlotBIndex, cfg.SlotAName, cfg.SlotBName); err != nil {
		return err
	}
	return f.blessNext(ctx, cfg.SlotBIndex)
}

// CancelSlotBNext clears any pending Slot B one-shot boot by re-blessing the
// persistent default Slot A volume as next boot.
func (f *ABFlasher) CancelSlotBNext(ctx context.Context) error {
	vols, err := f.listVolumes(ctx)
	if err == nil {
		for _, v := range vols {
			if v.Default && linuxVolume(v.Name) {
				return f.blessNext(ctx, v.Index)
			}
		}
	}
	cfg, cerr := LoadABConfig(f.configPath())
	if cerr != nil {
		if err != nil {
			return err
		}
		return cerr
	}
	return f.blessNext(ctx, cfg.SlotAIndex)
}

func (f *ABFlasher) verifySlotBUnmounted(cfg *ABConfig) error {
	for _, want := range []struct {
		label    string
		partUUID string
	}{
		{"ESP", cfg.ESPPartUUID},
		{"Boot", cfg.BootPartUUID},
		{"Root", cfg.RootPartUUID},
	} {
		mounted, mp, merr := f.checkMounted(want.partUUID)
		if merr != nil {
			return fmt.Errorf("check mount state for Slot B %s (%s): %w", want.label, want.partUUID, merr)
		}
		if mounted {
			return fmt.Errorf("refusing to flash: Slot B %s (PARTUUID %s) is currently mounted at %s", want.label, want.partUUID, mp)
		}
	}
	return nil
}

func (f *ABFlasher) inspectSlotBESP(ctx context.Context, cfg *ABConfig) (*StubInfo, error) {
	mnt, err := os.MkdirTemp("", "maclab-ab-esp-check-")
	if err != nil {
		return nil, err
	}

	if err := f.mount(ctx, "ro", f.partDev(cfg.ESPPartUUID), mnt); err != nil {
		_ = os.Remove(mnt)
		return nil, fmt.Errorf("mount Slot B ESP read-only: %w", err)
	}
	defer func() {
		if f.unmount(context.Background(), mnt) == nil {
			_ = os.Remove(mnt)
		}
	}()

	stub, err := ReadStubInfo(mnt)
	if err != nil {
		return nil, fmt.Errorf("read Slot B asahi/stub_info.json: %w", err)
	}
	if !strings.EqualFold(stub.VGID, cfg.StubVGID) {
		return nil, fmt.Errorf("refusing to flash: Slot B ESP stub_vgid is %s, ab.json pins %s", stub.VGID, cfg.StubVGID)
	}
	for _, dir := range []string{"asahi", "vendorfw"} {
		ents, rerr := os.ReadDir(filepath.Join(mnt, dir))
		if rerr != nil || len(ents) == 0 {
			return nil, fmt.Errorf("refusing to flash: Slot B ESP is missing required firmware directory %s/", dir)
		}
	}
	return stub, nil
}

func inspectImageZip(zr *zip.Reader) (byName map[string]*zip.File, espMembers []string, espSizes map[string]int64, err error) {
	byName = make(map[string]*zip.File, len(zr.File))
	espSizes = make(map[string]int64)
	for _, zf := range zr.File {
		clean := path.Clean(strings.TrimPrefix(zf.Name, "./"))
		if strings.HasPrefix(clean, "..") || strings.HasPrefix(clean, "/") {
			return nil, nil, nil, fmt.Errorf("unsafe path %q in image zip", zf.Name)
		}
		if zf.FileInfo().IsDir() {
			continue
		}
		byName[clean] = zf
		if strings.HasPrefix(clean, espSourcePrefix) {
			espMembers = append(espMembers, clean)
			espSizes[clean] = int64(zf.UncompressedSize64)
		}
	}
	for _, req := range []string{"boot.img", "root.img"} {
		if byName[req] == nil {
			return nil, nil, nil, fmt.Errorf("image zip is missing required member %s", req)
		}
	}
	if len(espMembers) == 0 {
		return nil, nil, nil, errors.New("image zip contains no esp/ files")
	}
	return byName, espMembers, espSizes, nil
}

func (f *ABFlasher) flashESP(ctx context.Context, cfg *ABConfig, zipIndex map[string]*zip.File, espLayout map[string]string, lane string, openTimeoutSec int) (retErr error) {
	mnt, err := os.MkdirTemp("", "maclab-ab-esp-rw-")
	if err != nil {
		return err
	}

	backupDir, err := os.MkdirTemp("", "maclab-ab-esp-preserve-")
	if err != nil {
		_ = os.Remove(mnt)
		return err
	}

	if err := f.mount(ctx, "", f.partDev(cfg.ESPPartUUID), mnt); err != nil {
		_ = os.Remove(mnt)
		_ = os.RemoveAll(backupDir)
		return err
	}
	// Never call os.RemoveAll on a mountpoint: if unmount returns EBUSY,
	// RemoveAll would recursively wipe the mounted Slot B ESP. Only remove the
	// empty mountpoint dir (os.Remove) and temp backupDir after a confirmed unmount.
	defer func() {
		_ = f.syncFS(context.Background())
		if uerr := f.unmount(context.Background(), mnt); uerr != nil {
			if retErr == nil {
				retErr = uerr
			}
			return
		}
		_ = os.Remove(mnt)
		_ = os.RemoveAll(backupDir)
	}()

	// Back up asahi/ and vendorfw/ before removing anything on the ESP.
	for _, keep := range []string{"asahi", "vendorfw"} {
		if err := copyDirTree(filepath.Join(mnt, keep), filepath.Join(backupDir, keep)); err != nil {
			return fmt.Errorf("backup %s/: %w", keep, err)
		}
	}

	// Remove everything on the ESP except asahi/ and vendorfw/ (case-insensitive for FAT32).
	ents, err := os.ReadDir(mnt)
	if err != nil {
		return err
	}
	for _, e := range ents {
		if isPreservedESPEntry(e.Name()) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(mnt, e.Name())); err != nil {
			return fmt.Errorf("clean ESP %s: %w", e.Name(), err)
		}
	}

	// Extract payload ESP members according to the board layout.
	for member, relDst := range espLayout {
		if isPreservedESPPath(relDst) {
			continue
		}
		zf := zipIndex[member]
		if zf == nil {
			return fmt.Errorf("zip member %s missing", member)
		}
		dst := filepath.Join(mnt, filepath.FromSlash(relDst))
		if err := extractZipFile(zf, dst, 0o644); err != nil {
			return fmt.Errorf("extract %s -> %s: %w", member, relDst, err)
		}
	}

	// Verify preserved firmware directories are still intact (restore from backup if missing).
	for _, keep := range []string{"asahi", "vendorfw"} {
		if _, serr := os.Stat(filepath.Join(mnt, keep)); serr != nil {
			if rerr := copyDirTree(filepath.Join(backupDir, keep), filepath.Join(mnt, keep)); rerr != nil {
				return fmt.Errorf("restore %s/: %w", keep, rerr)
			}
		}
	}

	// Write omarchy/install.conf with format=1, encrypt=0, lane=<lane>.
	installConf, err := RenderInstallConf(lane)
	if err != nil {
		return err
	}
	confPath := filepath.Join(mnt, "omarchy", "install.conf")
	if err := os.MkdirAll(filepath.Dir(confPath), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(confPath, []byte(installConf), 0o644); err != nil {
		return err
	}

	// Append panic=10 and watchdog.open_timeout=N to Slot B's limine.conf
	// without touching UKI bytes.
	liminePath := filepath.Join(mnt, "limine.conf")
	limBytes, err := os.ReadFile(liminePath)
	if err != nil {
		return fmt.Errorf("read Slot B limine.conf: %w", err)
	}
	patched, err := InjectWatchdogCmdline(string(limBytes), openTimeoutSec)
	if err != nil {
		return fmt.Errorf("patch Slot B limine.conf: %w", err)
	}
	if err := os.WriteFile(liminePath, []byte(patched), 0o644); err != nil {
		return fmt.Errorf("write Slot B limine.conf: %w", err)
	}
	return nil
}

func streamZipMemberToDevice(ctx context.Context, zf *zip.File, devPath string) error {
	rc, err := zf.Open()
	if err != nil {
		return err
	}
	defer rc.Close()

	flags := os.O_WRONLY
	if st, serr := os.Stat(devPath); serr == nil && st.Mode()&os.ModeDevice != 0 {
		// O_EXCL on a Linux block device fails with EBUSY if the partition is
		// mounted or held by dm-crypt/LVM.
		flags |= os.O_EXCL
	}
	dst, err := os.OpenFile(devPath, flags, 0)
	if err != nil {
		return err
	}
	buf := make([]byte, streamCopyBufSize)
	var cerr error
	for {
		if err := ctx.Err(); err != nil {
			cerr = err
			break
		}
		n, rerr := rc.Read(buf)
		if n > 0 {
			if _, werr := dst.Write(buf[:n]); werr != nil {
				cerr = werr
				break
			}
		}
		if rerr != nil {
			if rerr != io.EOF {
				cerr = rerr
			}
			break
		}
	}
	serr := dst.Sync()
	clerr := dst.Close()
	if cerr != nil {
		return cerr
	}
	if serr != nil {
		return serr
	}
	return clerr
}

func (f *ABFlasher) mountAndInjectOverlay(ctx context.Context, cfg *ABConfig, spec ABRunSpec, copyWiFi bool, fetch Fetcher) (retErr error) {
	mnt, err := os.MkdirTemp("", "maclab-ab-root-")
	if err != nil {
		return err
	}

	if err := f.mount(ctx, "subvol=@,nodev,nosuid", f.partDev(cfg.RootPartUUID), mnt); err != nil {
		_ = os.Remove(mnt)
		return err
	}
	// Only remove the empty mountpoint dir after a confirmed unmount (never RemoveAll).
	defer func() {
		_ = f.syncFS(context.Background())
		if uerr := f.unmount(context.Background(), mnt); uerr != nil {
			if retErr == nil {
				retErr = uerr
			}
			return
		}
		_ = os.Remove(mnt)
	}()

	if err := f.btrfsResize(ctx, mnt); err != nil {
		f.logf("warning: btrfs filesystem resize max failed (continuing): %v", err)
	}

	selfBin := f.SelfBinary
	if selfBin == "" {
		selfBin, err = os.Executable()
		if err != nil {
			return fmt.Errorf("locate lab-agent binary: %w", err)
		}
	}
	wifiDir := f.WiFiDir
	if wifiDir == "" {
		wifiDir = "/etc/NetworkManager/system-connections"
	}
	bCache := f.BenchCache
	if bCache == "" {
		bCache = benchCache
	}
	return InjectSlotBOverlay(ctx, mnt, OverlayOptions{
		SelfBinary: selfBin,
		Spec:       spec,
		AllowLocal: f.AllowLocal,
		CopyWiFi:   copyWiFi,
		WiFiDir:    wifiDir,
		BenchCache: bCache,
		Fetch:      fetch,
		Log:        f.logf,
	})
}

// OverlayOptions configures what Slot A stages onto Slot B's mounted `@`.
type OverlayOptions struct {
	SelfBinary string
	Spec       ABRunSpec
	AllowLocal bool
	CopyWiFi   bool
	WiFiDir    string
	BenchCache string
	Fetch      Fetcher
	Log        func(string, ...any)
}

// ensureDirInsideRoot walks every component of relDir under root with Lstat so
// an absolute or escaping symlink inside Slot B's `@` image can never redirect
// overlay writes onto Slot A's filesystem.
func ensureDirInsideRoot(root, relDir string, perm os.FileMode) (string, error) {
	clean := path.Clean(strings.TrimPrefix(filepath.ToSlash(relDir), "/"))
	if clean == "." || clean == "" {
		return root, nil
	}
	if strings.HasPrefix(clean, "..") {
		return "", fmt.Errorf("unsafe overlay path %q", relDir)
	}
	cur := root
	for _, seg := range strings.Split(clean, "/") {
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			return "", fmt.Errorf("unsafe overlay path %q", relDir)
		}
		cur = filepath.Join(cur, seg)
		st, err := os.Lstat(cur)
		if err == nil {
			if st.Mode()&os.ModeSymlink != 0 {
				return "", fmt.Errorf("refusing symlink component %s inside Slot B @", cur)
			}
			if !st.IsDir() {
				return "", fmt.Errorf("expected directory at %s inside Slot B @", cur)
			}
			continue
		}
		if !os.IsNotExist(err) {
			return "", err
		}
		if err := os.Mkdir(cur, perm); err != nil {
			return "", err
		}
	}
	return cur, nil
}

// resolveFileInsideRoot ensures the parent directory chain has no symlinks and
// refuses if the final target path itself is a symlink or any other non-regular file.
func resolveFileInsideRoot(root, relFile string, dirPerm os.FileMode) (string, error) {
	clean := path.Clean(strings.TrimPrefix(filepath.ToSlash(relFile), "/"))
	if clean == "." || clean == "" || strings.HasPrefix(clean, "..") {
		return "", fmt.Errorf("unsafe overlay file %q", relFile)
	}
	dir, err := ensureDirInsideRoot(root, path.Dir(clean), dirPerm)
	if err != nil {
		return "", err
	}
	full := filepath.Join(dir, path.Base(clean))
	if err := refuseNonRegularTarget(full); err != nil {
		return "", err
	}
	return full, nil
}

// InjectSlotBOverlay stages the offline lab runner, test inputs, optional
// benchmark cache, optional Wi-Fi profiles (never labd secrets), and systemd
// units onto Slot B's mounted `@` root.
func InjectSlotBOverlay(ctx context.Context, slotBRoot string, o OverlayOptions) error {
	// 1. Remove interactive first-boot provisioning flag so Slot B does not block on TTY1
	//    (only if the path chain stays inside slotBRoot without following symlinks).
	if pending, err := resolveFileInsideRoot(slotBRoot, "var/lib/omarchy/provisioning/pending", 0o755); err == nil {
		_ = os.Remove(pending)
	}

	// 2. Stage lab-agent binary into Slot B.
	binDst, err := resolveFileInsideRoot(slotBRoot, strings.TrimPrefix(abSlotBBinPath, "/"), 0o755)
	if err != nil {
		return fmt.Errorf("stage lab-agent binary: %w", err)
	}
	if err := copyFileNoFollow(o.SelfBinary, binDst, 0o755); err != nil {
		return fmt.Errorf("stage lab-agent binary: %w", err)
	}

	// 3. Stage custom test scripts & payloads into /var/lib/maclab-ab/inputs/<sha256>
	//    so Slot B runs 100% offline.
	inputsDst, err := ensureDirInsideRoot(slotBRoot, strings.TrimPrefix(abSlotBInputsDir, "/"), 0o700)
	if err != nil {
		return err
	}
	needBench := false
	stagedTests := make([]api.TestSpec, len(o.Spec.Tests))
	copy(stagedTests, o.Spec.Tests)
	for i := range stagedTests {
		t := &stagedTests[i]
		if isBench(t.Builtin) {
			needBench = true
			benchDst, berr := ensureDirInsideRoot(slotBRoot, "var/cache/lab-bench", 0o755)
			if berr != nil {
				return fmt.Errorf("stage bench cache for %s: %w", t.Name, berr)
			}
			if err := stageBenchFilesForSlotB(ctx, *t, o.BenchCache, benchDst, o.Fetch); err != nil {
				return fmt.Errorf("stage bench cache for %s: %w", t.Name, err)
			}
		}
		if t.Script != "" {
			sha, err := stageOfflineInput(ctx, t.Script, inputsDst, o.AllowLocal, o.Fetch)
			if err != nil {
				return fmt.Errorf("stage script for test %s: %w", t.Name, err)
			}
			t.Script = sha
		}
		if len(t.Payload) > 0 {
			payloads := make([]api.PayloadFile, len(t.Payload))
			copy(payloads, t.Payload)
			for j := range payloads {
				sha, err := stageOfflineInput(ctx, payloads[j].SHA256, inputsDst, o.AllowLocal, o.Fetch)
				if err != nil {
					return fmt.Errorf("stage payload %s for test %s: %w", payloads[j].Name, t.Name, err)
				}
				payloads[j].SHA256 = sha
			}
			t.Payload = payloads
		}
	}
	o.Spec.Tests = stagedTests
	if needBench && o.Log != nil {
		o.Log("staged benchmark cache into Slot B /var/cache/lab-bench")
	}

	// 4. Optional NetworkManager Wi-Fi profiles ONLY (never copy VPN/WireGuard
	//    profiles, symlinks, /etc/maclab/agent.json, or labd secrets).
	if o.CopyWiFi && o.WiFiDir != "" {
		if ents, err := os.ReadDir(o.WiFiDir); err == nil {
			dstDir, derr := ensureDirInsideRoot(slotBRoot, "etc/NetworkManager/system-connections", 0o700)
			if derr != nil {
				return derr
			}
			for _, e := range ents {
				if e.IsDir() || !strings.HasSuffix(e.Name(), ".nmconnection") {
					continue
				}
				srcFile := filepath.Join(o.WiFiDir, e.Name())
				st, lerr := os.Lstat(srcFile)
				if lerr != nil || !st.Mode().IsRegular() {
					continue
				}
				raw, rerr := os.ReadFile(srcFile)
				if rerr != nil || !isWiFiNMConnection(raw) {
					continue
				}
				dstFile := filepath.Join(dstDir, e.Name())
				if err := writeFileNoFollow(dstFile, raw, 0o600); err != nil {
					return fmt.Errorf("copy Wi-Fi profile %s: %w", e.Name(), err)
				}
			}
		}
	}

	// 5. Write /var/lib/maclab-ab/run.json (zero secrets).
	specPath, err := resolveFileInsideRoot(slotBRoot, strings.TrimPrefix(abSlotBSpecPath, "/"), 0o755)
	if err != nil {
		return err
	}
	specBytes, err := json.MarshalIndent(o.Spec, "", "  ")
	if err != nil {
		return err
	}
	if err := writeFileNoFollow(specPath, append(specBytes, '\n'), 0o644); err != nil {
		return err
	}

	// 6. Install & enable Slot B systemd units (validating every final filename
	//    via resolveFileInsideRoot so pre-existing symlinks in Slot B @ cannot escape):
	//    - maclab-ab-deadline.service (starts early, opens /dev/watchdog0, enforces hard reboot ceiling)
	//    - maclab-ab-provision.service (after omarchy-mac-first-boot, before display-manager: creates disposable labtest user + autologin)
	//    - maclab-ab-runner.service (after provision & multi-user: runs tests, writes @log results, reboots back to Slot A)
	if _, err := ensureDirInsideRoot(slotBRoot, "etc/systemd/system", 0o755); err != nil {
		return err
	}
	wantsMulti, err := ensureDirInsideRoot(slotBRoot, "etc/systemd/system/multi-user.target.wants", 0o755)
	if err != nil {
		return err
	}
	wantsGraphical, err := ensureDirInsideRoot(slotBRoot, "etc/systemd/system/graphical.target.wants", 0o755)
	if err != nil {
		return err
	}
	wantsSysinit, err := ensureDirInsideRoot(slotBRoot, "etc/systemd/system/sysinit.target.wants", 0o755)
	if err != nil {
		return err
	}

	units := map[string]struct {
		body  string
		wants string
	}{
		"maclab-ab-deadline.service": {
			wants: wantsSysinit,
			body: fmt.Sprintf(`[Unit]
Description=Omarchy Mac Lab A/B Slot B hardware watchdog and hard reboot deadline
DefaultDependencies=no
After=local-fs.target
Before=sysinit.target

[Service]
Type=simple
ExecStart=%s ab-deadline --spec %s

[Install]
WantedBy=sysinit.target
`, abSlotBBinPath, abSlotBSpecPath),
		},
		"maclab-ab-provision.service": {
			wants: wantsMulti,
			body: fmt.Sprintf(`[Unit]
Description=Omarchy Mac Lab A/B Slot B disposable GUI user provisioning
After=omarchy-mac-first-boot.service local-fs.target
Before=display-manager.service greetd.service sddm.service

[Service]
Type=oneshot
ExecStart=%s ab-provision --spec %s
RemainAfterExit=yes

[Install]
WantedBy=multi-user.target
`, abSlotBBinPath, abSlotBSpecPath),
		},
		"maclab-ab-runner.service": {
			wants: wantsGraphical,
			body: fmt.Sprintf(`[Unit]
Description=Omarchy Mac Lab A/B Slot B offline test runner
After=omarchy-mac-first-boot.service maclab-ab-provision.service multi-user.target

[Service]
Type=simple
ExecStart=%s ab-run --spec %s

[Install]
WantedBy=graphical.target
`, abSlotBBinPath, abSlotBSpecPath),
		},
	}

	for name, u := range units {
		unitPath, err := resolveFileInsideRoot(slotBRoot, "etc/systemd/system/"+name, 0o755)
		if err != nil {
			return fmt.Errorf("resolve %s: %w", name, err)
		}
		if err := writeFileNoFollow(unitPath, []byte(u.body), 0o644); err != nil {
			return fmt.Errorf("write %s: %w", name, err)
		}
		linkPath := filepath.Join(u.wants, name)
		if st, serr := os.Lstat(linkPath); serr == nil && st.IsDir() {
			return fmt.Errorf("unexpected directory at %s inside Slot B @", linkPath)
		}
		_ = os.Remove(linkPath)
		if err := os.Symlink("../"+name, linkPath); err != nil {
			return fmt.Errorf("enable %s: %w", name, err)
		}
	}
	return nil
}

func refuseNonRegularTarget(dst string) error {
	st, err := os.Lstat(dst)
	if err == nil {
		if st.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing symlink target %s inside Slot B @", dst)
		}
		if !st.Mode().IsRegular() {
			return fmt.Errorf("refusing non-regular target %s (%s) inside Slot B @", dst, st.Mode().Type())
		}
		return nil
	}
	if !os.IsNotExist(err) {
		return err
	}
	return nil
}

// writeFileNoFollow writes data to dst without following a symlink or opening
// an existing non-regular target (e.g. device node or FIFO) at dst.
func writeFileNoFollow(dst string, data []byte, perm os.FileMode) error {
	if err := refuseNonRegularTarget(dst); err != nil {
		return err
	}
	f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|syscall.O_NOFOLLOW, perm)
	if err != nil {
		return err
	}
	if fi, serr := f.Stat(); serr != nil {
		_ = f.Close()
		return serr
	} else if !fi.Mode().IsRegular() {
		_ = f.Close()
		return fmt.Errorf("refusing non-regular target %s (%s) inside Slot B @", dst, fi.Mode().Type())
	}
	_, werr := f.Write(data)
	cerr := f.Close()
	if werr != nil {
		return werr
	}
	return cerr
}

// copyFileNoFollow copies regular file src into dst without following a symlink
// or opening an existing non-regular target (e.g. device node or FIFO) at dst.
func copyFileNoFollow(src, dst string, perm os.FileMode) error {
	if err := refuseNonRegularTarget(dst); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|syscall.O_NOFOLLOW, perm)
	if err != nil {
		return err
	}
	if fi, serr := out.Stat(); serr != nil {
		_ = out.Close()
		return serr
	} else if !fi.Mode().IsRegular() {
		_ = out.Close()
		return fmt.Errorf("refusing non-regular target %s (%s) inside Slot B @", dst, fi.Mode().Type())
	}
	_, cerr := io.Copy(out, in)
	cherr := out.Chmod(perm)
	clerr := out.Close()
	if cerr != nil {
		return cerr
	}
	if cherr != nil {
		return cherr
	}
	return clerr
}

func stageOfflineInput(ctx context.Context, ref, inputsDst string, allowLocal bool, fetch Fetcher) (string, error) {
	if reSHA256.MatchString(ref) {
		dst := filepath.Join(inputsDst, ref)
		if err := refuseNonRegularTarget(dst); err != nil {
			return "", err
		}
		if _, err := os.Lstat(dst); err == nil {
			return ref, nil
		}
		if fetch == nil {
			return "", fmt.Errorf("cannot fetch input %s without a labd Fetcher", ref)
		}
		// Fetch into a private Slot A temp directory first so fetch's .part file
		// can never follow a pre-existing symlink inside untrusted Slot B @.
		tmpDir, err := os.MkdirTemp("", "maclab-ab-fetch-")
		if err != nil {
			return "", err
		}
		defer os.RemoveAll(tmpDir)
		tmpFile := filepath.Join(tmpDir, ref)
		if err := fetch(ctx, ref, tmpFile); err != nil {
			return "", err
		}
		if err := copyFileNoFollow(tmpFile, dst, 0o600); err != nil {
			return "", err
		}
		return ref, nil
	}
	if !allowLocal {
		return "", fmt.Errorf("offline input %q must be a 64-hex sha256 artifact (local host paths refused)", ref)
	}
	st, err := os.Stat(ref)
	if err != nil || !st.Mode().IsRegular() {
		return "", fmt.Errorf("offline input %q is neither a 64-hex sha256 nor a regular local file", ref)
	}
	sha, err := fileSHA256(ref)
	if err != nil {
		return "", err
	}
	dst := filepath.Join(inputsDst, sha)
	if err := copyFileNoFollow(ref, dst, 0o600); err != nil {
		return "", err
	}
	return sha, nil
}

func stageBenchFilesForSlotB(ctx context.Context, t api.TestSpec, hostCache, slotBCache string, fetch Fetcher) error {
	list := bench.Builtins[t.Builtin]
	var s *sets.Set
	var files []sets.File
	var err error
	if t.Bench != nil {
		if s, err = benchSetNamed(t.Bench.Set); err == nil {
			files, err = bench.FilesOf(s, t.Bench.List, t.Bench.Metrics)
		}
	} else if s, err = benchSet(); err == nil {
		files = bench.Files(s, list)
	}
	if err != nil {
		return err
	}
	if err := os.MkdirAll(slotBCache, 0o755); err != nil {
		return err
	}
	for _, bf := range files {
		src := filepath.Join(hostCache, bf.SHA256)
		if _, err := os.Stat(src); err != nil {
			if fetch == nil {
				return fmt.Errorf("bench file %s (%s) not cached in %s and no Fetcher available", bf.ID, bf.SHA256, hostCache)
			}
			if err := os.MkdirAll(hostCache, 0o755); err != nil {
				return err
			}
			tmp := src + ".part"
			if ferr := fetch(ctx, bf.SHA256, tmp); ferr != nil {
				os.Remove(tmp)
				return ferr
			}
			got, herr := fileSHA256(tmp)
			if herr != nil || got != bf.SHA256 {
				os.Remove(tmp)
				return fmt.Errorf("bench file %s sha256 mismatch: got %s, want %s", bf.ID, got, bf.SHA256)
			}
			if err := os.Rename(tmp, src); err != nil {
				os.Remove(tmp)
				return err
			}
		}
		dst := filepath.Join(slotBCache, bf.SHA256)
		if err := copyFileNoFollow(src, dst, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// SaveABActiveState saves the active A/B run metadata in Slot A's WorkDir.
func SaveABActiveState(workDir string, st ABActiveState) error {
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return replaceFile(filepath.Join(workDir, abActiveStateFile), append(b, '\n'))
}

// LoadABActiveState reads the last flashed A/B run metadata from Slot A's WorkDir.
func LoadABActiveState(workDir string) (*ABActiveState, error) {
	b, err := os.ReadFile(filepath.Join(workDir, abActiveStateFile))
	if err != nil {
		return nil, err
	}
	var st ABActiveState
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, err
	}
	return &st, nil
}

func newABRunID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "ab-" + hex.EncodeToString(b[:])
}

func isWiFiNMConnection(data []byte) bool {
	inConn := false
	for _, rawLine := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			inConn = strings.EqualFold(strings.TrimSpace(line[1:len(line)-1]), "connection")
			continue
		}
		if !inConn {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(k), "type") {
			typ := strings.ToLower(strings.TrimSpace(v))
			return typ == "wifi" || typ == "802-11-wireless"
		}
	}
	return false
}

func isPreservedESPEntry(name string) bool {
	trimmed := strings.TrimRight(name, ". ")
	return strings.EqualFold(trimmed, "asahi") || strings.EqualFold(trimmed, "vendorfw")
}

func isPreservedESPPath(rel string) bool {
	first, _, _ := strings.Cut(strings.TrimPrefix(path.Clean(rel), "/"), "/")
	return isPreservedESPEntry(first)
}

func isPartUUIDMounted(partUUID string) (bool, string, error) {
	link := "/dev/disk/by-partuuid/" + strings.ToLower(strings.TrimSpace(partUUID))
	resolved, err := filepath.EvalSymlinks(link)
	if err != nil {
		if os.IsNotExist(err) {
			return false, "", fmt.Errorf("partition device %s does not exist", link)
		}
		return false, "", err
	}
	return isBlockDeviceInUse(link, resolved, "/proc/self/mountinfo", "/sys/class/block")
}

// isBlockDeviceInUse reports whether a block partition is directly mounted in
// mountinfo OR held by a kernel block holder (e.g. LUKS dm-crypt, LVM, md)
// under /sys/class/block/<dev>/holders. Checking holders prevents flashing
// over a LUKS-opened Slot A root whose mountinfo source is /dev/mapper/root.
func isBlockDeviceInUse(link, resolved, mountinfoPath, sysBlockDir string) (bool, string, error) {
	b, err := os.ReadFile(mountinfoPath)
	if err != nil {
		return false, "", err
	}
	for _, line := range strings.Split(string(b), "\n") {
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, " - ", 2)
		if len(parts) != 2 {
			continue
		}
		left := strings.Fields(parts[0])
		right := strings.Fields(parts[1])
		if len(left) < 5 || len(right) < 2 {
			continue
		}
		mountPoint := left[4]
		source := right[1]
		if source == resolved || source == link {
			return true, mountPoint, nil
		}
		if srcResolved, err := filepath.EvalSymlinks(source); err == nil && srcResolved == resolved {
			return true, mountPoint, nil
		}
	}
	if sysBlockDir != "" {
		holdersDir := filepath.Join(sysBlockDir, filepath.Base(resolved), "holders")
		if ents, rerr := os.ReadDir(holdersDir); rerr == nil && len(ents) > 0 {
			names := make([]string, 0, len(ents))
			for _, e := range ents {
				names = append(names, e.Name())
			}
			return true, "holder(" + strings.Join(names, ",") + ")", nil
		}
	}
	return false, "", nil
}

func extractZipFile(zf *zip.File, dst string, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	rc, err := zf.Open()
	if err != nil {
		return err
	}
	defer rc.Close()

	f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	_, cerr := io.Copy(f, rc)
	serr := f.Sync()
	clerr := f.Close()
	if cerr != nil {
		return cerr
	}
	if serr != nil {
		return serr
	}
	return clerr
}

func copyDirTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			link, err := os.Readlink(p)
			if err != nil {
				return err
			}
			_ = os.Remove(target)
			return os.Symlink(link, target)
		}
		if err := copyFile(p, target); err != nil {
			return err
		}
		return os.Chmod(target, info.Mode().Perm())
	})
}
