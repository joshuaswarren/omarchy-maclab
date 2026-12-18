package server

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/omacom/omarchy-maclab/internal/agent"
	"github.com/omacom/omarchy-maclab/internal/api"
)

var imageTestMaintainer = Person{AccountID: 1, Handle: "tester", Maintainer: true}

func takeTestLease(t *testing.T, l *lab, p Person, holder string) {
	t.Helper()
	v := l.s.dev(l.name)
	if v == nil {
		t.Fatalf("device %s not found", l.name)
	}
	if _, err := l.s.takeLease(v, p, holder, time.Hour); err != nil {
		t.Fatalf("takeLease: %v", err)
	}
}

func runAsMaintainer(t *testing.T, l *lab, spec api.JobSpec) *api.Job {
	t.Helper()
	j, code, err := l.s.submit(imageTestMaintainer, spec, "")
	if err != nil {
		t.Fatalf("submit (code %d): %v", code, err)
	}
	return l.wait(j.ID, 30*time.Second)
}

func TestImageJobAdmissionGates(t *testing.T) {
	t.Run("refuses Volunteer Mac", func(t *testing.T) {
		l := newLabWith(t, labConfig{volunteer: true})

		_, code, err := l.s.submit(imageTestMaintainer, api.JobSpec{
			Device: l.name,
			Holder: "tester",
			Image: &api.ImageJobSpec{
				Source:     api.ImageSource{Channel: "edge"},
				AllowNoOOB: true,
			},
		}, "")
		if err == nil || code != 403 || !strings.Contains(err.Error(), "Lab-owned") {
			t.Fatalf("expected 403 Lab-owned refusal, got code=%d err=%v", code, err)
		}
	})

	t.Run("refuses without Lease", func(t *testing.T) {
		l := newLabWith(t, labConfig{oob: true})
		l.baseline()

		_, code, err := l.s.submit(imageTestMaintainer, api.JobSpec{
			Device: l.name,
			Image: &api.ImageJobSpec{
				Source: api.ImageSource{Channel: "edge"},
			},
		}, "")
		if err == nil || code != 409 || !strings.Contains(err.Error(), "Lease") {
			t.Fatalf("expected 409 Lease refusal, got code=%d err=%v", code, err)
		}
	})

	t.Run("refuses without Sighting unless AllowNoOOB", func(t *testing.T) {
		l := newLabWith(t, labConfig{oob: false})
		l.baseline()
		takeTestLease(t, l, imageTestMaintainer, "tester")

		_, code, err := l.s.submit(imageTestMaintainer, api.JobSpec{
			Device: l.name,
			Holder: "tester",
			Image: &api.ImageJobSpec{
				Source: api.ImageSource{Channel: "edge"},
			},
		}, "")
		if err == nil || code != 409 || !strings.Contains(err.Error(), "Sighting") {
			t.Fatalf("expected 409 Sighting refusal, got code=%d err=%v", code, err)
		}

		// LocalPath must always be refused by labd.
		_, code, err = l.s.submit(imageTestMaintainer, api.JobSpec{
			Device: l.name,
			Holder: "tester",
			Image: &api.ImageJobSpec{
				Source:     api.ImageSource{LocalPath: "/tmp/edge.zip"},
				AllowNoOOB: true,
			},
		}, "")
		if err == nil || code != 400 {
			t.Fatalf("expected 400 local_path refusal, got code=%d err=%v", code, err)
		}

		// Plain HTTP catalog_url and metadata_url must be refused by labd.
		_, code, err = l.s.submit(imageTestMaintainer, api.JobSpec{
			Device: l.name,
			Holder: "tester",
			Image: &api.ImageJobSpec{
				Source:     api.ImageSource{Channel: "edge", CatalogURL: "http://evil.example/cat.json"},
				AllowNoOOB: true,
			},
		}, "")
		if err == nil || code != 400 || !strings.Contains(err.Error(), "https://") {
			t.Fatalf("expected 400 non-HTTPS catalog_url refusal, got code=%d err=%v", code, err)
		}

		// Non-sha256 Script path (including a real file reached via ../labd.db
		// traversal in DataDir) must be refused by labd.
		_, code, err = l.s.submit(imageTestMaintainer, api.JobSpec{
			Device: l.name,
			Holder: "tester",
			Tests:  []api.TestSpec{{Name: "exfil", Script: "../labd.db"}},
			Image: &api.ImageJobSpec{
				Source:     api.ImageSource{Channel: "edge"},
				AllowNoOOB: true,
			},
		}, "")
		if err == nil || code != 400 || !strings.Contains(err.Error(), "64-hex") {
			t.Fatalf("expected 400 non-sha256 Script refusal, got code=%d err=%v", code, err)
		}

		// Unsupported offline omarchy-m-test builtin must be refused by labd.
		_, code, err = l.s.submit(imageTestMaintainer, api.JobSpec{
			Device: l.name,
			Holder: "tester",
			Tests:  []api.TestSpec{{Name: "omarchy-m-test", Builtin: "omarchy-m-test", GUI: true}},
			Image: &api.ImageJobSpec{
				Source:     api.ImageSource{Channel: "edge"},
				AllowNoOOB: true,
			},
		}, "")
		if err == nil || code != 400 || !strings.Contains(err.Error(), "omarchy-m-test") {
			t.Fatalf("expected 400 omarchy-m-test refusal, got code=%d err=%v", code, err)
		}
	})

	t.Run("refuses non-Maintainer M team member", func(t *testing.T) {
		l := newLabWith(t, labConfig{oob: true})
		l.baseline()
		member := Person{AccountID: 42, Handle: "alice", MTeam: true}
		takeTestLease(t, l, member, "alice")

		_, code, err := l.s.submit(member, api.JobSpec{
			Device: l.name,
			Holder: "alice",
			Image: &api.ImageJobSpec{
				Source: api.ImageSource{Channel: "edge"},
			},
		}, "")
		if err == nil || code != 403 {
			t.Fatalf("expected 403 non-Maintainer refusal, got code=%d err=%v", code, err)
		}
	})
}

