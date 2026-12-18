package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/omacom/omarchy-maclab/internal/api"
)

type abImager interface {
	FlashImage(ctx context.Context, job string, a api.ImageFlashArgs, fetch Fetcher) (*api.ImageFlashResult, error)
	ArmImageNext(ctx context.Context, slotBIndex string) error
	CancelImageNext(ctx context.Context) error
	HarvestImage(ctx context.Context, job, runID, outDir string) (*api.ImageHarvestResult, error)
}

// FlashImage implements abImager for a real Linux Slot A Mac. It skips arming
// `asahi-bless --next` so Agent.imageFlash can arm it in afterAck.check right
// before the report goes to labd and cancel it in afterAck.dropped if labd
// already gave up.
func (l *Linux) FlashImage(ctx context.Context, job string, a api.ImageFlashArgs, fetch Fetcher) (*api.ImageFlashResult, error) {
	f := &ABFlasher{
		ConfigPath:    ABConfigPath,
		WorkDir:       l.WorkDir,
		AllowLocal:    false,
		SkipBlessNext: true,
	}
	return f.Flash(ctx, job, a, fetch)
}

// ArmImageNext implements abImager for a real Linux Slot A Mac.
func (l *Linux) ArmImageNext(ctx context.Context, slotBIndex string) error {
	f := &ABFlasher{ConfigPath: ABConfigPath, WorkDir: l.WorkDir}
	return f.ArmSlotBNext(ctx, slotBIndex)
}

// CancelImageNext implements abImager for a real Linux Slot A Mac.
func (l *Linux) CancelImageNext(ctx context.Context) error {
	f := &ABFlasher{ConfigPath: ABConfigPath, WorkDir: l.WorkDir}
	return f.CancelSlotBNext(ctx)
}

// HarvestImage implements abImager for a real Linux Slot A Mac.
func (l *Linux) HarvestImage(ctx context.Context, job, runID, outDir string) (*api.ImageHarvestResult, error) {
	h := &ABHarvester{
		ConfigPath: ABConfigPath,
		WorkDir:    l.WorkDir,
	}
	return h.Harvest(ctx, runID, outDir)
}

func (a *Agent) imageFlash(ctx context.Context, c api.Command, fetch Fetcher) (any, *afterAck, error) {
	if a.volunteer() {
		return nil, nil, stageUnchanged(errors.New("A/B image flashing is refused on a Volunteer's Mac"))
	}
	im, ok := a.sys.(abImager)
	if !ok {
		return nil, nil, stageUnchanged(errors.New("agent system does not support A/B image flashing"))
	}
	var args api.ImageFlashArgs
	if err := json.Unmarshal(c.Args, &args); err != nil {
		return nil, nil, stageUnchanged(err)
	}
	res, err := im.FlashImage(ctx, c.JobID, args, fetch)
	if err != nil {
		return nil, nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	return res, a.imageFlashAfterAck(im, res.SlotBIndex), nil
}

// imageFlashAfterAck mirrors labBootAfterAck: it arms `asahi-bless --next` for
// Slot B right before reporting success to labd, re-arms right before reboot,
// re-blesses Slot A if labd already gave up (dropped/Forgotten), and cancels
// the one-shot if re-arm or Reboot fails.
func (a *Agent) imageFlashAfterAck(im abImager, slotBIndex string) *afterAck {
	cancelNext := func() {
		if cerr := im.CancelImageNext(context.Background()); cerr != nil {
			a.log.Printf("cancelling Slot B one-shot boot: %v", cerr)
		}
	}
	rearm := func() error {
		if err := im.ArmImageNext(context.Background(), slotBIndex); err != nil {
			cancelNext()
			return fmt.Errorf("arming Slot B one-shot boot: %w", err)
		}
		return nil
	}
	return &afterAck{
		check: rearm,
		dropped: func() {
			cancelNext()
		},
		run: func() {
			if err := rearm(); err != nil {
				a.log.Printf("not rebooting into Slot B: %v", err)
				return
			}
			a.log.Printf("rebooting")
			if err := a.sys.Reboot(); err != nil {
				a.log.Printf("reboot: %v", err)
				cancelNext()
			}
		},
	}
}

func (a *Agent) imageHarvest(ctx context.Context, c api.Command) (any, error) {
	im, ok := a.sys.(abImager)
	if !ok {
		return nil, errors.New("agent system does not support A/B image harvesting")
	}
	var args api.ImageHarvestArgs
	if err := json.Unmarshal(c.Args, &args); err != nil {
		return nil, err
	}
	dir, err := a.outDir(c)
	if err != nil {
		return nil, err
	}
	res, err := im.HarvestImage(ctx, c.JobID, args.RunID, dir)
	if err != nil {
		return nil, err
	}
	res.Files = a.uploadDir(ctx, c.JobID, "slotb", dir)
	return res, nil
}
