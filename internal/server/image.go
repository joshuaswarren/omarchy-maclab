package server

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/omacom/omarchy-maclab/internal/api"
)

var (
	defaultImageRunDeadline = 900 * time.Second
	// imageFlashTimeout gives headroom above ImageCache's 30m HTTP timeout for
	// streaming boot.img/root.img and staging the Slot B overlay.
	imageFlashTimeout   = 45 * time.Minute
	imageHarvestTimeout = 5 * time.Minute
	imageWaitMargin     = 5 * time.Minute
	imageOOBWaitMargin  = 2 * time.Minute
)

// validateImageJob enforces every admission and safety gate for an A/B OS
// image job (spec.Image != nil):
//   - Maintainers only (never M team or anonymous callers with accounts).
//   - Lab-owned Macs only (never Volunteer Macs).
//   - Exclusive active Lease held by the submitter.
//   - Out-of-band Sighting required unless --allow-no-oob is set.
//   - Valid ImageSource (no local_path; uploaded CAS artifact must exist).
//   - No incompatible job specs (kernel, source, baseline, crash, mesa, etc.).
func (s *Server) validateImageJob(by Person, v *dev, spec api.JobSpec, d api.Device) (int, error) {
	im := spec.Image
	if im == nil {
		return 0, nil
	}
	if by.AccountID != 0 && !by.isMaintainer() {
		return 403, errors.New("A/B image flashing is a Maintainer's to run")
	}
	if d.IsVolunteer() {
		return 403, fmt.Errorf("A/B image flashing is only allowed on Lab-owned Macs, never on a Volunteer's Mac (%s)", d.Name)
	}
	if by.AccountID != 0 {
		if !s.holdsLease(v, by) {
			return 409, fmt.Errorf("A/B image flashing requires your own active Lease on %s (run `lab lease %s`)", d.Name, d.Name)
		}
	} else {
		v.mu.Lock()
		l := v.liveLeaseLocked()
		v.mu.Unlock()
		if l == nil {
			return 409, fmt.Errorf("A/B image flashing requires an active Lease on %s (run `lab lease %s`)", d.Name, d.Name)
		}
		if spec.Holder != "" && l.Holder != spec.Holder {
			return 409, fmt.Errorf("%s is leased by %s, not %s", d.Name, l.Who(), spec.Holder)
		}
	}
	if spec.Kernel != "" || spec.Source != "" || spec.Baseline || spec.Crash != "" ||
		spec.Mesa != nil || spec.Compare != nil || spec.Performance != nil ||
		spec.InstalledManifest != "" || spec.MacOS != nil {
		return 400, errors.New("an A/B image job cannot be combined with kernel, source, baseline, crash, mesa, compare, performance, installed, or macos options")
	}
	for _, t := range spec.Tests {
		if t.Builtin == "omarchy-m-test" {
			return 400, fmt.Errorf("test %s: builtin omarchy-m-test is not supported in offline Slot B image runs (requires a staged lab binary)", t.Name)
		}
		if t.Script != "" && !reSHA.MatchString(t.Script) {
			return 400, fmt.Errorf("test %s: script must be a 64-hex artifact sha256", t.Name)
		}
	}
	if err := im.Source.Validate(false); err != nil {
		return 400, err
	}
	if im.Source.Artifact != "" {
		if _, err := os.Stat(s.artifactPath(im.Source.Artifact)); err != nil {
			return 400, fmt.Errorf("image artifact %s not uploaded", im.Source.Artifact)
		}
	}
	if _, sighted := s.cables.of(d.Name); !sighted && !im.AllowNoOOB {
		return 409, fmt.Errorf("%s has no Sighting: A/B image flashing rewrites Slot B's OS and boot chain and requires an out-of-band cable by default (prove its port with `lab reset %s --prove <port>`, or pass --allow-no-oob for an uncabled dev Mac)", d.Name, d.Name)
	}
	return 0, nil
}