func TestImageJobEndToEndPassAndHarvest(t *testing.T) {
	l := newLabWith(t, labConfig{oob: true})
	l.baseline()
	takeTestLease(t, l, imageTestMaintainer, "tester")

	l.sim.SetImageBehavior(&agent.SimImageBehavior{
		CatalogModel:    "apple,j313",
		CatalogFallback: true,
		Files: map[string][]byte{
			"summary.txt":                   []byte("boot_check_ok=true\n"),
			"slotb-journal.txt":             []byte("slotb booted cleanly\n"),
			"test-gui-smoke/screenshot.png": []byte("png-bytes"),
			"omarchy-mac-first-boot.log":    []byte("first-boot ok\n"),
		},
		Harvest: &api.ImageHarvestResult{
			ReachedSlotB:  true,
			Kernel:        "7.3.0-14-1-ARCH",
			Cmdline:       "root=UUID=4f4d5801-524f-4f54-8000-000000000001 rw panic=10 watchdog.open_timeout=180 systemd.watchdog_sec=0",
			DTEspPartUUID: "191f1ccf-9e6f-4d2b-bcf8-58f55f8a3d92",
			EncryptPhase:  "declined",
			FirstBootDone: true,
			BootCheckOK:   true,
			DesktopReady:  true,
			Tests: []api.TestResult{
				{Name: "boot-health", Passed: true, Seconds: 1.2},
				{Name: "gui-smoke", Passed: true, Seconds: 3.4},
			},
			DurationSec: 25.0,
		},
	})

	j := runAsMaintainer(t, l, api.JobSpec{
		Device: l.name,
		Holder: "tester",
		Tests: []api.TestSpec{
			{Name: "boot-health", Builtin: "boot-health"},
			{Name: "gui-smoke", Builtin: "gui-smoke", GUI: true},
		},
		Image: &api.ImageJobSpec{
			Source:             api.ImageSource{Channel: "edge"},
			AllowUnlistedModel: true,
		},
	})
	if j.Outcome != api.OutcomePass {
		t.Fatalf("outcome = %s (%s), want pass", j.Outcome, j.Summary)
	}
	if j.Result.Image == nil || j.Result.Image.Flash == nil || j.Result.Image.Harvest == nil {
		t.Fatalf("expected Image flash+harvest results, got %+v", j.Result.Image)
	}
	if !j.Result.Image.Flash.CatalogFallback || j.Result.Image.Flash.CatalogModel != "apple,j313" {
		t.Errorf("expected CatalogFallback=true CatalogModel=apple,j313, got %+v", j.Result.Image.Flash)
	}
	foundFallbackEvent := false
	for _, ev := range j.Events {
		if strings.Contains(ev.Msg, "catalog entry apple,j313") && strings.Contains(ev.Msg, "--allow-unlisted-model") {
			foundFallbackEvent = true
		}
	}
	if !foundFallbackEvent {
		t.Errorf("expected catalog fallback job event naming apple,j313, got events=%+v", j.Events)
	}
	if arms, cancels := l.sim.ImageArmStats(); arms != 2 || cancels != 0 {
		t.Errorf("expected afterAck check + pre-reboot re-arm (arms=2, cancels=0), got arms=%d cancels=%d", arms, cancels)
	}
	if !j.Result.Booted || j.Result.BootKernel != "7.3.0-14-1-ARCH" {
		t.Errorf("unexpected boot result: booted=%v kernel=%q", j.Result.Booted, j.Result.BootKernel)
	}
	foundShot := false
	for _, f := range j.Result.Logs {
		if f == "slotb/test-gui-smoke/screenshot.png" {
			foundShot = true
		}
	}
	if !foundShot {
		t.Errorf("expected slotb/test-gui-smoke/screenshot.png in logs, got %v", j.Result.Logs)
	}
}

