package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/omacom/omarchy-maclab/internal/api"
)

// SimImageBehavior configures how Sim handles CmdImageFlash and CmdImageHarvest
// in server end-to-end tests.
type SimImageBehavior struct {
	FlashErr        error
	Unchanged       bool
	FlashGate       chan struct{} // if non-nil, FlashImage blocks until closed or ctx canceled
	FlashStarted    chan struct{} // if non-nil, closed when FlashImage enters
	FlashCanceled   chan struct{} // if non-nil, closed if FlashImage sees ctx.Done()
	IgnoreCtxCancel bool          // if true, FlashGate waits even after ctx.Done() (tests late-ack race)
	ArmErr           error
	ArmErrOnCall     int // if >0, return ArmErr only on this 1-based ArmImageNext call
	CancelErr        error
	ArmCalls         int
	CancelCalls      int
	SlotBNext        bool          // true while Slot B one-shot is armed
	SlotBHang        bool          // when true, booting Slot B hangs until PowerCycle()
	SlotAHang        bool          // when true, Slot A also hangs after Slot B (simulates failed OOB recovery)
	SlotBUnspentOnce bool          // when true, first boot hangs before iBoot consumes SlotBNext
	SlotBEntered     chan struct{} // if non-nil, closed once Slot B starts booting
	SlotBReturnGate  chan struct{} // if non-nil, Slot B stays offline until closed or PowerCycle()
	UnlistedModel    bool          // when true, FlashImage refuses unless AllowUnlistedModel is set
	CatalogModel     string
	CatalogFallback  bool
	Harvest          *api.ImageHarvestResult
	HarvestErr       error
	HarvestFunc      func(ctx context.Context, job, runID, outDir string) (*api.ImageHarvestResult, error)
	Files            map[string][]byte // relative paths written into outDir during HarvestImage
}

// SetImageBehavior installs a simulated A/B image behavior on Sim.
func (s *Sim) SetImageBehavior(b *SimImageBehavior) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.imageBehavior = b
}

// ImageArmStats returns how many times ArmImageNext and CancelImageNext ran.
func (s *Sim) ImageArmStats() (arms, cancels int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.imageBehavior == nil {
		return 0, 0
	}
	return s.imageBehavior.ArmCalls, s.imageBehavior.CancelCalls
}

// ArmImageNext simulates arming `asahi-bless --next` for Slot B.
func (s *Sim) ArmImageNext(ctx context.Context, slotBIndex string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.imageBehavior != nil {
		s.imageBehavior.ArmCalls++
		if s.imageBehavior.ArmErr != nil && (s.imageBehavior.ArmErrOnCall == 0 || s.imageBehavior.ArmCalls == s.imageBehavior.ArmErrOnCall) {
			return s.imageBehavior.ArmErr
		}
		s.imageBehavior.SlotBNext = true
	}
	return nil
}

// CancelImageNext simulates re-blessing Slot A to cancel a Slot B one-shot.
func (s *Sim) CancelImageNext(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.imageBehavior != nil {
		s.imageBehavior.CancelCalls++
		s.imageBehavior.SlotBNext = false
		if s.imageBehavior.CancelErr != nil {
			return s.imageBehavior.CancelErr
		}
	}
	return nil
}

// slotBBoot simulates an offline Slot B boot when SlotBNext is armed. It clears
// SlotBNext (one-shot), optionally blocks on SlotBReturnGate, or hangs until
// PowerCycle() (returning true so bootLocked stops booting Slot A for this gen).
func (s *Sim) slotBBoot(gen int) bool {
	s.mu.Lock()
	b := s.imageBehavior
	if b == nil || gen != s.gen {
		s.mu.Unlock()
		return false
	}
	if !b.SlotBNext {
		hang := b.SlotAHang
		s.mu.Unlock()
		return hang
	}
	if b.SlotBUnspentOnce {
		// Simulate Slot A hanging before iBoot runs, leaving SlotBNext unspent
		// so the first OOB hard reset will consume SlotBNext and boot Slot B.
		b.SlotBUnspentOnce = false
		s.mu.Unlock()
		return true
	}
	b.SlotBNext = false // one-shot cleared by iBoot before booting Slot B
	hang := b.SlotBHang
	entered := b.SlotBEntered
	gate := b.SlotBReturnGate
	s.mu.Unlock()

	if entered != nil {
		select {
		case <-entered:
		default:
			close(entered)
		}
	}
	if hang {
		return true
	}
	if gate != nil {
		<-gate
	}
	return false
}

