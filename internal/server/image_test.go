package server

import (
	"errors"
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
			Source: api.ImageSource{Channel: "edge"},
		},
	})
	if j.Outcome != api.OutcomePass {
		t.Fatalf("outcome = %s (%s), want pass", j.Outcome, j.Summary)
	}
	if j.Result.Image == nil || j.Result.Image.Flash == nil || j.Result.Image.Harvest == nil {
		t.Fatalf("expected Image flash+harvest results, got %+v", j.Result.Image)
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
		for _, ev := range j.Events {
			if strings.Contains(ev.Msg, "restoring") {
				t.Errorf("unexpected restoring event on image job: %s", ev.Msg)
			}
		}
	})
}
