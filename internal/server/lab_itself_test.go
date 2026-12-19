package server

import (
	"slices"
	"testing"
	"time"

	"github.com/omacom/omarchy-maclab/internal/agent"
	"github.com/omacom/omarchy-maclab/internal/api"
)

// Three of the lab's own actors, on a Mac a person holds. The table of who
// may act asks the others: these need a Mac that answers and is cabled,
// which its lab has not.

// The Known-good refresh leaves a Mac under a Lease alone, and comes once
// the Lease has ended.
func TestTheKnownGoodRefreshLeavesAMacUnderALeaseAlone(t *testing.T) {
	clock := agent.NewFakeClock(time.Date(2026, time.November, 14, 12, 0, 0, 0, time.UTC))
	l := newLabWith(t, labConfig{clock: clock, config: func(c *Config) { c.OMT, c.OMTEvery = true, 30*time.Minute }})
	t.Cleanup(pumpClock(clock))
	l.baseline()
	l.takeLease("joshua", 2*time.Hour)
	refreshes := func() (found []api.Job) {
		for _, j := range l.jobsOf() {
			if j.Spec.Holder == omtHolder {
				found = append(found, j)
			}
		}
		return found
	}
	for range 5 { // 50 minutes: a refresh is due, and the scheduler looks five times
		clock.Advance(10 * time.Minute)
		time.Sleep(100 * time.Millisecond)
		if found := refreshes(); len(found) != 0 {
			t.Fatalf("a Known-good refresh was queued on a Mac under a Lease: %s %v", found[0].ID, found[0].Events)
		}
	}
	if r, body := l.get("DELETE", "/api/devices/"+l.name+"/lease?holder=joshua"); r.StatusCode != 200 {
		t.Fatalf("the Lease's end: %s %s", r.Status, body)
	}
	clock.Advance(10 * time.Minute)
	for deadline := time.Now().Add(60 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if found := refreshes(); len(found) == 1 && found[0].State == api.JobDone {
			return
		}
	}
	t.Fatalf("no Known-good refresh ran once the Lease had ended: %v", refreshes())
}

// The recovery ladder brings a Mac back whoever holds it: its Hard reset
// goes out to a Mac under a Lease.
func TestTheRecoveryLadderResetsAMacUnderALease(t *testing.T) {
	l := newLab(t, true)
	l.baseline()
	l.takeLease("joshua", time.Hour)
	steps, ok := l.s.dev(l.name).climb(l.ctx, "it stopped checking in", l.s.cfg.BootTimeout, false, nil)
	if !ok || !slices.Contains(steps, "hard reset 1 via the right port") {
		t.Fatalf("the ladder on a Mac under a Lease: ok=%v steps=%q", ok, steps)
	}
	l.wantResets("the ladder's Hard reset of a Mac under a Lease", portRight)
}

// The Builder reads a Mac's kernel config from the Mac whoever holds it.
func TestTheBuilderReadsTheConfigOfAMacUnderALease(t *testing.T) {
	l := newLab(t, false)
	l.baseline()
	l.takeLease("joshua", time.Hour)
	if kept := l.s.store.configFor(l.name, agent.SimKnownGood); kept != "" {
		t.Fatalf("the lab keeps the Mac's config already (%s): the Builder would not ask the Mac", kept)
	}
	sha, err := l.s.deviceConfig(l.ctx, l.name)
	if err != nil || sha == "" || l.s.store.configFor(l.name, agent.SimKnownGood) != sha {
		t.Fatalf("the config of a Mac under a Lease: %q %v", sha, err)
	}
}