// FlashImage simulates flashing Slot B on Sim.
func (s *Sim) FlashImage(ctx context.Context, job string, a api.ImageFlashArgs, fetch Fetcher) (*api.ImageFlashResult, error) {
	s.mu.Lock()
	b := s.imageBehavior
	s.mu.Unlock()
	if b != nil && b.FlashStarted != nil {
		select {
		case <-b.FlashStarted:
		default:
			close(b.FlashStarted)
		}
	}
	if b != nil && b.FlashGate != nil {
		if b.IgnoreCtxCancel {
			if b.FlashCanceled != nil {
				go func() {
					select {
					case <-ctx.Done():
						select {
						case <-b.FlashCanceled:
						default:
							close(b.FlashCanceled)
						}
					case <-b.FlashGate:
					}
				}()
			}
			<-b.FlashGate
		} else {
			select {
			case <-b.FlashGate:
			case <-ctx.Done():
				if b.FlashCanceled != nil {
					select {
					case <-b.FlashCanceled:
					default:
						close(b.FlashCanceled)
					}
				}
				return nil, ctx.Err()
			}
		}
	}
	if b != nil && b.FlashErr != nil {
		if b.Unchanged {
			return nil, stageUnchanged(b.FlashErr)
		}
		return nil, b.FlashErr
	}
	if b != nil && b.UnlistedModel && !a.AllowUnlistedModel {
		return nil, stageUnchanged(fmt.Errorf("device \"apple,j815\" is not enabled in %s catalog", a.Source.Channel))
	}
	if a.Source.Artifact != "" && fetch != nil {
		tmp := filepath.Join(os.TempDir(), "sim-image-"+a.Source.Artifact+".zip")
		if err := fetch(ctx, a.Source.Artifact, tmp); err != nil {
			return nil, stageUnchanged(fmt.Errorf("fetch image artifact: %w", err))
		}
		defer os.Remove(tmp)
	}
	sha := a.Source.SHA256
	if sha == "" {
		sha = a.Source.Artifact
	}
	if sha == "" {
		sha = strings.Repeat("e", 64)
	}
	catModel := ""
	catFallback := false
	if b != nil {
		catModel = b.CatalogModel
		catFallback = b.CatalogFallback || (b.UnlistedModel && a.AllowUnlistedModel)
	}
	return &api.ImageFlashResult{
		RunID:            a.RunID,
		PayloadSHA256:    sha,
		CatalogModel:     catModel,
		CatalogFallback:  catFallback,
		Lane:             a.Source.EffectiveLane(),
		StubVersion:      "26.6.2",
		Stage1Mode:       Stage1ModeMachO,
		SlotBIndex:       "3",
		SlotBESPPartUUID: "191f1ccf-9e6f-4d2b-bcf8-58f55f8a3d92",
		FlashSeconds:     0.1,
	}, nil
}

// HarvestImage simulates mounting Slot B `@log` read-only and returning results.
func (s *Sim) HarvestImage(ctx context.Context, job, runID, outDir string) (*api.ImageHarvestResult, error) {
	s.mu.Lock()
	b := s.imageBehavior
	s.mu.Unlock()
	if b != nil && b.HarvestFunc != nil {
		return b.HarvestFunc(ctx, job, runID, outDir)
	}
	if b != nil && b.HarvestErr != nil {
		return nil, b.HarvestErr
	}
	if outDir != "" {
		files := map[string][]byte{
			"summary.txt":       []byte("run_id=" + runID + "\nboot_check_ok=true\n"),
			"slotb-journal.txt": []byte("sim slotb journal ok\n"),
		}
		if b != nil && len(b.Files) > 0 {
			files = b.Files
		}
		for rel, content := range files {
			dst := filepath.Join(outDir, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return nil, err
			}
			if err := os.WriteFile(dst, content, 0o644); err != nil {
				return nil, err
			}
		}
	}
	if b != nil && b.Harvest != nil {
		res := *b.Harvest
		if res.RunID == "" {
			res.RunID = runID
		}
		return &res, nil
	}
	return &api.ImageHarvestResult{
		RunID:         runID,
		ReachedSlotB:  true,
		Kernel:        "7.3.0-14-1-ARCH",
		Cmdline:       "root=UUID=4f4d5801-524f-4f54-8000-000000000001 rw panic=10 watchdog.open_timeout=180 systemd.watchdog_sec=0",
		DTEspPartUUID: "191f1ccf-9e6f-4d2b-bcf8-58f55f8a3d92",
		EncryptPhase:  "declined",
		FirstBootDone: true,
		BootCheckOK:   true,
		DesktopReady:  true,
		Tests:         []api.TestResult{{Name: "boot-health", Passed: true}},
		DurationSec:   12.3,
	}, nil
}
