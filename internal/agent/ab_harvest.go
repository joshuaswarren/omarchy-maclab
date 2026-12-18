package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/omacom/omarchy-maclab/internal/api"
)

const (
	maxHarvestResultBytes    = 4 << 20   // 4 MiB cap on result.json
	maxHarvestDeadlineBytes  = 64 << 10  // 64 KiB cap on deadline.txt
	maxHarvestFirstBootBytes = 16 << 20  // 16 MiB cap on omarchy-mac-first-boot.log
	maxHarvestJournalBytes   = 16 << 20  // 16 MiB cap on journalctl -D output
	maxHarvestFileBytes      = 32 << 20  // 32 MiB cap per file under @log/maclab-ab/
	maxHarvestTotalBytes     = 128 << 20 // 128 MiB cap across all copied @log/maclab-ab/ files
	maxHarvestFiles          = 500       // max files copied from @log/maclab-ab/
	maxHarvestEntries        = 2000      // max total entries (files + dirs) visited under @log/maclab-ab/
)

var errNotRegularFile = errors.New("not a regular file")

// ABHarvester mounts Slot B's `@log` subvolume read-only from Slot A and
// collects the offline run's structured result, test outputs, screenshots,
// first-boot log, and systemd journal.
type ABHarvester struct {
	ConfigPath string
	WorkDir    string
	Log        func(string, ...any)

	// Optional size limits (0 uses package defaults; overridable in tests).
	MaxFileBytes    int64
	MaxTotalBytes   int64
	MaxJournalBytes int64
	MaxFiles        int
	MaxEntries      int

	// Injectable hooks for unit tests.
	PartDev      func(partUUID string) string
	CheckMounted func(partUUID string) (bool, string, error)
	Mount        func(ctx context.Context, opts, dev, target string) error
	Unmount      func(ctx context.Context, target string) error
	ReadJournal  func(ctx context.Context, journalDir string) ([]byte, error)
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
	if err := ctx.Err(); err != nil {
		return err
	}
	// Run mount with an uncanceled context so a cancel arriving after mount(2)
	// succeeds cannot leave Slot B @log mounted; unmount on any error or cancel.
	mctx := context.WithoutCancel(ctx)
	var err error
	if h.Mount != nil {
		err = h.Mount(mctx, opts, dev, target)
	} else {
		if out, cerr := exec.CommandContext(mctx, "mount", "-o", opts, dev, target).CombinedOutput(); cerr != nil {
			err = fmt.Errorf("mount -o %s %s %s: %v: %s", opts, dev, target, cerr, strings.TrimSpace(string(out)))
		}
	}
	if err != nil {
		_ = h.unmount(context.Background(), target)
		return err
	}
	if cerr := ctx.Err(); cerr != nil {
		_ = h.unmount(context.Background(), target)
		return cerr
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

func (h *ABHarvester) maxFileBytes() int64 {
	if h.MaxFileBytes > 0 {
		return h.MaxFileBytes
	}
	return maxHarvestFileBytes
}

func (h *ABHarvester) maxTotalBytes() int64 {
	if h.MaxTotalBytes > 0 {
		return h.MaxTotalBytes
	}
	return maxHarvestTotalBytes
}

func (h *ABHarvester) maxJournalBytes() int64 {
	if h.MaxJournalBytes > 0 {
		return h.MaxJournalBytes
	}
	return maxHarvestJournalBytes
}

func (h *ABHarvester) maxFiles() int {
	if h.MaxFiles > 0 {
		return h.MaxFiles
	}
	return maxHarvestFiles
}

func (h *ABHarvester) maxEntries() int {
	if h.MaxEntries > 0 {
		return h.MaxEntries
	}
	return maxHarvestEntries
}

func (h *ABHarvester) readJournal(ctx context.Context, journalDir string) ([]byte, bool, error) {
	if h.ReadJournal != nil {
		out, err := h.ReadJournal(ctx, journalDir)
		if err != nil {
			return nil, false, err
		}
		capped, trunc := capBytes(out, h.maxJournalBytes())
		return capped, trunc, nil
	}
	cmd := exec.CommandContext(ctx, "journalctl", "-D", journalDir, "--no-pager")
	buf := &cappedBuffer{limit: h.maxJournalBytes()}
	cmd.Stdout = buf
	cmd.Stderr = buf
	err := cmd.Run()
	out := buf.Bytes()
	if err != nil && len(out) == 0 {
		return nil, false, err
	}
	return out, buf.truncated, nil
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

	// Mount read-only without nologreplay so btrfs replays any dirty log tree
	// on disposable Slot B and preserves the last ~30s of journal after a crash
	// or OOB hard reset.
	if err := h.mount(ctx, "ro,subvol=@log", h.partDev(cfg.RootPartUUID), mnt); err != nil {
		_ = os.Remove(mnt)
		return nil, fmt.Errorf("mount Slot B @log read-only: %w", err)
	}
	defer func() {
		if h.unmount(context.Background(), mnt) == nil {
			_ = os.Remove(mnt)
		}
	}()

	if outDir != "" {
		if err := os.MkdirAll(outDir, 0o755); err != nil {
			return nil, err
		}
	}

	res := &api.ImageHarvestResult{RunID: wantRunID}
	abDir := filepath.Join(mnt, "maclab-ab")
	staleRun := false

	// Require @log/maclab-ab (if present) to be a real directory, never a symlink.
	abDirOK := false
	if st, serr := os.Lstat(abDir); serr == nil {
		if st.Mode()&os.ModeSymlink != 0 || !st.IsDir() {
			res.Error = "Slot B @log/maclab-ab is not a real directory (refusing symlink)"
		} else {
			abDirOK = true
		}
	}

	// 1. Read structured result.json if Slot B completed its test runner
	//    (regular file only, never follow symlinks from Slot B @log).
	resultFile := filepath.Join(abDir, "result.json")
	if abDirOK {
		if b, rerr := readRegularFileCapped(resultFile, maxHarvestResultBytes); rerr == nil {
			var parsed api.ImageHarvestResult
			if uerr := json.Unmarshal(b, &parsed); uerr != nil {
				res.Error = fmt.Sprintf("corrupt Slot B result.json: %v", uerr)
			} else if wantRunID != "" && parsed.RunID != wantRunID {
				staleRun = true
				res.Error = fmt.Sprintf("Slot B @log holds stale run %q (expected %q): Slot B did not finish this run", parsed.RunID, wantRunID)
			} else {
				*res = parsed
				res.ReachedSlotB = true
			}
		} else if !os.IsNotExist(rerr) {
			res.Error = fmt.Sprintf("read Slot B result.json: %v", rerr)
		}
	}

	// 2. Check for hard deadline marker (regular file only, and ignore if @log is a stale run).
	if abDirOK && !staleRun {
		if b, derr := readRegularFileCapped(filepath.Join(abDir, "deadline.txt"), maxHarvestDeadlineBytes); derr == nil && len(b) > 0 {
			msg := strings.TrimSpace(string(b))
			if wantRunID == "" || !strings.Contains(msg, "Slot B run ") || strings.Contains(msg, "Slot B run "+wantRunID+" ") {
				res.DeadlineHit = true
				res.ReachedSlotB = true
				if res.Error == "" {
					res.Error = msg
				}
			}
		}
	}

	// 3. Copy bounded regular files only from @log/maclab-ab/ into outDir (never copy
	//    symlinks, which uploadDir would otherwise follow on Slot A).
	var copyErrs []string
	var truncated []string
	if outDir != "" {
		if abDirOK {
			truncTree, omitted, cerr := copyRegularDirTreeCapped(ctx, abDir, outDir, h.maxFileBytes(), h.maxTotalBytes(), h.maxFiles(), h.maxEntries())
			truncated = append(truncated, truncTree...)
			if omitted {
				truncated = append(truncated, "<omitted: harvest cap reached>")
			}
			if cerr != nil {
				copyErrs = append(copyErrs, fmt.Sprintf("copy @log/maclab-ab: %v", cerr))
			}
		}
		// Copy omarchy-mac-first-boot.log if it is a regular file (bounded, never follow symlinks).
		fbLog := filepath.Join(mnt, "omarchy-mac-first-boot.log")
		fbLimit := min(maxHarvestFirstBootBytes, h.maxFileBytes())
		if _, fbTrunc, cerr := copyRegularFileCapped(fbLog, filepath.Join(outDir, "omarchy-mac-first-boot.log"), fbLimit); cerr != nil && !os.IsNotExist(cerr) {
			if errors.Is(cerr, errNotRegularFile) {
				if h.Log != nil {
					h.Log("warning: skipping non-regular omarchy-mac-first-boot.log: %v", cerr)
				}
			} else {
				copyErrs = append(copyErrs, fmt.Sprintf("copy omarchy-mac-first-boot.log: %v", cerr))
			}
		} else if cerr == nil && fbTrunc {
			truncated = append(truncated, "omarchy-mac-first-boot.log")
		}
	}

	// 4. Harvest Slot B's systemd journal from @log/journal (works even if Slot B
	//    crashed or hung before maclab-ab-runner.service started).
	journalDir := filepath.Join(mnt, "journal")
	if st, jstErr := os.Lstat(journalDir); jstErr == nil && st.Mode()&os.ModeSymlink == 0 && st.IsDir() {
		if ents, jerr := os.ReadDir(journalDir); jerr == nil && len(ents) > 0 {
			if jout, jtrunc, rerr := h.readJournal(ctx, journalDir); rerr == nil && len(strings.TrimSpace(string(jout))) > 0 {
				if !staleRun {
					res.ReachedSlotB = true
				}
				if jtrunc {
					truncated = append(truncated, "slotb-journal.txt")
				}
				if outDir != "" {
					if werr := os.WriteFile(filepath.Join(outDir, "slotb-journal.txt"), jout, 0o644); werr != nil {
						copyErrs = append(copyErrs, fmt.Sprintf("write slotb-journal.txt: %v", werr))
					}
				}
			}
		}
	}
	if len(copyErrs) > 0 {
		msg := strings.Join(copyErrs, "; ")
		if h.Log != nil {
			h.Log("error: harvest copy errors: %s", msg)
		}
		return nil, fmt.Errorf("harvest copy error: %s", msg)
	}
	if len(truncated) > 0 {
		sort.Strings(truncated)
		res.TruncatedFiles = truncated
	}

	if !res.ReachedSlotB && res.Error == "" {
		res.Error = "Slot B never wrote @log/maclab-ab or @log/journal (early boot/Stage 2/kernel failure before root mount)"
	} else if res.ReachedSlotB && (!abDirOK || !fileExists(resultFile)) && res.Error == "" {
		res.Error = "Slot B reached userspace journal but did not complete maclab-ab-runner.service (see slotb-journal.txt)"
	}

	if outDir != "" {
		res.Files = collectRelativeFiles(outDir)
	}
	return res, nil
}

func fileExists(p string) bool {
	st, err := os.Lstat(p)
	return err == nil && st.Mode().IsRegular()
}

func readRegularFileCapped(p string, limit int64) ([]byte, error) {
	st, err := os.Lstat(p)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", filepath.Base(p))
	}
	if st.Size() > limit {
		return nil, fmt.Errorf("%s exceeds %d byte limit", filepath.Base(p), limit)
	}
	return os.ReadFile(p)
}

// cappedBuffer collects up to limit bytes and discards any excess without OOM.
type cappedBuffer struct {
	buf       bytes.Buffer
	limit     int64
	truncated bool
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if c.limit <= 0 {
		return n, nil
	}
	rem := c.limit - int64(c.buf.Len())
	if rem <= 0 {
		c.truncated = true
		return n, nil
	}
	if int64(len(p)) > rem {
		_, _ = c.buf.Write(p[:rem])
		c.truncated = true
		return n, nil
	}
	_, _ = c.buf.Write(p)
	return n, nil
}

func (c *cappedBuffer) Bytes() []byte {
	b := c.buf.Bytes()
	if c.truncated {
		b = append(b, []byte("\n... [truncated at harvest journal limit]\n")...)
	}
	return b
}

func capBytes(b []byte, limit int64) ([]byte, bool) {
	if limit <= 0 || int64(len(b)) <= limit {
		return b, false
	}
	out := append([]byte(nil), b[:limit]...)
	return append(out, []byte("\n... [truncated at harvest journal limit]\n")...), true
}

func copyRegularFileCapped(src, dst string, limit int64) (int64, bool, error) {
	st, err := os.Lstat(src)
	if err != nil {
		return 0, false, err
	}
	if st.Mode()&os.ModeSymlink != 0 || !st.Mode().IsRegular() {
		return 0, false, fmt.Errorf("%s is %w", filepath.Base(src), errNotRegularFile)
	}
	in, err := os.Open(src)
	if err != nil {
		return 0, false, err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return 0, false, err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, st.Mode().Perm()&0o644)
	if err != nil {
		return 0, false, err
	}
	n, cerr := io.Copy(out, io.LimitReader(in, limit))
	truncated := st.Size() > limit
	if !truncated && cerr == nil {
		var extra [1]byte
		if k, _ := in.Read(extra[:]); k > 0 {
			truncated = true
		}
	}
	clerr := out.Close()
	if cerr != nil {
		return n, truncated, cerr
	}
	return n, truncated, clerr
}

// copyRegularDirTreeCapped copies only regular files and real subdirectories
// from src into dst, skipping symlinks and special files, enforcing per-file,
// total-byte, total-file, and total-entry caps, honoring ctx cancellation, and
// reporting truncated file paths and whether remaining entries were omitted.
func copyRegularDirTreeCapped(ctx context.Context, src, dst string, maxFile, maxTotal int64, maxFiles, maxEntries int) (truncated []string, omitted bool, err error) {
	var totalBytes int64
	var fileCount int
	var entryCount int
	err = filepath.WalkDir(src, func(p string, d os.DirEntry, werr error) error {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if werr != nil {
			return werr
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		rel, rerr := filepath.Rel(src, p)
		if rerr != nil {
			return rerr
		}
		if rel == "." {
			return nil
		}
		entryCount++
		if maxEntries > 0 && entryCount > maxEntries {
			omitted = true
			return filepath.SkipAll
		}
		if maxFiles > 0 && fileCount >= maxFiles {
			omitted = true
			return filepath.SkipAll
		}
		if maxTotal > 0 && totalBytes >= maxTotal {
			omitted = true
			return filepath.SkipAll
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		limit := maxFile
		if maxTotal > 0 && maxTotal-totalBytes < limit {
			limit = maxTotal - totalBytes
		}
		if limit <= 0 {
			omitted = true
			return filepath.SkipAll
		}
		n, wasTrunc, cerr := copyRegularFileCapped(p, target, limit)
		if cerr != nil {
			if st, lerr := os.Lstat(p); lerr == nil && (st.Mode()&os.ModeSymlink != 0 || !st.Mode().IsRegular()) {
				return nil
			}
			return cerr
		}
		if wasTrunc {
			truncated = append(truncated, filepath.ToSlash(rel))
		}
		totalBytes += n
		fileCount++
		return nil
	})
	return truncated, omitted, err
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
