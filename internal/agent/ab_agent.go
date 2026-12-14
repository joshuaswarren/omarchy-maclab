package agent

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/omacom/omarchy-maclab/internal/api"
)

type abImager interface {
	FlashImage(ctx context.Context, job string, a api.ImageFlashArgs, fetch Fetcher) (*api.ImageFlashResult, error)
	HarvestImage(ctx context.Context, job, runID, outDir string) (*api.ImageHarvestResult, error)
}

// FlashImage implements abImager for a real Linux Slot A Mac.
func (l *Linux) FlashImage(ctx context.Context, job string, a api.ImageFlashArgs, fetch Fetcher) (*api.ImageFlashResult, error) {
	f := &ABFlasher{
		ConfigPath: ABConfigPath,
		WorkDir:    l.WorkDir,
		AllowLocal: false,
	}
	return f.Flash(ctx, job, a, fetch)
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
	if a.cfg.Enrollment.IsVolunteer() || a.kind == api.KindVolunteer {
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
	return res, &afterAck{run: a.rebootLater}, nil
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