// imageRun executes an A/B OS image job on a Lab-owned Mac:
//  1. Sends CmdImageFlash to Slot A, which verifies safety invariants, flashes
//     Slot B, stages the offline runner overlay, arms `asahi-bless --next`,
//     acknowledges the result, and reboots into Slot B.
//  2. Waits for Slot B to finish and automatically reboot back to Slot A.
//     If Slot A does not return within the deadline and an OOB cable is
//     present, triggers a hard reset (which returns to Slot A since the
//     one-shot is already spent) so Slot B's `@log` can still be harvested.
//  3. Sends CmdImageHarvest to Slot A to mount Slot B's `@log` read-only and
//     upload structured results, screenshots, `bench.json`, and `journalctl -D`.
func (r *jobRun) imageRun(ctx context.Context) (string, string) {
	v, j := r.v, r.j
	im := j.Spec.Image
	runID := "ab-" + j.ID
	oldBoot := v.snapshot().BootID
	// An A/B image job never stages a kernel or bootloader entry on Slot A,
	// so runner.go's generic restore/cleanup is never applicable.
	r.skipRestore = true

	deadlineSec := im.RunDeadlineSec
	if deadlineSec <= 0 {
		deadlineSec = int(defaultImageRunDeadline / time.Second)
	}
	flashArgs := api.ImageFlashArgs{
		RunID:                  runID,
		Source:                 im.Source,
		Tests:                  j.Spec.Tests,
		BootTimeoutSec:         int(r.boot / time.Second),
		RunDeadlineSec:         deadlineSec,
		WatchdogOpenTimeoutSec: im.WatchdogOpenTimeoutSec,
		ForceStub:              im.ForceStub,
		AllowUnlistedModel:     im.AllowUnlistedModel,
		CopyWiFi:               im.CopyWiFi,
		NoGUI:                  im.NoGUI,
	}

	r.state(api.JobStaging)
	devName := v.snapshot().Name
	if !im.AllowNoOOB {
		if _, sighted := r.s.cables.of(devName); !sighted {
			return api.OutcomeInfra, fmt.Sprintf("image flash refused: %s has no OOB Sighting at execution time (re-prove its cable or re-submit with --allow-no-oob)", devName)
		}
	} else {
		if _, sighted := r.s.cables.of(devName); !sighted {
			if !v.snapshot().Facts.Watchdog {
				r.ev("A/B image: warning: running with --allow-no-oob and no hardware watchdog; a hang requires a manual power cycle")
			} else {
				r.ev("A/B image: warning: running with --allow-no-oob; hangs before apple_wdt probes require a manual power cycle")
			}
		}
	}
	r.ev("A/B image: flashing Slot B (%s lane, run %s)", im.Source.EffectiveLane(), runID)
	var flashRes api.ImageFlashResult
	if err := v.call(ctx, api.CmdImageFlash, j.ID, flashArgs, imageFlashTimeout, &flashRes); err != nil {
		if ctx.Err() != nil {
			return api.OutcomeCanceled, "canceled during Slot B image flash"
		}
		if errors.Is(err, errStageUnchanged) {
			return api.OutcomeInfra, "image flash refused: " + strings.TrimPrefix(err.Error(), api.CmdImageFlash+": ")
		}
		return api.OutcomeInfra, "image flash failed: " + err.Error()
	}
	r.s.updateJob(j, func(j *api.Job) {
		j.Result.Image = &api.ImageResult{Flash: &flashRes}
	})
	if flashRes.CatalogFallback {
		r.ev("A/B image: device unlisted in %s catalog; using unified payload from catalog entry %s (--allow-unlisted-model)", im.Source.Channel, flashRes.CatalogModel)
	} else if flashRes.CatalogModel != "" {
		r.ev("A/B image: resolved %s catalog entry %s", im.Source.Channel, flashRes.CatalogModel)
	}
	if flashRes.StubWarning != "" {
		r.ev("A/B image: %s", flashRes.StubWarning)
	}
	r.ev("A/B image: flashed Slot B in %.1fs (sha256=%s, stage1=%s, slot_b=%s); rebooting into Slot B",
		flashRes.FlashSeconds, short(flashRes.PayloadSHA256), flashRes.Stage1Mode, flashRes.SlotBIndex)

	// Wait for Slot B to run offline and reboot back to Slot A (new BootID, not
	// a lab entry, and on KnownGood when recorded).
	bootStart := r.s.now()
	r.state(api.JobBooting)
	waitBudget := time.Duration(deadlineSec)*time.Second + 2*r.boot + imageWaitMargin
	returnedToSlotA := func() bool {
		return v.aliveLocked() &&
			v.d.BootID != "" &&
			v.d.BootID != oldBoot &&
			v.d.Health.JobTag == "" &&
			(v.d.KnownGood == "" || v.d.Kernel == v.d.KnownGood)
	}
	usedOOBReset := false
	if err := v.waitFor(ctx, waitBudget, returnedToSlotA); err != nil {
		if ctx.Err() != nil {
			if r.s.stopping() {
				return api.OutcomeCanceled, "canceled while waiting for Slot B to return to Slot A"
			}
			// Slot B is already running offline; wait for Slot A to return before
			// releasing the Mac so the next job does not hit an absent device.
			r.ev("A/B image: job canceled while Slot B is running; waiting for Slot A to return before releasing %s", v.snapshot().Name)
			if werr := v.waitFor(r.s.ctx, waitBudget, returnedToSlotA); werr == nil {
				return api.OutcomeCanceled, "canceled while Slot B ran; Slot A returned"
			}
			if r.s.stopping() {
				return api.OutcomeCanceled, "canceled while waiting for Slot B to return to Slot A"
			}
			if v.noHardReset() == "" {
				r.ev("A/B image: Slot A did not return after cancel; sending OOB hard reset")
				if _, ok, _ := r.recoverSlotAWithOOB(r.s.ctx, returnedToSlotA); ok {
					return api.OutcomeCanceled, "canceled while Slot B ran; Slot A returned after OOB hard reset"
				}
			}
			why := "canceled while Slot B ran; Slot A did not return"
			v.setState(api.StateNeedsHands, why)
			return api.OutcomeCanceled, why
		}
		if v.noHardReset() == "" {
			r.ev("A/B image: Slot A did not return within %s; sending OOB hard reset to return to Slot A", waitBudget)
			port, ok, rerr := r.recoverSlotAWithOOB(ctx, returnedToSlotA)
			if ok {
				usedOOBReset = true
			} else if rerr != nil {
				r.ev("A/B image: OOB hard reset failed: %v", rerr)
				why := "Slot A did not return from Slot B and OOB hard reset failed: " + rerr.Error()
				v.setState(api.StateNeedsHands, why)
				return api.OutcomeLostContact, why
			} else {
				why := fmt.Sprintf("Slot A did not return even after OOB hard reset (%s)", port)
				v.setState(api.StateNeedsHands, why)
				return api.OutcomeLostContact, why
			}
		} else {
			why := fmt.Sprintf("Slot A did not return from Slot B within %s (no OOB reset available): %v", waitBudget, err)
			v.setState(api.StateNeedsHands, why)
			return api.OutcomeLostContact, why
		}
	}
	roundTripSec := r.s.now().Sub(bootStart).Seconds()

	r.state(api.JobCollecting)
	r.ev("A/B image: back on Slot A; harvesting Slot B @log for run %s", runID)

	var harvestRes api.ImageHarvestResult
	if err := v.call(ctx, api.CmdImageHarvest, j.ID, api.ImageHarvestArgs{RunID: runID}, imageHarvestTimeout, &harvestRes); err != nil {
		return api.OutcomeInfra, "harvesting Slot B @log failed: " + err.Error()
	}

	r.s.updateJob(j, func(j *api.Job) {
		if j.Result.Image == nil {
			j.Result.Image = &api.ImageResult{Flash: &flashRes}
		}
		j.Result.Image.Harvest = &harvestRes
		j.Result.Booted = harvestRes.ReachedSlotB
		j.Result.BootKernel = harvestRes.Kernel
		j.Result.BootCmdline = harvestRes.Cmdline
		if roundTripSec > 0 {
			j.Result.BootSeconds = roundTripSec
		} else {
			j.Result.BootSeconds = harvestRes.DurationSec
		}
		j.Result.Tests = append([]api.TestResult(nil), harvestRes.Tests...)
		j.Result.Logs = append(j.Result.Logs, harvestRes.Files...)
	})

	if len(harvestRes.TruncatedFiles) > 0 {
		r.ev("A/B image: warning: harvest truncated or omitted files at cap: %s", strings.Join(harvestRes.TruncatedFiles, ", "))
	}

	if usedOOBReset {
		return api.OutcomeCrashedOrHung, fmt.Sprintf("Slot B hung and required OOB hard reset (reached_slot_b=%v; see slotb/slotb-journal.txt)", harvestRes.ReachedSlotB)
	}
	if !harvestRes.ReachedSlotB {
		why := harvestRes.Error
		if why == "" {
			why = "Slot B never wrote @log"
		}
		return api.OutcomeBootFailed, "Slot B failed to boot: " + why
	}
	if harvestRes.DeadlineHit {
		return api.OutcomeCrashedOrHung, "Slot B hit its hard deadline and forced reboot: " + harvestRes.Error
	}
	if !harvestRes.FirstBootDone {
		why := harvestRes.Error
		if why == "" {
			why = "omarchy-mac-first-boot did not complete"
		}
		return api.OutcomeBootFailed, "Slot B first-boot incomplete: " + why
	}
	if harvestRes.ProvisionError != "" {
		return api.OutcomeTestsFailed, "Slot B GUI provisioning failed: " + harvestRes.ProvisionError
	}
	if harvestRes.Error != "" {
		return api.OutcomeTestsFailed, "Slot B error: " + harvestRes.Error
	}
	if !harvestRes.BootCheckOK {
		why := harvestRes.BootCheckOutput
		if why == "" {
			why = "omarchy-apple-silicon-boot-check failed or did not run"
		}
		return api.OutcomeTestsFailed, "Slot B boot-chain check failed: " + why
	}
	if !im.NoGUI && !harvestRes.DesktopReady {
		return api.OutcomeTestsFailed, "Slot B desktop session never became ready (pass --no-gui to skip GUI wait)"
	}

	var failed []string
	for _, t := range harvestRes.Tests {
		if !t.Passed && !t.Skipped {
			failed = append(failed, t.Name)
		}
	}
	if len(failed) > 0 {
		return api.OutcomeTestsFailed, fmt.Sprintf("Slot B test(s) failed: %s (kernel %s, %s lane)", strings.Join(failed, ", "), harvestRes.Kernel, flashRes.Lane)
	}
	return api.OutcomePass, fmt.Sprintf("Slot B %s image passed (%s, %d test(s), desktop_ready=%v, boot_check=%v)",
		flashRes.Lane, harvestRes.Kernel, len(harvestRes.Tests), harvestRes.DesktopReady, harvestRes.BootCheckOK)
}

