package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/omacom/omarchy-maclab/internal/api"
)

// ABHarvester mounts Slot B's `@log` subvolume read-only from Slot A and
// collects the offline run's structured result, test outputs, screenshots,
// first-boot log, and systemd journal.
type ABHarvester struct {
	ConfigPath string
	WorkDir    string
	Log        func(string, ...any)

	// Injectable hooks for unit tests.
	PartDev       func(partUUID string) string
	CheckMounted  func(partUUID string) (bool, string, error)
	Mount         func(ctx context.Context, opts, dev, target string) error
	Unmount       func(ctx context.Context, target string) error
	ReadJournal   func(ctx context.Context, journalDir string) ([]byte, error)
}

func (h *ABHarvester) configPath() string {
	if h.ConfigPath != "" {
		return h.ConfigPath
	}
	return ABConfigPath
}

func (h *ABHarvester) workDir() string {
	if h.WorkDir != "" {
		return h.WorkDir
	}
	return "/var/lib/maclab"
}

func (h *ABHarvester) partDev(partUUID string) string {
	if h.PartDev != nil {
		return h.PartDev(partUUID)
	}
	return "/dev/disk/by-partuuid/" + strings.ToLower(partUUID)
}

func (h *ABHarvester) checkMounted(partUUID string) (bool, string, error) {
	if h.CheckMounted != nil {
		return h.CheckMounted(partUUID)
	}
	return isPartUUIDMounted(partUUID)
}

func (h *ABHarvester) mount(ctx context.Context, opts, dev, target string) error {
	if h.Mount != nil {
		return h.Mount(ctx, opts, dev, target)
	}
	if out, err := exec.CommandContext(ctx, "mount", "-o", opts, dev, target).CombinedOutput(); err != nil {
		return fmt.Errorf("mount -o %s %s %s: %v: %s", opts, dev, target, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (h *ABHarvester) unmount(ctx context.Context, target string) error {
	if h.Unmount != nil {
		return h.Unmount(ctx, target)
	}
	if out, err := exec.CommandContext(ctx, "umount", target).CombinedOutput(); err != nil {
		return fmt.Errorf("umount %s: %v: %s", target, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (h *ABHarvester) readJournal(ctx context.Context, journalDir string) ([]byte, error) {
	if h.ReadJournal != nil {
		return h.ReadJournal(ctx, journalDir)
	}
	out, err := exec.CommandContext(ctx, "journalctl", "-D", journalDir, "--no-pager").CombinedOutput()
	if err != nil && len(out) == 0 {
		return nil, err
	}
	return out, nil
}

// Harvest mounts Slot B's `@log` read-only, copies artifacts into outDir, and
// returns the structured ImageHarvestResult. If wantRunID is empty, it falls
// back to the RunID saved in Slot A's ab-active.json.
func (h *ABHarvester) Harvest(ctx context.Context, wantRunID, outDir string) (*api.ImageHarvestResult, error) {
	cfg, err := LoadABConfig(h.configPath())
	if err != nil {
		return nil, fmt.Errorf("load %s: %w", h.configPath(), err)
	}
	if wantRunID == "" {
		if active, aerr := LoadABActiveState(h.workDir()); aerr == nil {
			wantRunID = active.RunID
		}
	}

	if mounted, mp, err := h.checkMounted(cfg.RootPartUUID); err != nil {
		return nil, fmt.Errorf("check mount state for Slot B Root (%s): %w", cfg.RootPartUUID, err)
	} else if mounted {
		return nil, fmt.Errorf("Slot B Root (%s) is already mounted at %s; refuse to harvest while mounted", cfg.RootPartUUID, mp)
	}

	mnt, err := os.MkdirTemp("", "maclab-ab-log-ro-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(mnt)

	if err := h.mount(ctx, "ro,subvol=@log", h.partDev(cfg.RootPartUUID), mnt); err != nil {
		return nil, fmt.Errorf("mount Slot B @log read-only: %w", err)
	}
	defer func() { _ = h.unmount(context.Background(), mnt) }()

	if outDir != "" {
		if err := os.MkdirAll(outDir, 0o755); err != nil {
			return nil, err
		}
	}

	res := &api.ImageHarvestResult{RunID: wantRunID}
	abDir := filepath.Join(mnt, "maclab-ab")

	// 1. Read structured result.json if Slot B completed its test runner.
	resultFile := filepath.Join(abDir, "result.json")
	if b, rerr := os.ReadFile(resultFile); rerr == nil {
		var parsed api.ImageHarvestResult
		if uerr := json.Unmarshal(b, &parsed); uerr != nil {
			res.Error = fmt.Sprintf("corrupt Slot B result.json: %v", uerr)
		} else if wantRunID != "" && parsed.RunID != wantRunID {
			res.Error = fmt.Sprintf("Slot B @log holds stale run %q (expected %q): Slot B did not finish this run", parsed.RunID, wantRunID)
		} else {
			*res = parsed
			res.ReachedSlotB = true
		}
	} else if !os.IsNotExist(rerr) {
		res.Error = fmt.Sprintf("read Slot B result.json: %v", rerr)
	}

	// 2. Check for hard deadline marker.
	if b, derr := os.ReadFile(filepath.Join(abDir, "deadline.txt")); derr == nil && len(b) > 0 {
		res.DeadlineHit = true
		res.ReachedSlotB = true
		if res.Error == "" {
			res.Error = strings.TrimSpace(string(b))
		}
	}

	// 3. Copy all files from @log/maclab-ab/ into outDir.
	if outDir != "" {
		if _, serr := os.Stat(abDir); serr == nil {
			_ = copyDirTree(abDir, outDir)
		}
		// Copy omarchy-mac-first-boot.log if present.
		fbLog := filepath.Join(mnt, "omarchy-mac-first-boot.log")
		if _, serr := os.Stat(fbLog); serr == nil {
			_ = copyFile(fbLog, filepath.Join(outDir, "omarchy-mac-first-boot.log"))
		}
	}

	// 4. Harvest Slot B's systemd journal from @log/journal (works even if Slot B
	//    crashed or hung before maclab-ab-runner.service started).
	journalDir := filepath.Join(mnt, "journal")
	if ents, jerr := os.ReadDir(journalDir); jerr == nil && len(ents) > 0 {
		if jout, rerr := h.readJournal(ctx, journalDir); rerr == nil && len(strings.TrimSpace(string(jout))) > 0 {
			res.ReachedSlotB = true
			if outDir != "" {
				_ = os.WriteFile(filepath.Join(outDir, "slotb-journal.txt"), jout, 0o644)
			}
		}
	}

	if !res.ReachedSlotB && res.Error == "" {
		res.Error = "Slot B never wrote @log/maclab-ab or @log/journal (early boot/Stage 2/kernel failure before root mount)"
	} else if res.ReachedSlotB && !fileExists(resultFile) && res.Error == "" {
		res.Error = "Slot B reached userspace journal but did not complete maclab-ab-runner.service (see slotb-journal.txt)"
	}

	if outDir != "" {
		res.Files = collectRelativeFiles(outDir)
	}
	return res, nil
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular()
}

func collectRelativeFiles(dir string) []string {
	var files []string
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if rel, rerr := filepath.Rel(dir, p); rerr == nil {
			files = append(files, filepath.ToSlash(rel))
		}
		return nil
	})
	sort.Strings(files)
	return files
}