func TestImageJobFailureModes(t *testing.T) {
	t.Run("Slot B test failure fails job with harvested logs", func(t *testing.T) {
		l := newLabWith(t, labConfig{oob: false})
		l.baseline()
		takeTestLease(t, l, imageTestMaintainer, "tester")

		l.sim.SetImageBehavior(&agent.SimImageBehavior{
			Harvest: &api.ImageHarvestResult{
				ReachedSlotB:  true,
				Kernel:        "7.3.0-14-1-ARCH",
				FirstBootDone: true,
				BootCheckOK:   true,
				Tests: []api.TestResult{
					{Name: "gui-smoke", Passed: false, ExitCode: 1, Tail: "FAIL: hyprctl reports no monitors"},
				},
			},
		})
		j := runAsMaintainer(t, l, api.JobSpec{
			Device: l.name,
			Holder: "tester",
			Image: &api.ImageJobSpec{
				Source:     api.ImageSource{Channel: "edge"},
				AllowNoOOB: true,
			},
		})
		if j.Outcome != api.OutcomeTestsFailed {
			t.Fatalf("outcome = %s (%s), want tests_failed", j.Outcome, j.Summary)
		}
	})

	t.Run("Slot B never boots reports boot_failed", func(t *testing.T) {
		l := newLabWith(t, labConfig{oob: true})
		l.baseline()
		takeTestLease(t, l, imageTestMaintainer, "tester")

		l.sim.SetImageBehavior(&agent.SimImageBehavior{
			Harvest: &api.ImageHarvestResult{
				ReachedSlotB: false,
				Error:        "Slot B never wrote @log/maclab-ab or @log/journal",
			},
		})
		j := runAsMaintainer(t, l, api.JobSpec{
			Device: l.name,
			Holder: "tester",
			Image: &api.ImageJobSpec{
				Source: api.ImageSource{Channel: "edge"},
			},
		})
		if j.Outcome != api.OutcomeBootFailed {
			t.Fatalf("outcome = %s (%s), want boot_failed", j.Outcome, j.Summary)
		}
	})

	t.Run("pre-flash safety refusal leaves Mac unchanged", func(t *testing.T) {
		l := newLabWith(t, labConfig{oob: true})
		l.baseline()
		takeTestLease(t, l, imageTestMaintainer, "tester")

		l.sim.SetImageBehavior(&agent.SimImageBehavior{
			FlashErr:  errors.New("stub compatibility refused: stub 26.6.2 not in supported_fw"),
			Unchanged: true,
		})
		j := runAsMaintainer(t, l, api.JobSpec{
			Device: l.name,
			Holder: "tester",
			Image: &api.ImageJobSpec{
				Source: api.ImageSource{Channel: "edge"},
			},
		})
		if j.Outcome != api.OutcomeInfra || !strings.Contains(j.Summary, "image flash refused") {
			t.Fatalf("outcome = %s (%s), want infra_error with flash refusal", j.Outcome, j.Summary)
		}
	})

	t.Run("mid-flash failure skips generic Slot A restore", func(t *testing.T) {
		l := newLabWith(t, labConfig{oob: true})
		l.baseline()
		takeTestLease(t, l, imageTestMaintainer, "tester")

		l.sim.SetImageBehavior(&agent.SimImageBehavior{
			FlashErr:  errors.New("stream boot.img: short write"),
			Unchanged: false,
		})
		j := runAsMaintainer(t, l, api.JobSpec{
			Device: l.name,
			Holder: "tester",
			Image: &api.ImageJobSpec{
				Source: api.ImageSource{Channel: "edge"},
			},
		})
		if j.Outcome != api.OutcomeInfra || !strings.Contains(j.Summary, "image flash failed") || strings.Contains(j.Summary, "restore failed") {
			t.Fatalf("outcome = %s (%s), want clean infra_error without restore", j.Outcome, j.Summary)
		}
		for _, call := range l.sim.CleanupCalls() {
			if call == j.ID+":false" {
				t.Errorf("skipRestore should skip generic restore cleanup, got CleanupCalls=%v", l.sim.CleanupCalls())
			}
		}
	})

	t.Run("afterAck arm failure cancels one-shot and leaves Mac up", func(t *testing.T) {
		l := newLabWith(t, labConfig{oob: true})
		l.baseline()
		takeTestLease(t, l, imageTestMaintainer, "tester")

		beforeBoot, _, _ := l.sim.Identity()
		l.sim.SetImageBehavior(&agent.SimImageBehavior{
			ArmErr: errors.New("asahi-bless failed"),
		})
		j := runAsMaintainer(t, l, api.JobSpec{
			Device: l.name,
			Holder: "tester",
			Image:  &api.ImageJobSpec{Source: api.ImageSource{Channel: "edge"}},
		})
		if j.Outcome != api.OutcomeInfra || !strings.Contains(j.Summary, "arming Slot B one-shot boot") {
			t.Fatalf("outcome = %s (%s), want infra_error on arm failure", j.Outcome, j.Summary)
		}
		arms, cancels := l.sim.ImageArmStats()
		if arms != 1 || cancels != 1 {
			t.Fatalf("expected 1 arm and 1 cancel, got arms=%d cancels=%d", arms, cancels)
		}
		if afterBoot, _, _ := l.sim.Identity(); afterBoot != beforeBoot {
			t.Fatalf("Mac rebooted after arm failure: %s -> %s", beforeBoot, afterBoot)
		}
	})

	t.Run("flash timeout causes forgotten command: dropped cancels one-shot and never reboots", func(t *testing.T) {
		origFlashTimeout := imageFlashTimeout
		imageFlashTimeout = 300 * time.Millisecond
		t.Cleanup(func() { imageFlashTimeout = origFlashTimeout })

		l := newLabWith(t, labConfig{oob: true})
		l.baseline()
		takeTestLease(t, l, imageTestMaintainer, "tester")

		beforeBoot, _, _ := l.sim.Identity()
		gate := make(chan struct{})
		started := make(chan struct{})
		canceled := make(chan struct{})
		l.sim.SetImageBehavior(&agent.SimImageBehavior{
			FlashGate:       gate,
			FlashStarted:    started,
			FlashCanceled:   canceled,
			IgnoreCtxCancel: true,
		})
		j, code, err := l.s.submit(imageTestMaintainer, api.JobSpec{
			Device: l.name,
			Holder: "tester",
			Image:  &api.ImageJobSpec{Source: api.ImageSource{Channel: "edge"}},
		}, "")
		if err != nil {
			t.Fatalf("submit (%d): %v", code, err)
		}
		<-started
		// Wait for labd to time out CmdImageFlash and finish the job.
		done := l.wait(j.ID, 15*time.Second)
		if done.Outcome != api.OutcomeInfra {
			t.Fatalf("outcome = %s (%s), want infra_error on flash timeout", done.Outcome, done.Summary)
		}
		// Wait until CheckinResponse.Cancel reaches the agent before letting
		// FlashImage finish, then verify imageFlash skips arming when ctx is canceled.
		select {
		case <-canceled:
		case <-time.After(5 * time.Second):
			close(gate)
			t.Fatal("agent CmdImageFlash ctx was not canceled after flash timeout")
		}
		close(gate)
		l.waitDevice(func(d api.Device) bool {
			v := l.s.dev(l.name)
			v.mu.Lock()
			defer v.mu.Unlock()
			return !v.flashAway
		})
		arms, cancels := l.sim.ImageArmStats()
		if arms != 0 || cancels != 0 {
			t.Fatalf("expected canceled flash to skip arming altogether: arms=%d cancels=%d", arms, cancels)
		}
		if afterBoot, _, _ := l.sim.Identity(); afterBoot != beforeBoot {
			t.Fatalf("Mac rebooted after canceled/timed-out flash: %s -> %s", beforeBoot, afterBoot)
		}

		// Second sub-case: labd forgets the command before CheckinResponse.Cancel
		// reaches the agent, so FlashImage finishes with ctx.Err()==nil and
		// afterAck.check arms Slot B; when labd replies Forgotten, afterAck.dropped
		// must cancel the one-shot and NOT reboot.
		gate2 := make(chan struct{})
		started2 := make(chan struct{})
		l.sim.SetImageBehavior(&agent.SimImageBehavior{
			FlashGate:    gate2,
			FlashStarted: started2,
		})
		imageFlashTimeout = time.Minute
		j2, code, err := l.s.submit(imageTestMaintainer, api.JobSpec{
			Device: l.name,
			Holder: "tester",
			Image:  &api.ImageJobSpec{Source: api.ImageSource{Channel: "edge"}},
		}, "")
		if err != nil {
			t.Fatalf("submit j2 (%d): %v", code, err)
		}
		<-started2
		// Forget the inflight command directly (simulating a race where labd
		// gave up before the next check-in could deliver Cancel), then release gate2.
		v := l.s.dev(l.name)
		v.mu.Lock()
		for id, c := range v.sent {
			if c.Kind == api.CmdImageFlash {
				v.forgetLocked(id)
				break
			}
		}
		v.mu.Unlock()
		close(gate2)
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if _, c := l.sim.ImageArmStats(); c >= 1 {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
		arms, cancels = l.sim.ImageArmStats()
		if arms != 1 || cancels != 1 {
			t.Fatalf("expected dropped afterAck to cancel one-shot on Forgotten reply: arms=%d cancels=%d", arms, cancels)
		}
		if afterBoot, _, _ := l.sim.Identity(); afterBoot != beforeBoot {
			t.Fatalf("Mac rebooted after forgotten flash: %s -> %s", beforeBoot, afterBoot)
		}
		l.s.cancelJob(j2.ID, "cleanup")
		_ = l.wait(j2.ID, 15*time.Second)
	})

	t.Run("cancel while in Slot B waits for Slot A return before releasing Mac", func(t *testing.T) {
		origWaitMargin := imageWaitMargin
		imageWaitMargin = 2 * time.Second
		t.Cleanup(func() { imageWaitMargin = origWaitMargin })

		l := newLabWith(t, labConfig{oob: true})
		l.baseline()
		takeTestLease(t, l, imageTestMaintainer, "tester")

		entered := make(chan struct{})
		returnGate := make(chan struct{})
		l.sim.SetImageBehavior(&agent.SimImageBehavior{
			SlotBEntered:    entered,
			SlotBReturnGate: returnGate,
		})
		j, code, err := l.s.submit(imageTestMaintainer, api.JobSpec{
			Device: l.name,
			Holder: "tester",
			Image: &api.ImageJobSpec{
				Source:         api.ImageSource{Channel: "edge"},
				RunDeadlineSec: 5,
			},
		}, "")
		if err != nil {
			t.Fatalf("submit (%d): %v", code, err)
		}
		<-entered
		if !l.s.cancelJob(j.ID, "user canceled") {
			t.Fatal("cancelJob returned false")
		}
		// Give runner time to notice cancel; it must NOT finish while Slot B is still running.
		time.Sleep(300 * time.Millisecond)
		if cur, err := l.s.store.job(j.ID); err == nil && cur.State == api.JobDone {
			t.Fatalf("job finished early while Mac was still in Slot B: %+v", cur)
		}
		// Now let Slot B reboot back to Slot A.
		close(returnGate)
		done := l.wait(j.ID, 15*time.Second)
		if done.Outcome != api.OutcomeCanceled || !strings.Contains(done.Summary, "Slot A returned") {
			t.Fatalf("outcome = %s (%s), want canceled after Slot A returned", done.Outcome, done.Summary)
		}
		l.waitDevice(func(d api.Device) bool { return d.State == api.StateReady })
	})

	t.Run("Slot B hang recovered by OOB hard reset harvests @log and reports crashed_or_hung", func(t *testing.T) {
		origWaitMargin, origOOBMargin := imageWaitMargin, imageOOBWaitMargin
		imageWaitMargin = 200 * time.Millisecond
		imageOOBWaitMargin = 2 * time.Second
		t.Cleanup(func() {
			imageWaitMargin = origWaitMargin
			imageOOBWaitMargin = origOOBMargin
		})

		l := newLabWith(t, labConfig{oob: true})
		l.baseline()
		takeTestLease(t, l, imageTestMaintainer, "tester")

		l.sim.SetImageBehavior(&agent.SimImageBehavior{
			SlotBHang: true,
			Harvest: &api.ImageHarvestResult{
				ReachedSlotB: true,
				Error:        "Slot B hung before runner finished",
			},
		})
		j := runAsMaintainer(t, l, api.JobSpec{
			Device:         l.name,
			Holder:         "tester",
			BootTimeoutSec: 1,
			Image: &api.ImageJobSpec{
				Source:         api.ImageSource{Channel: "edge"},
				RunDeadlineSec: 1,
			},
		})
		if j.Outcome != api.OutcomeCrashedOrHung || !strings.Contains(j.Summary, "OOB hard reset") {
			t.Fatalf("outcome = %s (%s), want crashed_or_hung with OOB hard reset", j.Outcome, j.Summary)
		}
		if len(j.Result.Recovery) == 0 || !strings.Contains(j.Result.Recovery[0], "oob hard reset") {
			t.Fatalf("expected oob hard reset in Recovery, got %v", j.Result.Recovery)
		}
		if j.Result.Image == nil || j.Result.Image.Harvest == nil || !j.Result.Image.Harvest.ReachedSlotB {
			t.Fatalf("expected harvested @log after OOB reset, got %+v", j.Result.Image)
		}
	})

	t.Run("Slot B hang without OOB marks NeedsHands and reports lost_contact", func(t *testing.T) {
		origWaitMargin := imageWaitMargin
		imageWaitMargin = 200 * time.Millisecond
		t.Cleanup(func() { imageWaitMargin = origWaitMargin })

		l := newLabWith(t, labConfig{oob: false})
		l.baseline()
		takeTestLease(t, l, imageTestMaintainer, "tester")

		l.sim.SetImageBehavior(&agent.SimImageBehavior{
			SlotBHang: true,
		})
		j := runAsMaintainer(t, l, api.JobSpec{
			Device:         l.name,
			Holder:         "tester",
			BootTimeoutSec: 1,
			Image: &api.ImageJobSpec{
				Source:         api.ImageSource{Channel: "edge"},
				AllowNoOOB:     true,
				RunDeadlineSec: 1,
			},
		})
		if j.Outcome != api.OutcomeLostContact {
			t.Fatalf("outcome = %s (%s), want lost_contact", j.Outcome, j.Summary)
		}
		if d := l.s.dev(l.name).snapshot(); d.State != api.StateNeedsHands {
			t.Fatalf("device state = %s, want needs_hands", d.State)
		}
	})

	t.Run("harvest error reports infra_error", func(t *testing.T) {
		l := newLabWith(t, labConfig{oob: true})
		l.baseline()
		takeTestLease(t, l, imageTestMaintainer, "tester")

		l.sim.SetImageBehavior(&agent.SimImageBehavior{
			HarvestErr: errors.New("mount Slot B @log read-only: I/O error"),
		})
		j := runAsMaintainer(t, l, api.JobSpec{
			Device: l.name,
			Holder: "tester",
			Image:  &api.ImageJobSpec{Source: api.ImageSource{Channel: "edge"}},
		})
		if j.Outcome != api.OutcomeInfra || !strings.Contains(j.Summary, "harvesting Slot B @log failed") {
			t.Fatalf("outcome = %s (%s), want infra_error on harvest failure", j.Outcome, j.Summary)
		}
	})

	t.Run("unspent one-shot on first OOB reset recovered by second OOB hard reset", func(t *testing.T) {
		origWaitMargin, origOOBMargin := imageWaitMargin, imageOOBWaitMargin
		imageWaitMargin = 200 * time.Millisecond
		imageOOBWaitMargin = 300 * time.Millisecond
		t.Cleanup(func() {
			imageWaitMargin = origWaitMargin
			imageOOBWaitMargin = origOOBMargin
		})

		l := newLabWith(t, labConfig{oob: true})
		l.baseline()
		takeTestLease(t, l, imageTestMaintainer, "tester")

		l.sim.SetImageBehavior(&agent.SimImageBehavior{
			SlotBUnspentOnce: true,
			SlotBHang:        true,
			Harvest: &api.ImageHarvestResult{
				ReachedSlotB: true,
				Error:        "Slot B hung after unspent one-shot",
			},
		})
		j := runAsMaintainer(t, l, api.JobSpec{
			Device:         l.name,
			Holder:         "tester",
			BootTimeoutSec: 1,
			Image: &api.ImageJobSpec{
				Source:         api.ImageSource{Channel: "edge"},
				RunDeadlineSec: 1,
			},
		})
		if j.Outcome != api.OutcomeCrashedOrHung {
			t.Fatalf("outcome = %s (%s), want crashed_or_hung after second OOB reset", j.Outcome, j.Summary)
		}
		if len(j.Result.Recovery) != 2 || !strings.Contains(j.Result.Recovery[1], "unspent one-shot") {
			t.Fatalf("expected 2 OOB hard resets in Recovery, got %v", j.Result.Recovery)
		}
		l.waitDevice(func(d api.Device) bool { return d.State == api.StateReady })
	})

	t.Run("harvest copy I/O error from ABHarvester reports infra_error not tests_failed", func(t *testing.T) {
		l := newLabWith(t, labConfig{oob: true})
		l.baseline()
		takeTestLease(t, l, imageTestMaintainer, "tester")

		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "ab.json")
		if err := agent.SaveABConfig(cfgPath, &agent.ABConfig{
			Version:      1,
			SlotAIndex:   "2",
			SlotBIndex:   "3",
			StubVGID:     "EF3AAD5E-0B1C-4B5C-BA85-F5CB8E2B1E08",
			DeviceClass:  "j815ap",
			ChipID:       0x8142,
			Stage1Mode:   agent.Stage1ModeMachO,
			ESPPartUUID:  "191f1ccf-9e6f-4d2b-bcf8-58f55f8a3d92",
			BootPartUUID: "4b0bb0c8-0649-47d1-927b-66ad2711115f",
			RootPartUUID: "fa2cde06-09bb-40ee-b228-7287c6f835d7",
		}); err != nil {
			t.Fatal(err)
		}

		l.sim.SetImageBehavior(&agent.SimImageBehavior{
			HarvestFunc: func(ctx context.Context, job, runID, outDir string) (*api.ImageHarvestResult, error) {
				// Pre-create a directory at outDir/data.txt so copying regular file data.txt hits EISDIR.
				if err := os.MkdirAll(filepath.Join(outDir, "data.txt"), 0o755); err != nil {
					return nil, err
				}
				h := &agent.ABHarvester{
					ConfigPath:   cfgPath,
					WorkDir:      dir,
					CheckMounted: func(string) (bool, string, error) { return false, "", nil },
					Mount: func(ctx context.Context, opts, dev, target string) error {
						if err := os.MkdirAll(filepath.Join(target, "maclab-ab"), 0o755); err != nil {
							return err
						}
						b, _ := json.Marshal(api.ImageHarvestResult{
							RunID:         runID,
							ReachedSlotB:  true,
							FirstBootDone: true,
							BootCheckOK:   true,
						})
						if err := os.WriteFile(filepath.Join(target, "maclab-ab/result.json"), b, 0o644); err != nil {
							return err
						}
						return os.WriteFile(filepath.Join(target, "maclab-ab/data.txt"), []byte("payload"), 0o644)
					},
					Unmount: func(ctx context.Context, target string) error {
						if ents, err := os.ReadDir(target); err == nil {
							for _, ent := range ents {
								_ = os.RemoveAll(filepath.Join(target, ent.Name()))
							}
						}
						return nil
					},
				}
				return h.Harvest(ctx, runID, outDir)
			},
		})
		j := runAsMaintainer(t, l, api.JobSpec{
			Device: l.name,
			Holder: "tester",
			Image:  &api.ImageJobSpec{Source: api.ImageSource{Channel: "edge"}},
		})
		if j.Outcome != api.OutcomeInfra || !strings.Contains(j.Summary, "harvest copy error") {
			t.Fatalf("outcome = %s (%s), want infra_error on harvest copy I/O error", j.Outcome, j.Summary)
		}
	})

	t.Run("afterAck re-arm failure before reboot cancels one-shot and skips reboot", func(t *testing.T) {
		origWaitMargin := imageWaitMargin
		imageWaitMargin = 200 * time.Millisecond
		t.Cleanup(func() { imageWaitMargin = origWaitMargin })

		l := newLabWith(t, labConfig{oob: false})
		l.baseline()
		takeTestLease(t, l, imageTestMaintainer, "tester")

		beforeBoot, _, _ := l.sim.Identity()
		l.sim.SetImageBehavior(&agent.SimImageBehavior{
			ArmErr:       errors.New("nvram busy on re-arm"),
			ArmErrOnCall: 2,
		})
		j := runAsMaintainer(t, l, api.JobSpec{
			Device:         l.name,
			Holder:         "tester",
			BootTimeoutSec: 1,
			Image: &api.ImageJobSpec{
				Source:         api.ImageSource{Channel: "edge"},
				AllowNoOOB:     true,
				RunDeadlineSec: 1,
			},
		})
		if j.Outcome != api.OutcomeLostContact {
			t.Fatalf("outcome = %s (%s), want lost_contact when re-arm aborts reboot", j.Outcome, j.Summary)
		}
		arms, cancels := l.sim.ImageArmStats()
		if arms != 2 || cancels != 1 {
			t.Fatalf("expected arms=2 cancels=1 on pre-reboot re-arm failure, got arms=%d cancels=%d", arms, cancels)
		}
		if afterBoot, _, _ := l.sim.Identity(); afterBoot != beforeBoot {
			t.Fatalf("Mac rebooted despite pre-reboot re-arm failure: %s -> %s", beforeBoot, afterBoot)
		}
	})

	t.Run("afterAck reboot failure cancels Slot B one-shot", func(t *testing.T) {
		origWaitMargin := imageWaitMargin
		imageWaitMargin = 200 * time.Millisecond
		t.Cleanup(func() { imageWaitMargin = origWaitMargin })

		l := newLabWith(t, labConfig{oob: false})
		l.baseline()
		takeTestLease(t, l, imageTestMaintainer, "tester")

		beforeBoot, _, _ := l.sim.Identity()
		l.sim.SetImageBehavior(&agent.SimImageBehavior{})
		l.sim.FailReboots(1)
		j := runAsMaintainer(t, l, api.JobSpec{
			Device:         l.name,
			Holder:         "tester",
			BootTimeoutSec: 1,
			Image: &api.ImageJobSpec{
				Source:         api.ImageSource{Channel: "edge"},
				AllowNoOOB:     true,
				RunDeadlineSec: 1,
			},
		})
		if j.Outcome != api.OutcomeLostContact {
			t.Fatalf("outcome = %s (%s), want lost_contact when Reboot() fails", j.Outcome, j.Summary)
		}
		arms, cancels := l.sim.ImageArmStats()
		if arms != 2 || cancels != 1 {
			t.Fatalf("expected arms=2 cancels=1 after Reboot() failure, got arms=%d cancels=%d", arms, cancels)
		}
		if afterBoot, _, _ := l.sim.Identity(); afterBoot != beforeBoot {
			t.Fatalf("Mac rebooted despite FailReboots(1): %s -> %s", beforeBoot, afterBoot)
		}
	})

	t.Run("failed OOB recovery marks NeedsHands and reports lost_contact", func(t *testing.T) {
		origWaitMargin, origOOBMargin := imageWaitMargin, imageOOBWaitMargin
		imageWaitMargin = 200 * time.Millisecond
		imageOOBWaitMargin = 300 * time.Millisecond
		t.Cleanup(func() {
			imageWaitMargin = origWaitMargin
			imageOOBWaitMargin = origOOBMargin
		})

		l := newLabWith(t, labConfig{oob: true})
		l.baseline()
		takeTestLease(t, l, imageTestMaintainer, "tester")

		l.sim.SetImageBehavior(&agent.SimImageBehavior{
			SlotBHang: true,
			SlotAHang: true,
		})
		j := runAsMaintainer(t, l, api.JobSpec{
			Device:         l.name,
			Holder:         "tester",
			BootTimeoutSec: 1,
			Image: &api.ImageJobSpec{
				Source:         api.ImageSource{Channel: "edge"},
				RunDeadlineSec: 1,
			},
		})
		if j.Outcome != api.OutcomeLostContact || !strings.Contains(j.Summary, "even after OOB hard reset") {
			t.Fatalf("outcome = %s (%s), want lost_contact after failed OOB recovery", j.Outcome, j.Summary)
		}
		if len(j.Result.Recovery) != 2 {
			t.Fatalf("expected 2 OOB hard reset attempts in Recovery, got %v", j.Result.Recovery)
		}
		if d := l.s.dev(l.name).snapshot(); d.State != api.StateNeedsHands {
			t.Fatalf("device state = %s, want needs_hands after failed OOB recovery", d.State)
		}
	})

	t.Run("Slot A returning on non-KnownGood kernel is rejected by returnedToSlotA", func(t *testing.T) {
		origWaitMargin := imageWaitMargin
		imageWaitMargin = 200 * time.Millisecond
		t.Cleanup(func() { imageWaitMargin = origWaitMargin })

		l := newLabWith(t, labConfig{oob: false})
		l.baseline()
		takeTestLease(t, l, imageTestMaintainer, "tester")

		// After baseline, KnownGood is SimKnownGood. Switch the default kernel so
		// Slot A boots up on a different kernel after Slot B returns.
		beforeBoot, _, _ := l.sim.Identity()
		l.sim.SetDefaultKernel("7.3.0-wrong-slot-a")
		l.sim.SetImageBehavior(&agent.SimImageBehavior{})
		j := runAsMaintainer(t, l, api.JobSpec{
			Device:         l.name,
			Holder:         "tester",
			BootTimeoutSec: 1,
			Image: &api.ImageJobSpec{
				Source:         api.ImageSource{Channel: "edge"},
				AllowNoOOB:     true,
				RunDeadlineSec: 1,
			},
		})
		if j.Outcome != api.OutcomeLostContact {
			t.Fatalf("outcome = %s (%s), want lost_contact when Slot A returns on non-KnownGood kernel", j.Outcome, j.Summary)
		}
		if j.Result.Image != nil && j.Result.Image.Harvest != nil {
			t.Fatalf("must not harvest when Slot A returned on non-KnownGood kernel, got %+v", j.Result.Image.Harvest)
		}
		if d := l.s.dev(l.name).snapshot(); d.BootID == beforeBoot || d.Kernel != "7.3.0-wrong-slot-a" {
			t.Fatalf("expected Slot A to have rebooted onto 7.3.0-wrong-slot-a (proving KnownGood clause rejected it), got boot=%s kernel=%q", d.BootID, d.Kernel)
		}
	})

	t.Run("server plumbs AllowUnlistedModel to agent: false refuses unlisted device, true allows fallback", func(t *testing.T) {
		l := newLabWith(t, labConfig{oob: true})
		l.baseline()
		takeTestLease(t, l, imageTestMaintainer, "tester")

		l.sim.SetImageBehavior(&agent.SimImageBehavior{
			UnlistedModel: true,
			CatalogModel:  "apple,j313",
		})

		// AllowUnlistedModel=false must propagate to agent and be refused cleanly.
		jRefused := runAsMaintainer(t, l, api.JobSpec{
			Device: l.name,
			Holder: "tester",
			Image: &api.ImageJobSpec{
				Source:             api.ImageSource{Channel: "edge"},
				AllowUnlistedModel: false,
			},
		})
		if jRefused.Outcome != api.OutcomeInfra || !strings.Contains(jRefused.Summary, "image flash refused") || !strings.Contains(jRefused.Summary, "not enabled") {
			t.Fatalf("AllowUnlistedModel=false: outcome=%s summary=%q, want infra_error flash refusal", jRefused.Outcome, jRefused.Summary)
		}

		// AllowUnlistedModel=true must propagate to agent, pass, and record fallback entry in result and events.
		jAllowed := runAsMaintainer(t, l, api.JobSpec{
			Device: l.name,
			Holder: "tester",
			Image: &api.ImageJobSpec{
				Source:             api.ImageSource{Channel: "edge"},
				AllowUnlistedModel: true,
			},
		})
		if jAllowed.Outcome != api.OutcomePass {
			t.Fatalf("AllowUnlistedModel=true: outcome=%s (%s), want pass", jAllowed.Outcome, jAllowed.Summary)
		}
		if jAllowed.Result.Image == nil || jAllowed.Result.Image.Flash == nil || !jAllowed.Result.Image.Flash.CatalogFallback || jAllowed.Result.Image.Flash.CatalogModel != "apple,j313" {
			t.Fatalf("expected CatalogFallback=true CatalogModel=apple,j313, got %+v", jAllowed.Result.Image)
		}
	})

	t.Run("CmdImageFlash grants image artifact and test inputs and specRefs pins image artifact", func(t *testing.T) {
		imgSHA := strings.Repeat("a", 64)
		scriptSHA := strings.Repeat("b", 64)
		paySHA := strings.Repeat("c", 64)
		argsJSON, _ := json.Marshal(api.ImageFlashArgs{
			RunID:  "ab-1",
			Source: api.ImageSource{Artifact: imgSHA},
			Tests: []api.TestSpec{{
				Name:    "t1",
				Script:  scriptSHA,
				Payload: []api.PayloadFile{{Name: "in.bin", SHA256: paySHA}},
			}},
		})
		grants := artifactsIn(api.Command{Kind: api.CmdImageFlash, Args: argsJSON})
		joined := strings.Join(grants, ",")
		for _, want := range []string{imgSHA, scriptSHA, paySHA} {
			if !strings.Contains(joined, want) {
				t.Errorf("artifactsIn(CmdImageFlash) missing %s: %v", want, grants)
			}
		}
		refs := specRefs(api.JobSpec{Image: &api.ImageJobSpec{Source: api.ImageSource{Artifact: imgSHA}}})
		if !strings.Contains(strings.Join(refs, ","), imgSHA) {
			t.Errorf("specRefs missing image artifact %s: %v", imgSHA, refs)
		}
	})

	t.Run("failed boot_check or missing desktop fails image job unless NoGUI", func(t *testing.T) {
		l := newLabWith(t, labConfig{oob: true})
		l.baseline()
		takeTestLease(t, l, imageTestMaintainer, "tester")

		l.sim.SetImageBehavior(&agent.SimImageBehavior{
			Harvest: &api.ImageHarvestResult{
				ReachedSlotB:    true,
				FirstBootDone:   true,
				BootCheckOK:     false,
				BootCheckOutput: "boot files mismatch",
				DesktopReady:    true,
			},
		})
		j1 := runAsMaintainer(t, l, api.JobSpec{
			Device: l.name,
			Holder: "tester",
			Image:  &api.ImageJobSpec{Source: api.ImageSource{Channel: "edge"}},
		})
		if j1.Outcome != api.OutcomeTestsFailed || !strings.Contains(j1.Summary, "boot-chain check failed") {
			t.Fatalf("BootCheckOK=false: outcome=%s summary=%q, want tests_failed", j1.Outcome, j1.Summary)
		}

		l.sim.SetImageBehavior(&agent.SimImageBehavior{
			Harvest: &api.ImageHarvestResult{
				ReachedSlotB:  true,
				FirstBootDone: true,
				BootCheckOK:   true,
				DesktopReady:  false,
			},
		})
		j2 := runAsMaintainer(t, l, api.JobSpec{
			Device: l.name,
			Holder: "tester",
			Image:  &api.ImageJobSpec{Source: api.ImageSource{Channel: "edge"}, NoGUI: false},
		})
		if j2.Outcome != api.OutcomeTestsFailed || !strings.Contains(j2.Summary, "desktop session never became ready") {
			t.Fatalf("DesktopReady=false with GUI: outcome=%s summary=%q, want tests_failed", j2.Outcome, j2.Summary)
		}

		j3 := runAsMaintainer(t, l, api.JobSpec{
			Device: l.name,
			Holder: "tester",
			Image:  &api.ImageJobSpec{Source: api.ImageSource{Channel: "edge"}, NoGUI: true},
		})
		if j3.Outcome != api.OutcomePass {
			t.Fatalf("DesktopReady=false with NoGUI=true: outcome=%s (%s), want pass", j3.Outcome, j3.Summary)
		}
	})

	t.Run("canceled CmdImageFlash actively cancels agent flash and fences Mac until exit", func(t *testing.T) {
		l := newLabWith(t, labConfig{oob: true})
		l.baseline()
		takeTestLease(t, l, imageTestMaintainer, "tester")

		// Part A: when an older/busy flash ignores ctx cancel, v.flashAway still
		// fences j2 until the flash goroutine actually exits.
		gate1 := make(chan struct{})
		started1 := make(chan struct{})
		l.sim.SetImageBehavior(&agent.SimImageBehavior{
			FlashGate:       gate1,
			FlashStarted:    started1,
			IgnoreCtxCancel: true,
		})
		j1, code, err := l.s.submit(imageTestMaintainer, api.JobSpec{
			Device: l.name,
			Holder: "tester",
			Image:  &api.ImageJobSpec{Source: api.ImageSource{Channel: "edge"}},
		}, "")
		if err != nil {
			t.Fatalf("submit j1 (%d): %v", code, err)
		}
		<-started1
		if !l.s.cancelJob(j1.ID, "user canceled during flash") {
			t.Fatal("cancelJob(j1) returned false")
		}
		done1 := l.wait(j1.ID, 15*time.Second)
		if done1.Outcome != api.OutcomeCanceled {
			t.Fatalf("j1 outcome = %s (%s), want canceled", done1.Outcome, done1.Summary)
		}

		// Queue j2 while j1's flash goroutine is still blocked on gate1:
		// the Mac must stay fenced (v.flashAway) and NOT start j2 yet.
		started2 := make(chan struct{})
		l.sim.SetImageBehavior(&agent.SimImageBehavior{
			FlashStarted: started2,
		})
		j2, code, err := l.s.submit(imageTestMaintainer, api.JobSpec{
			Device: l.name,
			Holder: "tester",
			Image:  &api.ImageJobSpec{Source: api.ImageSource{Channel: "edge"}},
		}, "")
		if err != nil {
			t.Fatalf("submit j2 (%d): %v", code, err)
		}
		select {
		case <-started2:
			t.Fatal("j2 started flashing while j1's forgotten flash was still running on agent")
		case <-time.After(350 * time.Millisecond):
		}

		// Let j1's flash goroutine exit; next check-in clears v.flashAway and j2 runs to pass.
		close(gate1)
		done2 := l.wait(j2.ID, 15*time.Second)
		if done2.Outcome != api.OutcomePass {
			t.Fatalf("j2 outcome = %s (%s), want pass after fence clears", done2.Outcome, done2.Summary)
		}

		// Part B: with a ctx-honoring flash, CheckinResponse.Cancel actively cancels
		// the running CmdImageFlash goroutine even if gate3 is never closed!
		gate3 := make(chan struct{})
		started3 := make(chan struct{})
		canceled3 := make(chan struct{})
		l.sim.SetImageBehavior(&agent.SimImageBehavior{
			FlashGate:     gate3,
			FlashStarted:  started3,
			FlashCanceled: canceled3,
		})
		j3, code, err := l.s.submit(imageTestMaintainer, api.JobSpec{
			Device: l.name,
			Holder: "tester",
			Image:  &api.ImageJobSpec{Source: api.ImageSource{Channel: "edge"}},
		}, "")
		if err != nil {
			t.Fatalf("submit j3 (%d): %v", code, err)
		}
		<-started3
		if !l.s.cancelJob(j3.ID, "active cancel") {
			t.Fatal("cancelJob(j3) returned false")
		}
		select {
		case <-canceled3:
		case <-time.After(5 * time.Second):
			t.Fatal("agent CmdImageFlash ctx was not canceled by CheckinResponse.Cancel")
		}
		done3 := l.wait(j3.ID, 15*time.Second)
		if done3.Outcome != api.OutcomeCanceled {
			t.Fatalf("j3 outcome = %s (%s), want canceled", done3.Outcome, done3.Summary)
		}
	})

	t.Run("queued image job refuses flash if OOB Sighting is lost before execution", func(t *testing.T) {
		l := newLabWith(t, labConfig{oob: true})
		l.baseline()
		takeTestLease(t, l, imageTestMaintainer, "tester")

		// Hold the device busy with j1 so j2 queues after passing admission with a Sighting.
		gate1 := make(chan struct{})
		started1 := make(chan struct{})
		l.sim.SetImageBehavior(&agent.SimImageBehavior{
			FlashGate:    gate1,
			FlashStarted: started1,
		})
		j1, code, err := l.s.submit(imageTestMaintainer, api.JobSpec{
			Device: l.name,
			Holder: "tester",
			Image:  &api.ImageJobSpec{Source: api.ImageSource{Channel: "edge"}},
		}, "")
		if err != nil {
			t.Fatalf("submit j1 (%d): %v", code, err)
		}
		<-started1

		j2, code, err := l.s.submit(imageTestMaintainer, api.JobSpec{
			Device: l.name,
			Holder: "tester",
			Image:  &api.ImageJobSpec{Source: api.ImageSource{Channel: "edge"}},
		}, "")
		if err != nil {
			t.Fatalf("submit j2 (%d): %v", code, err)
		}

		// Unplug the OOB cable while j2 is queued and let labd drop the Sighting,
		// then release j1 and confirm j2 refuses to flash without a Sighting.
		l.oob.unplug(portRight)
		l.sight()
		if _, ok := l.s.cables.of(l.name); ok {
			t.Fatal("expected Sighting to drop after unplugging OOB cable")
		}
		started2 := make(chan struct{})
		l.sim.SetImageBehavior(&agent.SimImageBehavior{
			FlashStarted: started2,
		})
		close(gate1)

		_ = l.wait(j1.ID, 15*time.Second)
		done2 := l.wait(j2.ID, 15*time.Second)
		select {
		case <-started2:
			t.Fatal("j2 sent CmdImageFlash even though OOB Sighting was lost while queued")
		default:
		}
		if done2.Outcome != api.OutcomeInfra || !strings.Contains(done2.Summary, "Sighting") {
			t.Fatalf("j2 outcome = %s (%s), want infra_error refusing flash without Sighting", done2.Outcome, done2.Summary)
		}
	})

	t.Run("callWhile ctx cancel after accepted flash result still returns result", func(t *testing.T) {
		l := newLabWith(t, labConfig{oob: true})
		l.baseline()

		v := l.s.dev(l.name)
		if v == nil {
			t.Fatalf("device %s not found", l.name)
		}

		// Block the simulated agent inside FlashImage so CmdImageFlash is
		// guaranteed to be in v.inflight while callWhile is parked in select.
		gate := make(chan struct{})
		started := make(chan struct{})
		defer close(gate)
		l.sim.SetImageBehavior(&agent.SimImageBehavior{
			FlashGate:       gate,
			FlashStarted:    started,
			IgnoreCtxCancel: true,
		})

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var got api.ImageFlashResult
		errCh := make(chan error, 1)
		go func() {
			errCh <- v.call(ctx, api.CmdImageFlash, "j-race-done", api.ImageFlashArgs{
				RunID:  "ab-race-done",
				Source: api.ImageSource{Channel: "edge"},
			}, time.Minute, &got)
		}()

		<-started
		// Simulate report() accepting the OK flash result (telling the agent
		// "wanted" so its afterAck reboots into Slot B) at the exact instant
		// ctx is canceled, before v.bump() wakes <-ch.
		var cmdID string
		v.mu.Lock()
		for id, c := range v.sent {
			if c.Kind == api.CmdImageFlash {
				cmdID = id
				break
			}
		}
		if cmdID != "" {
			payload, _ := json.Marshal(api.ImageFlashResult{
				RunID:      "ab-race-done",
				SlotBIndex: "3",
			})
			delete(v.inflight, cmdID)
			delete(v.sent, cmdID)
			v.results[cmdID] = api.CommandResult{
				ID:     cmdID,
				OK:     true,
				Output: payload,
			}
			// Cancel ctx without calling v.bump() so select enters <-ctx.Done().
			cancel()
		}
		v.mu.Unlock()
		if cmdID == "" {
			cancel()
			t.Fatal("CmdImageFlash not found in v.sent")
		}

		err := <-errCh
		if err != nil {
			t.Fatalf("callWhile dropped accepted flash result on simultaneous cancel: got err=%v, want nil with SlotBIndex=3", err)
		}
		if got.RunID != "ab-race-done" || got.SlotBIndex != "3" {
			t.Fatalf("got result %+v, want RunID=ab-race-done SlotBIndex=3", got)
		}
	})

	t.Run("flash timeout fences Mac until timed-out flash goroutine exits and blocks agent-update", func(t *testing.T) {
		origTimeout := imageFlashTimeout
		imageFlashTimeout = 250 * time.Millisecond
		t.Cleanup(func() { imageFlashTimeout = origTimeout })

		l := newLabWith(t, labConfig{oob: true})
		l.baseline()
		takeTestLease(t, l, imageTestMaintainer, "tester")

		gate1 := make(chan struct{})
		started1 := make(chan struct{})
		l.sim.SetImageBehavior(&agent.SimImageBehavior{
			FlashGate:       gate1,
			FlashStarted:    started1,
			IgnoreCtxCancel: true,
		})
		j1, code, err := l.s.submit(imageTestMaintainer, api.JobSpec{
			Device: l.name,
			Holder: "tester",
			Image:  &api.ImageJobSpec{Source: api.ImageSource{Channel: "edge"}},
		}, "")
		if err != nil {
			t.Fatalf("submit j1 (%d): %v", code, err)
		}
		<-started1
		done1 := l.wait(j1.ID, 15*time.Second)
		if done1.Outcome != api.OutcomeInfra || !strings.Contains(done1.Summary, "no result after") {
			t.Fatalf("j1 outcome = %s (%s), want infra_error flash timeout", done1.Outcome, done1.Summary)
		}

		// While gate1 is still held (timed-out flash still running on agent),
		// v.flashAway must block BOTH a second queued job AND lab agent-update.
		v := l.s.dev(l.name)
		v.mu.Lock()
		v.d.Lease = nil // clear lease so agent-update checks the flashAway fence specifically
		whyUpdate := v.notUpdatableLocked(true)
		v.mu.Unlock()
		if !strings.Contains(whyUpdate, "previous A/B image flash is still finishing") {
			t.Fatalf("notUpdatableLocked while flashAway = %q, want A/B flash fence message", whyUpdate)
		}

		// Re-take lease and queue j2: it must stay fenced while gate1 is held.
		takeTestLease(t, l, imageTestMaintainer, "tester")
		started2 := make(chan struct{})
		l.sim.SetImageBehavior(&agent.SimImageBehavior{
			FlashStarted: started2,
		})
		j2, code, err := l.s.submit(imageTestMaintainer, api.JobSpec{
			Device: l.name,
			Holder: "tester",
			Image:  &api.ImageJobSpec{Source: api.ImageSource{Channel: "edge"}},
		}, "")
		if err != nil {
			t.Fatalf("submit j2 (%d): %v", code, err)
		}
		select {
		case <-started2:
			t.Fatal("j2 started flashing while timed-out j1 flash was still running on agent")
		case <-time.After(350 * time.Millisecond):
		}

		// Release gate1: fence clears on next check-in and j2 runs to pass.
		close(gate1)
		done2 := l.wait(j2.ID, 15*time.Second)
		if done2.Outcome != api.OutcomePass {
			t.Fatalf("j2 outcome = %s (%s), want pass after timeout fence clears", done2.Outcome, done2.Summary)
		}
	})
}