// recoverSlotAWithOOB sends up to two OOB hard resets to return the Mac to Slot A.
// If Slot A hung before iBoot consumed the asahi-bless --next one-shot, the
// first hard reset consumes the one-shot and boots Slot B; if Slot A does not
// return within the first reset wait, a second hard reset is guaranteed to boot
// Slot A's persistent default.
func (r *jobRun) recoverSlotAWithOOB(ctx context.Context, returnedToSlotA func() bool) (port string, ok bool, resetErr error) {
	v, j := r.v, r.j
	for attempt := 1; attempt <= 2; attempt++ {
		p, err := v.resetOOB(ctx)
		if err != nil {
			return port, false, err
		}
		port = p
		note := fmt.Sprintf("oob hard reset (%s)", port)
		if attempt > 1 {
			note = fmt.Sprintf("oob hard reset #%d (%s, clearing unspent one-shot)", attempt, port)
		}
		r.s.updateJob(j, func(j *api.Job) {
			j.Result.Recovery = append(j.Result.Recovery, note)
		})
		if werr := v.waitFor(ctx, 2*r.boot+imageOOBWaitMargin, returnedToSlotA); werr == nil {
			return port, true, nil
		}
		if ctx.Err() != nil {
			return port, false, ctx.Err()
		}
		if attempt == 1 {
			r.ev("A/B image: Slot A did not return after first OOB hard reset (one-shot may have been unspent); sending second OOB hard reset")
		}
	}
	return port, false, nil
}
