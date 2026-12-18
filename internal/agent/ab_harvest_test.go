package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/omacom/omarchy-maclab/internal/api"
)

func TestABHarvesterScenarios(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	setupHarvester := func(t *testing.T, logRoot string, journal string, mounted bool) *ABHarvester {
		t.Helper()
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "ab.json")
		workDir := filepath.Join(dir, "work")
		cfg := ABConfig{
			Version:      1,
			SlotAIndex:   "2",
			SlotBIndex:   "3",
			StubVGID:     "EF3AAD5E-0B1C-4B5C-BA85-F5CB8E2B1E08",
			DeviceClass:  "j815ap",
			ChipID:       0x8142,
			Stage1Mode:   Stage1ModeMachO,
			ESPPartUUID:  "191f1ccf-9e6f-4d2b-bcf8-58f55f8a3d92",
			BootPartUUID: "4b0bb0c8-0649-47d1-927b-66ad2711115f",
			RootPartUUID: "fa2cde06-09bb-40ee-b228-7287c6f835d7",
		}
		if err := SaveABConfig(cfgPath, &cfg); err != nil {
			t.Fatal(err)
		}
		_ = SaveABActiveState(workDir, ABActiveState{RunID: "ab-expected"})
		return &ABHarvester{
			ConfigPath: cfgPath,
			WorkDir:    workDir,
			PartDev:    func(pu string) string { return logRoot },
			CheckMounted: func(pu string) (bool, string, error) {
				if mounted {
					return true, "/mnt/busy", nil
				}
				return false, "", nil
			},
			Mount: func(ctx context.Context, opts, dev, target string) error {
				if opts != "ro,subvol=@log" {
					t.Errorf("mount opts = %q, want ro,subvol=@log", opts)
				}
				return copyDirTree(logRoot, target)
			},
			Unmount: func(ctx context.Context, target string) error {
				if ents, err := os.ReadDir(target); err == nil {
					for _, ent := range ents {
						_ = os.RemoveAll(filepath.Join(target, ent.Name()))
					}
				}
				return nil
			},
			ReadJournal: func(ctx context.Context, journalDir string) ([]byte, error) {
				return []byte(journal), nil
			},
		}
	}

	t.Run("happy path harvests result, screenshots, first-boot log, and journal", func(t *testing.T) {
		logRoot := t.TempDir()
		_ = os.MkdirAll(filepath.Join(logRoot, "maclab-ab/test-gui-smoke"), 0o755)
		_ = os.MkdirAll(filepath.Join(logRoot, "journal/abc123"), 0o755)
		want := api.ImageHarvestResult{
			RunID:         "ab-expected",
			ReachedSlotB:  true,
			Kernel:        "7.3.0-14-1-ARCH",
			DTEspPartUUID: "191f1ccf-9e6f-4d2b-bcf8-58f55f8a3d92",
			EncryptPhase:  "declined",
			FirstBootDone: true,
			BootCheckOK:   true,
			DesktopReady:  true,
			Tests:         []api.TestResult{{Name: "gui-smoke", Passed: true}},
		}
		b, _ := json.Marshal(want)
		_ = os.WriteFile(filepath.Join(logRoot, "maclab-ab/result.json"), b, 0o644)
		_ = os.WriteFile(filepath.Join(logRoot, "maclab-ab/test-gui-smoke/screenshot.png"), []byte("png"), 0o644)
		_ = os.WriteFile(filepath.Join(logRoot, "omarchy-mac-first-boot.log"), []byte("first-boot ok\n"), 0o644)

		outDir := filepath.Join(t.TempDir(), "harvested")
		h := setupHarvester(t, logRoot, "Dec 14 slotb systemd[1]: Reached target Graphical Interface.\n", false)
		got, err := h.Harvest(context.Background(), "", outDir)
		if err != nil {
			t.Fatalf("Harvest: %v", err)
		}
		if !got.ReachedSlotB || !got.BootCheckOK || !got.DesktopReady || got.Error != "" {
			t.Fatalf("unexpected harvest result: %+v", got)
		}
		for _, f := range []string{"result.json", "test-gui-smoke/screenshot.png", "omarchy-mac-first-boot.log", "slotb-journal.txt"} {
			if _, err := os.Stat(filepath.Join(outDir, f)); err != nil {
				t.Errorf("missing harvested file %s: %v", f, err)
			}
		}
	})

	t.Run("stale RunID rejected even when journal and deadline exist", func(t *testing.T) {
		logRoot := t.TempDir()
		_ = os.MkdirAll(filepath.Join(logRoot, "maclab-ab"), 0o755)
		_ = os.MkdirAll(filepath.Join(logRoot, "journal/abc123"), 0o755)
		stale, _ := json.Marshal(api.ImageHarvestResult{RunID: "ab-old-run", ReachedSlotB: true, BootCheckOK: true})
		_ = os.WriteFile(filepath.Join(logRoot, "maclab-ab/result.json"), stale, 0o644)
		_ = os.WriteFile(filepath.Join(logRoot, "maclab-ab/deadline.txt"), []byte("maclab-ab-deadline: Slot B run ab-old-run exceeded 15m\n"), 0o644)

		h := setupHarvester(t, logRoot, "old journal line\n", false)
		got, err := h.Harvest(context.Background(), "ab-expected", t.TempDir())
		if err != nil {
			t.Fatalf("Harvest: %v", err)
		}
		if got.ReachedSlotB || got.DeadlineHit || !strings.Contains(got.Error, "stale run") {
			t.Fatalf("expected stale run error with ReachedSlotB=false DeadlineHit=false, got %+v", got)
		}
	})

	t.Run("symlinks in Slot B @log are never followed or copied to Slot A outDir", func(t *testing.T) {
		secretFile := filepath.Join(t.TempDir(), "agent-secret.json")
		_ = os.WriteFile(secretFile, []byte(`{"secret":"top-secret-token"}`), 0o600)

		logRoot := t.TempDir()
		_ = os.MkdirAll(filepath.Join(logRoot, "maclab-ab"), 0o755)
		want, _ := json.Marshal(api.ImageHarvestResult{RunID: "ab-expected", ReachedSlotB: true, FirstBootDone: true})
		_ = os.WriteFile(filepath.Join(logRoot, "maclab-ab/result.json"), want, 0o644)
		if err := os.Symlink(secretFile, filepath.Join(logRoot, "maclab-ab/leak.txt")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(secretFile, filepath.Join(logRoot, "omarchy-mac-first-boot.log")); err != nil {
			t.Fatal(err)
		}

		outDir := filepath.Join(t.TempDir(), "harvested")
		h := setupHarvester(t, logRoot, "", false)
		got, err := h.Harvest(context.Background(), "ab-expected", outDir)
		if err != nil {
			t.Fatalf("Harvest: %v", err)
		}
		if !got.ReachedSlotB {
			t.Fatalf("expected ReachedSlotB=true, got %+v", got)
		}
		for _, forbidden := range []string{"leak.txt", "omarchy-mac-first-boot.log"} {
			if _, err := os.Lstat(filepath.Join(outDir, forbidden)); !os.IsNotExist(err) {
				t.Errorf("symlink %s must not be copied into outDir (err=%v)", forbidden, err)
			}
		}
	})

	t.Run("early crash without result.json still harvests journal", func(t *testing.T) {
		logRoot := t.TempDir()
		_ = os.MkdirAll(filepath.Join(logRoot, "journal/abc123"), 0o755)
		outDir := t.TempDir()

		h := setupHarvester(t, logRoot, "kernel panic log line\n", false)
		got, err := h.Harvest(context.Background(), "ab-expected", outDir)
		if err != nil {
			t.Fatalf("Harvest: %v", err)
		}
		if !got.ReachedSlotB || !strings.Contains(got.Error, "did not complete") {
			t.Fatalf("unexpected result: %+v", got)
		}
		if b, err := os.ReadFile(filepath.Join(outDir, "slotb-journal.txt")); err != nil || !strings.Contains(string(b), "kernel panic") {
			t.Fatalf("expected journal harvested, got %v %q", err, string(b))
		}
	})

	t.Run("refuses harvest when Slot B root is mounted", func(t *testing.T) {
		h := setupHarvester(t, t.TempDir(), "", true)
		if _, err := h.Harvest(context.Background(), "ab-expected", t.TempDir()); err == nil {
			t.Fatal("expected mounted refusal")
		}
	})

	t.Run("symlinked maclab-ab parent directory is refused", func(t *testing.T) {
		outside := t.TempDir()
		_ = os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("nope"), 0o600)
		logRoot := t.TempDir()
		if err := os.Symlink(outside, filepath.Join(logRoot, "maclab-ab")); err != nil {
			t.Fatal(err)
		}
		outDir := filepath.Join(t.TempDir(), "harvested")
		h := setupHarvester(t, logRoot, "", false)
		got, err := h.Harvest(context.Background(), "ab-expected", outDir)
		if err != nil {
			t.Fatalf("Harvest: %v", err)
		}
		if got.ReachedSlotB || !strings.Contains(got.Error, "not a real directory") {
			t.Fatalf("expected symlinked maclab-ab refusal, got %+v", got)
		}
		if _, err := os.Lstat(filepath.Join(outDir, "secret.txt")); !os.IsNotExist(err) {
			t.Error("files inside symlinked maclab-ab must not be copied")
		}
	})

	t.Run("harvest enforces file, total, first-boot, and journal size caps", func(t *testing.T) {
		logRoot := t.TempDir()
		_ = os.MkdirAll(filepath.Join(logRoot, "maclab-ab"), 0o755)
		_ = os.MkdirAll(filepath.Join(logRoot, "journal/abc123"), 0o755)
		want, _ := json.Marshal(api.ImageHarvestResult{RunID: "ab-expected", ReachedSlotB: true, FirstBootDone: true})
		_ = os.WriteFile(filepath.Join(logRoot, "maclab-ab/result.json"), want, 0o644)
		_ = os.WriteFile(filepath.Join(logRoot, "maclab-ab/huge.log"), []byte(strings.Repeat("A", 4096)), 0o644)
		_ = os.WriteFile(filepath.Join(logRoot, "maclab-ab/extra.log"), []byte(strings.Repeat("B", 4096)), 0o644)
		_ = os.WriteFile(filepath.Join(logRoot, "omarchy-mac-first-boot.log"), []byte(strings.Repeat("F", 4096)), 0o644)

		outDir := filepath.Join(t.TempDir(), "harvested")
		h := setupHarvester(t, logRoot, strings.Repeat("J", 4096), false)
		h.MaxFileBytes = 256
		h.MaxTotalBytes = 400
		h.MaxJournalBytes = 128
		h.MaxFiles = 10

		got, err := h.Harvest(context.Background(), "ab-expected", outDir)
		if err != nil {
			t.Fatalf("Harvest: %v", err)
		}
		if st, err := os.Stat(filepath.Join(outDir, "huge.log")); err != nil || st.Size() > 256 {
			t.Errorf("huge.log size = %v err=%v, want <= 256", st, err)
		}
		if st, err := os.Stat(filepath.Join(outDir, "omarchy-mac-first-boot.log")); err != nil || st.Size() > 256 {
			t.Errorf("first-boot log size = %v err=%v, want <= 256", st, err)
		}
		if b, err := os.ReadFile(filepath.Join(outDir, "slotb-journal.txt")); err != nil || !strings.Contains(string(b), "truncated") || len(b) > 256 {
			t.Errorf("slotb-journal.txt not capped/truncated: len=%d err=%v", len(b), err)
		}
		truncJoin := strings.Join(got.TruncatedFiles, ",")
		for _, wantTrunc := range []string{"huge.log", "omarchy-mac-first-boot.log", "slotb-journal.txt"} {
			if !strings.Contains(truncJoin, wantTrunc) {
				t.Errorf("TruncatedFiles = %v, want %q reported", got.TruncatedFiles, wantTrunc)
			}
		}
	})

	t.Run("harvest caps directory entries and honors canceled context", func(t *testing.T) {
		logRoot := t.TempDir()
		_ = os.MkdirAll(filepath.Join(logRoot, "maclab-ab"), 0o755)
		want, _ := json.Marshal(api.ImageHarvestResult{RunID: "ab-expected", ReachedSlotB: true, FirstBootDone: true})
		_ = os.WriteFile(filepath.Join(logRoot, "maclab-ab/result.json"), want, 0o644)
		for i := 0; i < 20; i++ {
			_ = os.MkdirAll(filepath.Join(logRoot, "maclab-ab", "dir-"+strings.Repeat("d", i+1)), 0o755)
		}

		outDir := filepath.Join(t.TempDir(), "harvested")
		h := setupHarvester(t, logRoot, "", false)
		h.MaxEntries = 5
		got, err := h.Harvest(context.Background(), "ab-expected", outDir)
		if err != nil {
			t.Fatalf("Harvest: %v", err)
		}
		ents, _ := os.ReadDir(outDir)
		if len(ents) > 5 {
			t.Fatalf("expected <= 5 copied entries under MaxEntries=5, got %d", len(ents))
		}
		if !strings.Contains(strings.Join(got.TruncatedFiles, ","), "omitted") {
			t.Errorf("expected omitted marker in TruncatedFiles, got %v", got.TruncatedFiles)
		}

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := h.Harvest(ctx, "ab-expected", filepath.Join(t.TempDir(), "canceled")); err == nil {
			t.Fatal("expected error on canceled context")
		}
	})

	t.Run("harvest copy I/O error returns error for infra_error classification", func(t *testing.T) {
		logRoot := t.TempDir()
		_ = os.MkdirAll(filepath.Join(logRoot, "maclab-ab"), 0o755)
		want, _ := json.Marshal(api.ImageHarvestResult{RunID: "ab-expected", ReachedSlotB: true, FirstBootDone: true})
		_ = os.WriteFile(filepath.Join(logRoot, "maclab-ab/result.json"), want, 0o644)
		_ = os.WriteFile(filepath.Join(logRoot, "maclab-ab/data.txt"), []byte("hello"), 0o644)

		// Pre-create a directory at outDir/data.txt so copying regular file data.txt fails with an I/O error.
		outDir := filepath.Join(t.TempDir(), "harvested")
		_ = os.MkdirAll(filepath.Join(outDir, "data.txt"), 0o755)

		h := setupHarvester(t, logRoot, "", false)
		_, err := h.Harvest(context.Background(), "ab-expected", outDir)
		if err == nil || !strings.Contains(err.Error(), "harvest copy error") {
			t.Fatalf("expected Harvest to return copy error, got err=%v", err)
		}
	})

	t.Run("symlinked result.json is refused and never followed", func(t *testing.T) {
		outside := t.TempDir()
		outsideResult := filepath.Join(outside, "result.json")
		validJSON, _ := json.Marshal(api.ImageHarvestResult{
			RunID:         "ab-expected",
			ReachedSlotB:  true,
			FirstBootDone: true,
			BootCheckOK:   true,
		})
		_ = os.WriteFile(outsideResult, validJSON, 0o644)

		logRoot := t.TempDir()
		_ = os.MkdirAll(filepath.Join(logRoot, "maclab-ab"), 0o755)
		if err := os.Symlink(outsideResult, filepath.Join(logRoot, "maclab-ab/result.json")); err != nil {
			t.Fatal(err)
		}

		outDir := filepath.Join(t.TempDir(), "harvested")
		h := setupHarvester(t, logRoot, "", false)
		got, err := h.Harvest(context.Background(), "ab-expected", outDir)
		if err != nil {
			t.Fatalf("Harvest: %v", err)
		}
		if got.ReachedSlotB || !strings.Contains(got.Error, "not a regular file") {
			t.Fatalf("expected symlinked result.json refusal with ReachedSlotB=false, got %+v", got)
		}
		if _, err := os.Lstat(filepath.Join(outDir, "result.json")); !os.IsNotExist(err) {
			t.Errorf("symlinked result.json must not be copied into outDir (err=%v)", err)
		}
	})

	t.Run("oversized result.json exceeds cap and is refused", func(t *testing.T) {
		logRoot := t.TempDir()
		_ = os.MkdirAll(filepath.Join(logRoot, "maclab-ab"), 0o755)
		validJSON, _ := json.Marshal(api.ImageHarvestResult{
			RunID:         "ab-expected",
			ReachedSlotB:  true,
			FirstBootDone: true,
			BootCheckOK:   true,
		})
		// Pad with leading spaces so it would still be valid JSON if the size cap were removed.
		pad := strings.Repeat(" ", maxHarvestResultBytes+1-len(validJSON))
		if err := os.WriteFile(filepath.Join(logRoot, "maclab-ab/result.json"), append([]byte(pad), validJSON...), 0o644); err != nil {
			t.Fatal(err)
		}

		outDir := filepath.Join(t.TempDir(), "harvested")
		h := setupHarvester(t, logRoot, "", false)
		got, err := h.Harvest(context.Background(), "ab-expected", outDir)
		if err != nil {
			t.Fatalf("Harvest: %v", err)
		}
		if got.ReachedSlotB || !strings.Contains(got.Error, "exceeds") {
			t.Fatalf("expected oversized result.json refusal with ReachedSlotB=false, got %+v", got)
		}
	})

	t.Run("harvest mount uses uncanceled context and unmounts on cancel or error", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		var mountCtxErr error
		unmounted := ""
		h := &ABHarvester{
			Mount: func(mctx context.Context, opts, dev, target string) error {
				cancel()
				mountCtxErr = mctx.Err()
				return errors.New("simulated post-mount error")
			},
			Unmount: func(uctx context.Context, target string) error {
				if uctx.Err() != nil {
					t.Errorf("unmount received canceled context: %v", uctx.Err())
				}
				unmounted = target
				return nil
			},
		}
		target := filepath.Join(t.TempDir(), "mnt")
		if err := h.mount(ctx, "ro,subvol=@log", "/dev/fake", target); err == nil {
			t.Fatal("expected mount error")
		}
		if mountCtxErr != nil {
			t.Fatalf("Harvest Mount received cancelable context (Err=%v); expected uncanceled context", mountCtxErr)
		}
		if unmounted != target {
			t.Fatalf("Harvest Unmount not called after mount error (unmounted=%q, want %q)", unmounted, target)
		}
	})
}
