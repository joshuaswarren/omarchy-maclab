package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/omacom/omarchy-maclab/internal/api"
	"github.com/omacom/omarchy-maclab/internal/mesa"
)

// The table of who may act on a Mac: each act of ADR 0008's lists, asked
// through labd's routes by every kind of caller, on a free Mac, under the
// caller's own Lease and under another person's. testdata/who-may-act.txt
// holds every answer, one line each. Three of the lab's own actors need a
// Mac that answers, and are asked in lab_itself_test.go.

const (
	wmVera   = 8103 // another Volunteer
	wmJoshua = 8104 // who holds the other person's Lease
)

// wmWho is one kind of caller.
type wmWho struct {
	kind   string
	handle string
	id     int64
	b      *browser // nil for the lab itself
	token  string   // their Lab token, as the lab command sends it
}

// wmCell is one question: this caller, this Mac, in this state.
type wmCell struct {
	l     *wmLab
	who   wmWho
	other wmWho
	mac   string
	v     *dev
	state string
}

// wmAct is one act and how it is asked: by a person through a route, and by
// the lab itself where the lab has an actor of its own for it.
type wmAct struct {
	name string
	ask  func(c *wmCell) string
	lab  func(c *wmCell) string
	mac  func(d *api.Device) // what the act needs of the Mac, if anything
}

var (
	wmJobID = regexp.MustCompile(`j\d{4}-\d{6}-[0-9a-f]{4}`)
	wmSpace = regexp.MustCompile(`\s+`)
	wmTitle = regexp.MustCompile(`(?s)<title>(.*?)</title>`)
	wmMain  = regexp.MustCompile(`(?s)<main[^>]*>(.*)</main>`)
)

// said is labd's answer as the table keeps it: the status, and for a
// refusal its words, with the Mac and any job named the same in every cell.
func (c *wmCell) said(w *httptest.ResponseRecorder) string {
	body := w.Body.String()
	page := strings.Contains(body, "<html")
	if page {
		if alert := refusalIn(body); alert != body {
			return fmt.Sprintf("%d %s", w.Code, c.plain(alert))
		}
	}
	switch {
	case w.Code < 300:
		return fmt.Sprint(w.Code)
	case w.Code < 400:
		return fmt.Sprintf("%d to %s", w.Code, c.plain(w.Header().Get("Location")))
	}
	if m := wmTitle.FindStringSubmatch(body); page && m != nil {
		body = html.UnescapeString(m[1])
	}
	return fmt.Sprintf("%d %s", w.Code, c.plain(body))
}

// offers is what a page of the lab offers the caller: the buttons of this
// piece of it, or of all of it.
func (c *wmCell) offers(path string, piece func(page string) string) string {
	c.l.t.Helper()
	w := c.who.b.do("GET", strings.ReplaceAll(path, "{mac}", c.mac), "")
	if w.Code != 200 {
		return c.said(w)
	}
	page := w.Body.String()
	if m := wmMain.FindStringSubmatch(page); m != nil {
		page = m[1]
	}
	if piece != nil {
		page = piece(page)
	}
	return c.plain("200 offering: " + buttons(page))
}

func (c *wmCell) plain(s string) string {
	s = strings.ReplaceAll(s, c.mac, "MAC")
	s = strings.ReplaceAll(s, c.l.dir, "DATA")
	s = wmJobID.ReplaceAllString(s, "JOB")
	return strings.TrimSpace(wmSpace.ReplaceAllString(s, " "))
}

// api asks an API route as the cell's caller; {mac} in the path is the
// cell's Mac.
func (c *wmCell) api(method, path string, body any) string {
	c.l.t.Helper()
	var sent []byte
	if body != nil {
		sent, _ = json.Marshal(body)
	}
	r := httptest.NewRequest(method, "http://"+labHost+strings.ReplaceAll(path, "{mac}", c.mac), bytes.NewReader(sent))
	r = r.WithContext(onTunnel(r.Context()))
	r.RemoteAddr = "@"
	r.Header.Set("X-Forwarded-Proto", "https")
	r.Header.Set("CF-Connecting-IP", "203.0.113.9")
	r.Header.Set("Authorization", "Bearer "+c.who.token)
	w := httptest.NewRecorder()
	c.l.h.ServeHTTP(w, r)
	return c.said(w)
}

// form posts a form of the lab's own pages as the cell's caller.
func (c *wmCell) form(path string, fields ...string) string {
	c.l.t.Helper()
	return c.said(c.who.b.form(strings.ReplaceAll(path, "{mac}", c.mac), append(fields, "sure", "yes")...))
}

func wmAPI(name, method, path string, body func(c *wmCell) any) wmAct {
	return wmAct{name: name, ask: func(c *wmCell) string {
		var b any
		if body != nil {
			b = body(c)
		}
		return c.api(method, path, b)
	}}
}

// job is a job on the cell's Mac that labd holds for this person, queued
// or done, and its id.
func (c *wmCell) job(of wmWho, done bool, change ...func(*api.Job)) string {
	c.l.t.Helper()
	c.l.n++
	now := c.l.s.now()
	j := &api.Job{ID: fmt.Sprintf("j1114-%06d-0000", c.l.n), Spec: api.JobSpec{Device: c.mac, Holder: of.handle, Tests: []api.TestSpec{{Name: "t", Builtin: "x"}}},
		Maintainer: of.handle, AccountID: of.id, DeviceID: c.v.snapshot().ID, State: api.JobQueued, Created: now, Updated: now}
	if done {
		j.State, j.Outcome = api.JobDone, api.OutcomePass
	}
	for _, f := range change {
		f(j)
	}
	jobMu.Lock()
	err := c.l.s.saveJobLocked(j)
	jobMu.Unlock()
	if err != nil {
		c.l.t.Fatal(err)
	}
	return j.ID
}

func wmJob(c *wmCell) any {
	return api.JobSpec{Device: c.mac, Holder: c.who.handle, Tests: []api.TestSpec{{Name: "t", Builtin: "x"}}}
}

// wmOnJob is an act on a job of the caller's own, or of another person's.
func wmOnJob(name, method, path string, own, done bool, body any) wmAct {
	return wmAct{name: name, ask: func(c *wmCell) string {
		of := c.other
		if own {
			of = c.who
		}
		return c.api(method, strings.ReplaceAll(path, "{id}", c.job(of, done)), body)
	}}
}

func wmPage(name, path string, fields func(c *wmCell) []string) wmAct {
	return wmAct{name: name, ask: func(c *wmCell) string {
		var f []string
		if fields != nil {
			f = fields(c)
		}
		return c.form(path, f...)
	}}
}

var wmActs = []wmAct{
	// What needs the caller's own Lease.
	wmAPI("lab exec", "POST", "/api/devices/{mac}/exec", func(*wmCell) any { return api.ExecArgs{Command: "true"} }),
	{name: "a job", ask: func(c *wmCell) string { return c.api("POST", "/api/jobs", wmJob(c)) },
		lab: func(c *wmCell) string {
			_, code, err := c.l.s.Submit(api.JobSpec{Device: c.mac, Tests: []api.TestSpec{{Name: "t", Builtin: "x"}}})
			return c.did(code, err)
		}},
	wmAPI("a job with a script of the caller's", "POST", "/api/jobs", func(c *wmCell) any {
		return api.JobSpec{Device: c.mac, Tests: []api.TestSpec{{Name: "t", Script: c.l.artifact("a script")}}}
	}),
	{name: "a Mesa job", mac: func(d *api.Device) {
		d.Facts.MesaStaged, d.Facts.GUIUser, d.Facts.AgentVersion = true, "tester", "99.0.0"
	}, ask: func(c *wmCell) string {
		for _, helper := range []string{mesa.GLProbeSHA, mesa.VKProbeSHA} {
			c.l.stored(helper)
		}
		return c.api("POST", "/api/mesa/jobs", api.JobSpec{Device: c.mac, Mesa: &api.MesaSpec{Mode: api.MesaStaged, Packages: []api.MesaPackage{
			{Name: "mesa-aurora", SHA256: c.l.artifact("mesa")}, {Name: "vulkan-aurora", SHA256: c.l.artifact("vulkan")}}}})
	}},
	{name: "an Installed run", ask: func(c *wmCell) string {
		return c.api("POST", "/api/jobs", api.JobSpec{Device: c.mac, Holder: c.who.handle, InstalledManifest: sha256Hex("a manifest")})
	}, lab: func(c *wmCell) string {
		_, code, err := c.l.s.Submit(api.JobSpec{Device: c.mac, Holder: c.other.handle, InstalledManifest: sha256Hex("a manifest")})
		return c.did(code, err)
	}},
	wmAPI("a Crash test", "POST", "/api/jobs", func(c *wmCell) any { return api.JobSpec{Device: c.mac, Crash: "panic"} }),
	{name: "a baseline", ask: func(c *wmCell) string { return c.api("POST", "/api/jobs", api.JobSpec{Device: c.mac, Baseline: true}) }},
	wmAPI("a job that sets the Mac's recovery policy", "POST", "/api/jobs", func(c *wmCell) any {
		return api.JobSpec{Device: c.mac, RecoveryMode: api.RecoveryNetworkOnly}
	}),
	{name: "a job the lab took for them earlier, as it starts", ask: func(c *wmCell) string { return c.starts(c.who) },
		lab: func(c *wmCell) string { return c.starts(wmWho{}) }},
	wmOnJob("a retry of their own job", "POST", "/api/jobs/{id}/retry", true, true, nil),
	wmOnJob("a retry of another person's job", "POST", "/api/jobs/{id}/retry", false, true, nil),
	wmPage("the boot flow", "/boot", func(c *wmCell) []string { return []string{"mac", c.mac, "kernel", kernelCurrent} }),
	{name: "the boot flow's form", ask: func(c *wmCell) string { return c.offers("/boot?mac={mac}", nil) }},
	wmPage("the boot flow's Crash test", "/boot", func(c *wmCell) []string { return []string{"mac", c.mac, "crash", "1"} }),
	{name: "a Hard reset", ask: func(c *wmCell) string { return c.api("POST", "/api/devices/{mac}/reset", nil) },
		// The reset of an idle Mac: one that went offline with nothing on it.
		lab: func(c *wmCell) string {
			c.v.mu.Lock()
			defer c.v.mu.Unlock()
			c.v.d.State = api.StateOffline
			if c.v.idleResetFencedLocked() {
				return "held back"
			}
			return "goes out"
		}},
	wmPage("a Hard reset on the Mac's page", "/macs/{mac}/hard-reset", nil),
	wmAPI("a Proving reset", "POST", "/api/devices/{mac}/reset?prove=left", nil),
	wmAPI("Promotion", "POST", "/api/installed/9.9/promote", func(c *wmCell) any {
		return map[string]string{"job": c.job(c.who, true), "device": c.mac}
	}),
	wmPage("Promotion on the Releases page", "/releases/9.9/macs/{mac}/promote", nil),
	{name: "Promotion on the Releases page, from a passed run", ask: func(c *wmCell) string {
		c.released()
		return c.form("/releases/" + c.release() + "/macs/{mac}/promote")
	}},
	wmAPI("lab sign-in", "POST", "/api/devices/{mac}/sign-in", func(*wmCell) any { return api.MacSignInRequest{} }),
	wmAPI("a screenshot", "POST", "/api/devices/{mac}/screenshot", nil),
	wmAPI("the journal", "GET", "/api/devices/{mac}/logs", nil),
	wmAPI("freeze-entry", "POST", "/api/installed/9.9/entry/{mac}", nil),
	{name: "a Release's manifest, frozen", ask: func(c *wmCell) string {
		manifest, payload := c.manifest()
		return c.api("POST", "/api/installed/"+c.release()+"/manifest", map[string]string{"manifest": c.l.holds(manifest), "payload": c.l.holds(payload)})
	}},
	wmAPI("recovery mode", "POST", "/api/devices/{mac}/recovery-mode", func(c *wmCell) any {
		return api.RecoveryModeRequest{Mode: api.RecoveryNetworkOnly, Holder: c.who.handle, Transaction: "0123456789abcdef0123456789abcdef"}
	}),
	wmAPI("a Compare", "POST", "/api/compares", func(c *wmCell) any { return api.CompareRequest{Mac: c.mac, Before: "9.8", After: "9.9"} }),
	wmAPI("a Performance rerun", "POST", "/api/perf/rerun", func(c *wmCell) any { return api.PerfRerunRequest{Mac: c.mac, Release: "9.9"} }),
	{name: "an agent update", ask: func(c *wmCell) string { return c.api("POST", "/api/devices/{mac}/agent-update", nil) },
		// The Agent rollout.
		lab: func(c *wmCell) string { return c.plain(orStr(c.l.s.rolloutNotNow(c.v), "goes out")) }},
	{name: "a scheduled Performance run", lab: func(c *wmCell) string {
		c.v.mu.Lock()
		defer c.v.mu.Unlock()
		c.v.d.LastSeen, c.v.d.Performance = c.l.s.now(), true
		return c.plain(orStr(c.v.perfIdleLocked(0), "claims the Mac"))
	}},
	{name: "the first baseline", lab: func(c *wmCell) string {
		// A Mac as it joins: no Known-good kernel yet, its first baseline
		// owed. Such a Mac takes no Lease, so the Lease here is an older one.
		c.v.mu.Lock()
		c.v.d.KnownGood, c.v.d.FirstBaseline = "", &api.FirstBaseline{}
		c.v.mu.Unlock()
		c.l.s.queueFirstBaseline(c.v)
		c.v.mu.Lock()
		defer c.v.mu.Unlock()
		switch {
		case c.v.d.FirstBaseline.Job != "":
			return "queued"
		case c.v.firstBaselineLastErr != "":
			return c.plain("not queued: " + c.v.firstBaselineLastErr)
		}
		return "the lab queues none"
	}},
	{name: "a macOS run", lab: func(c *wmCell) string {
		if _, err := c.l.s.submitMacOSRun(c.v, &api.MacOSRun{ID: "run-1", Mac: c.mac}); err != nil {
			return c.plain("not queued: " + err.Error())
		}
		return "queued"
	}},

	// What needs no Lease.
	wmAPI("a Lease", "POST", "/api/devices/{mac}/lease", func(c *wmCell) any {
		return api.LeaseRequest{Holder: c.who.handle, TTLSec: 3600}
	}),
	wmPage("a Lease on the Macs page", "/macs/{mac}/lease", func(*wmCell) []string { return []string{"hours", "1"} }),
	wmPage("a longer Lease on the Macs page", "/macs/{mac}/renew", nil),
	wmAPI("the end of a Lease", "DELETE", "/api/devices/{mac}/lease", nil),
	wmAPI("the end of a Lease, forced", "DELETE", "/api/devices/{mac}/lease?force=1", nil),
	wmPage("the end of a Lease on the Macs page", "/macs/{mac}/release", nil),
	{name: "the end of another person's Lease on the People page", ask: func(c *wmCell) string {
		return c.form(fmt.Sprintf("/people/%d/leases/{mac}/end", c.other.id), "why", "the Mac is needed")
	}},
	wmOnJob("the cancel of their own job", "POST", "/api/jobs/{id}/cancel", true, false, nil),
	wmOnJob("the cancel of another person's job", "POST", "/api/jobs/{id}/cancel", false, false, nil),
	wmOnJob("the report of their own job, published", "POST", "/api/jobs/{id}/publish", true, true, nil),
	wmOnJob("the report of another person's job, published", "POST", "/api/jobs/{id}/publish", false, true, nil),
	wmOnJob("Done", "POST", "/api/compares/{id}/done", false, false, nil),
	wmOnJob("the report of a Compare, published", "POST", "/api/compares/{id}/publish", false, true, nil),
	wmOnJob("a job left out of the gate", "POST", "/api/jobs/{id}/exclude", false, true, api.ExcludeRequest{Reason: "a loose cable"}),
	wmAPI("an upload for a job on the Mac", "POST", "/api/artifacts?device={mac}", func(*wmCell) any { return "a script" }),
	wmAPI("an upload in parts for a job on the Mac", "POST", "/api/artifacts/uploads?device={mac}", func(*wmCell) any { return map[string]string{} }),
	wmAPI("a part of an upload for a job on the Mac", "PUT", "/api/artifacts/uploads/"+wmNoUpload+"/parts/0?device={mac}", func(*wmCell) any { return "a part" }),
	wmAPI("the close of an upload for a job on the Mac", "POST", "/api/artifacts/uploads/"+wmNoUpload+"/close?device={mac}", nil),
	wmAPI("a grant of an artifact to the Mac", "POST", "/api/devices/{mac}/artifact-grants", func(*wmCell) any { return map[string]string{} }),
	wmAPI("the end of the Mac's enrollment", "POST", "/api/devices/{mac}/end-enrollment", nil),
	wmAPI("lab forget", "DELETE", "/api/devices/{mac}", nil),
	wmAPI("a build for the Mac", "POST", "/api/builds", func(c *wmCell) any {
		// A source off the lab's list: labd answers who may ask, and fetches nothing.
		return api.BuildRequest{Source: "https://gitlab.com/o/r", Device: c.mac}
	}),
	{name: "a Hard reset of a Mac in Needs hands", mac: func(d *api.Device) { d.State = api.StateNeedsHands },
		ask: func(c *wmCell) string { return c.api("POST", "/api/devices/{mac}/reset", nil) }},
	wmAPI("the at-the-Mac macOS run", "POST", "/api/devices/{mac}/macos/at-mac", nil),
	wmAPI("the Mac's Availability window", "POST", "/api/devices/{mac}/window", func(*wmCell) any { return api.WindowChange{Resume: true} }),
	wmAPI("a change to the Mac's record", "PATCH", "/api/devices/{mac}", func(*wmCell) any { label := "bench"; return api.DevicePatch{Label: &label} }),
	wmAPI("whether the Mac's results count", "POST", "/api/devices/{mac}/counted", func(*wmCell) any { yes := true; return api.CountedRequest{Counted: &yes} }),

	// What the lab's pages offer and take.
	{name: "the Macs page", ask: func(c *wmCell) string {
		return c.offers("/macs", func(page string) string { rows, _ := macRows(page); return rows[c.mac] })
	}},
	{name: "the Mac's page", ask: func(c *wmCell) string { return c.offers("/macs/{mac}?tab=live", nil) }},
	{name: "the page of their own job", ask: func(c *wmCell) string { return c.offers("/jobs/"+c.job(c.who, true), nil) }},
	{name: "the page of another person's job", ask: func(c *wmCell) string { return c.offers("/jobs/"+c.job(c.other, true), nil) }},
	{name: "the page of another person's queued job", ask: func(c *wmCell) string { return c.offers("/jobs/"+c.job(c.other, false), nil) }},
	{name: "My Macs", ask: func(c *wmCell) string { return c.offers("/my-macs", nil) }},
	{name: "My Macs, by the Mac's name", ask: func(c *wmCell) string { return c.offers("/my-macs/{mac}", nil) }},
	{name: "the Releases page", ask: func(c *wmCell) string {
		c.released()
		return c.offers("/releases?open="+c.release(), func(page string) string {
			return regexp.MustCompile(`(?s)<tr class="release-mac" id="release-` + c.release() + `-mac-` + c.mac + `">.*?</tr>`).FindString(page)
		})
	}},
	{name: "the cancel of another person's job on its page", ask: func(c *wmCell) string { return c.form("/jobs/" + c.job(c.other, false) + "/cancel") }},
	{name: "a retry of another person's job on its page", ask: func(c *wmCell) string { return c.form("/jobs/" + c.job(c.other, true) + "/retry") }},
	{name: "the report of another person's job, published on its page", ask: func(c *wmCell) string { return c.form("/jobs/" + c.job(c.other, true) + "/publish") }},
	{name: "Done on the Compare's page", ask: func(c *wmCell) string {
		return c.form("/compares/" + c.job(c.other, false, func(j *api.Job) { j.Spec.Compare = &api.CompareSpec{} }) + "/done")
	}},
	{name: "the end of the Mac's enrollment on the People page", ask: func(c *wmCell) string {
		return c.form(fmt.Sprintf("/people/%d/enrollments/{mac}/end", lrLinus))
	}},
	wmPage("the at-the-Mac macOS run on the Mac's page", "/macs/{mac}/macos/at-mac", nil),
	wmPage("the Mac's Availability window on the Mac's page", "/macs/{mac}/window", func(c *wmCell) []string { return []string{"device_id", c.v.snapshot().ID, "resume", "1"} }),
	wmPage("whether the Mac's results count, on the Mac's page", "/macs/{mac}/counted", func(*wmCell) []string { return []string{"counted", "on"} }),
	wmPage("the Mac's handle", "/macs/{mac}/handle", func(*wmCell) []string { return []string{"do", "refresh"} }),

	// A Volunteer's own Mac.
	wmPage("a Pause", "/my-macs/{mac}/pause", nil),
	wmPage("the end of a Pause", "/my-macs/{mac}/resume", nil),
	wmPage("a Limit", "/my-macs/{mac}/limit", nil),
	wmPage("the end of a Limit", "/my-macs/{mac}/remove-limit", nil),
	wmPage("the Mac's Availability window on My Macs", "/my-macs/{mac}/window", func(*wmCell) []string { return []string{"always", "1"} }),
	wmPage("the Mac's macOS set-up", "/my-macs/{mac}/macos", nil),
	wmPage("the Mac leaving the lab", "/my-macs/{mac}/leave", nil),
	wmPage("a report of the Mac's, deleted on My Macs", "/my-macs/{mac}/reports/r1/delete", nil),

	// What is read.
	{name: "the fleet", ask: func(c *wmCell) string { return c.lists("/api/devices", `"name":"`+c.mac+`"`) }},
	{name: "the jobs", ask: func(c *wmCell) string {
		return c.lists("/api/jobs?device={mac}", `"id":"`+c.job(c.other, true)+`"`)
	}},
	wmAPI("the Mac", "GET", "/api/devices/{mac}", nil),
	wmAPI("the Mac's Leases", "GET", "/api/devices/{mac}/leases", nil),
	wmAPI("the Mac's port", "GET", "/api/devices/{mac}/oob", nil),
	wmAPI("the Mac's last screen", "GET", "/api/devices/{mac}/screen", nil),
	wmAPI("the Mac's kept screens", "GET", "/api/devices/{mac}/screens", nil),
	wmAPI("one of the Mac's kept screens", "GET", "/api/devices/{mac}/screens/boot.png", nil),
	wmAPI("the Mac's Audit log", "GET", "/api/devices/{mac}/audit", nil),
	wmAPI("the Mac's lab exec lines", "GET", "/api/devices/{mac}/execs", nil),
	wmAPI("the Mac's macOS side", "GET", "/api/devices/{mac}/macos", nil),
	wmAPI("the Mac's macOS runs", "GET", "/api/devices/{mac}/macos-runs", nil),
	wmOnJob("their own job", "GET", "/api/jobs/{id}", true, true, nil),
	wmOnJob("another person's job", "GET", "/api/jobs/{id}", false, true, nil),
	wmOnJob("the files of another person's job", "GET", "/api/jobs/{id}/files/job.json", false, true, nil),
	wmOnJob("the wait for another person's job", "GET", "/api/jobs/{id}/wait", false, true, nil),
}

// starts is what becomes of a queued job of this person's once the Mac's
// loop comes to it: not run, set aside for a Lease to end, or left to wait
// for the Mac, which is as far as a job gets on a Mac that is offline.
func (c *wmCell) starts(of wmWho) string {
	c.l.t.Helper()
	id := c.job(of, false)
	c.l.s.startBg(func() { c.l.s.deviceLoop(c.v) })
	defer close(c.v.stop)
	defer c.l.s.cancelJob(id, "")
	c.v.queue <- id
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		j, err := c.l.s.store.job(id)
		if err != nil {
			c.l.t.Fatal(err)
		}
		if j.State == api.JobDone {
			return c.plain(j.Summary)
		}
		for _, e := range j.Events {
			switch {
			case strings.HasSuffix(e.Msg, "waiting for the lease to end"):
				return c.plain("set aside: " + e.Msg)
			case strings.HasPrefix(e.Msg, "waiting for "+c.mac+" to be ready"):
				return "it has the Mac once the Mac is ready"
			}
		}
	}
	c.l.t.Fatalf("job %s of %q neither started nor ended", id, of.handle)
	return ""
}

// lists is whether a list labd answers with carries this.
func (c *wmCell) lists(path, what string) string {
	c.l.t.Helper()
	r := httptest.NewRequest("GET", "http://"+labHost+strings.ReplaceAll(path, "{mac}", c.mac), nil)
	r = r.WithContext(onTunnel(r.Context()))
	r.RemoteAddr = "@"
	r.Header.Set("X-Forwarded-Proto", "https")
	r.Header.Set("CF-Connecting-IP", "203.0.113.9")
	r.Header.Set("Authorization", "Bearer "+c.who.token)
	w := httptest.NewRecorder()
	c.l.h.ServeHTTP(w, r)
	switch {
	case w.Code != 200:
		return c.said(w)
	case strings.Contains(strings.ReplaceAll(w.Body.String(), " ", ""), what):
		return "200 with it"
	}
	return "200 without it"
}

// wmNoUpload names an upload in parts that nobody started.
var wmNoUpload = sha256Hex("no upload")

// release is a Release of the cell's own, named after its Mac.
func (c *wmCell) release() string { return "rel-" + c.mac }

// manifest is a manifest of the cell's Release for the cell's Mac, approved
// by two people the lab knows, and its payload list.
func (c *wmCell) manifest() (manifest, payload string) {
	c.l.t.Helper()
	manifest, payload = manifestNaming(c.release(), "payload/linux-aurora.files.sha256")
	var m map[string]any
	if err := json.Unmarshal([]byte(manifest), &m); err != nil {
		c.l.t.Fatal(err)
	}
	macs := m["macs"].(map[string]any)
	m["macs"], m["approved_by"] = map[string]any{c.mac: macs["sim-mac"]}, []int64{ownerID, maintainerID}
	b, _ := json.Marshal(m)
	return string(b), payload
}

// released lists the cell's Release as a freeze of its manifest would, for
// the cell's Mac, with a passed Installed run of it there.
func (c *wmCell) released() {
	c.l.t.Helper()
	c.l.n++
	at := c.l.s.now()
	relFreeze(c.l.t, c.l.s, c.release(), at.Add(-2*time.Hour), Person{AccountID: c.l.admin.id, Handle: c.l.admin.handle}, kernelPackage(c.release()+"-1"),
		api.ReleaseMac{Mac: c.mac, DeviceID: c.v.snapshot().ID, Board: "apple,j316s", Configuration: "j316s, 10 CPU and 16 GPU cores"})
	relRun(c.l.t, c.l.s, fmt.Sprintf("j1114-%06d-0001", c.l.n), c.release(), c.mac, at.Add(-time.Hour), api.OutcomePass)
}

// did is the answer of one of the lab's own actors: what labd's function
// told it.
func (c *wmCell) did(code int, err error) string {
	if err == nil {
		return fmt.Sprint(code)
	}
	return fmt.Sprintf("%d %s", code, c.plain(err.Error()))
}

// artifact is an uploaded artifact's sha256.
func (l *wmLab) artifact(of string) string {
	l.t.Helper()
	sha := sha256Hex(of)
	l.stored(sha)
	return sha
}

// holds has the lab hold this as an artifact, and is its sha256.
func (l *wmLab) holds(content string) string {
	l.t.Helper()
	sha := sha256Hex(content)
	l.stored(sha)
	if err := os.WriteFile(l.s.artifactPath(sha), []byte(content), 0o644); err != nil {
		l.t.Fatal(err)
	}
	return sha
}

// stored has the lab hold an artifact under this sha256.
func (l *wmLab) stored(sha string) {
	l.t.Helper()
	path := l.s.artifactPath(sha)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		l.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o644); err != nil {
		l.t.Fatal(err)
	}
}

// wmLab is the lab the table asks: its people, one of each kind.
type wmLab struct {
	*signInLab
	admin, maintainer, member, volunteer, another, other wmWho
	n                                                    int
	heard                                                *wmHeard
}

func newWMLab(t *testing.T, heard *wmHeard) *wmLab {
	t.Helper()
	l := &wmLab{heard: heard, signInLab: pagesLab(t, func(c *Config) {
		c.MachineIDKey = testMachineIDKey()
		c.MTeamBuilds = true
		c.AgentBinary = filepath.Join(c.DataDir, "lab-agent")
		for _, f := range []string{c.AgentBinary, c.AgentBinary + ".sig"} {
			if err := os.WriteFile(f, []byte("the lab's lab-agent"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	})}
	l.gh.AddUser(lrGrace, "grace")
	l.gh.AddUser(lrLinus, "linus")
	l.gh.AddUser(wmVera, "vera")
	l.gh.AddUser(wmJoshua, "joshua")
	who := func(kind, handle string, id int64, b *browser) wmWho {
		return wmWho{kind: kind, handle: handle, id: id, b: b, token: b.makeToken("laptop", "90")}
	}
	l.admin = who("Admin", "owner", ownerID, l.signedIn(ownerID))
	l.maintainer = who("Maintainer", "ravi", maintainerID, l.lrMaintainer())
	l.member = who("M team member", "grace", lrGrace, l.lrMember(lrGrace))
	l.volunteer = who("the Mac's Volunteer", "linus", lrLinus, l.signedIn(lrLinus))
	l.another = who("another Volunteer", "vera", wmVera, l.signedIn(wmVera))
	l.other = who("", "joshua", wmJoshua, l.signedIn(wmJoshua))
	if err := l.s.setMaintainer(wmJoshua, true); err != nil {
		t.Fatal(err)
	}
	l.lrMac("veras-mac", "", lrVolunteers(api.AccessFull, l.s.now().Add(24*time.Hour)))
	l.lrLend("veras-mac", wmVera)
	heard.hear(l.signInLab)
	return l
}

// answers asks one act of every caller, on a Mac of this kind in each
// state, and returns the lines of the table.
func (l *wmLab) answers(act wmAct, volunteers bool) []string {
	l.t.Helper()
	callers := []wmWho{l.admin, l.maintainer, l.member}
	kind := "a Lab-owned Mac"
	if volunteers {
		kind = "a Volunteer's Mac"
		callers = append(callers, l.volunteer)
	}
	callers = append(callers, l.another, wmWho{kind: "the lab itself"})
	if act.ask == nil {
		callers = callers[len(callers)-1:]
	}
	var out []string
	for _, who := range callers {
		var heard []string
		for _, state := range []string{"free", "own", "other"} {
			heard = append(heard, l.cell(act, volunteers, who, state))
		}
		line := func(state, answer string) {
			out = append(out, fmt.Sprintf("%s | %s | %s | %s | %s", act.name, kind, who.kind, state, answer))
		}
		if heard[0] == heard[2] && (heard[1] == heard[0] || heard[1] == "-") {
			line("any", heard[0])
			continue
		}
		line("free", heard[0])
		line("own Lease", heard[1])
		line("another's Lease", heard[2])
	}
	return out
}

func (l *wmLab) cell(act wmAct, volunteers bool, who wmWho, state string) string {
	l.t.Helper()
	l.n++
	mac := fmt.Sprintf("mac%04d", l.n)
	var change func(*api.Device)
	if volunteers {
		change = lrVolunteers(api.AccessFull, l.s.now().Add(24*time.Hour))
	}
	// The Mac is offline: labd answers who may, and then sends it nothing.
	v := l.lrMac(mac, "", func(d *api.Device) {
		d.LastSeen = l.s.now().Add(-time.Hour)
		if change != nil {
			change(d)
		}
		if act.mac != nil {
			act.mac(d)
		}
	})
	if volunteers {
		l.lrLend(mac, lrLinus)
	}
	defer func() {
		l.s.mu.Lock()
		delete(l.s.devs, mac)
		l.s.mu.Unlock()
	}()
	switch state {
	case "own":
		if who.b == nil {
			return "-"
		}
		if code, _, _ := who.b.lease(mac, who.handle, time.Hour); code != 200 {
			return "-"
		}
	case "other":
		l.other.b.mustLease(mac, l.other.handle, time.Hour)
	}
	c := &wmCell{l: l, who: who, other: l.other, mac: mac, v: v, state: state}
	l.heard.about(v)
	if who.b == nil {
		if act.lab == nil {
			return "-"
		}
		return act.lab(c)
	}
	return act.ask(c)
}

// wmLegend heads the table's file.
var wmLegend = []string{
	"# Who may act on a Mac: the act | the Mac | who asks | the Mac's state | labd's answer.",
	"# A person asks through the act's route, the lab itself through its own actor for the act.",
	"# \"any\" is one answer whether the Mac is free, under the asker's own Lease or under another person's.",
	"# \"-\" is a question nobody asks: the asker can hold no Lease, or the lab has no actor for the act.",
}

func TestWhoMayActOnAMac(t *testing.T) {
	got, heard := slices.Clone(wmLegend), &wmHeard{}
	for _, act := range wmActs {
		l := newWMLab(t, heard)
		got = append(got, l.answers(act, false)...)
		got = append(got, l.answers(act, true)...)
	}
	// Each route the table asked through asked may about its own act.
	heard.askedTheirActs(t)
	text := strings.Join(got, "\n") + "\n"
	file := filepath.Join("testdata", "who-may-act.txt")
	want, _ := os.ReadFile(file)
	if text == string(want) {
		return
	}
	wantLines := strings.Split(strings.TrimSuffix(string(want), "\n"), "\n")
	for i, shown := 0, 0; i < len(got) || i < len(wantLines); i++ {
		g, w := "(no line)", "(no line)"
		if i < len(got) {
			g = got[i]
		}
		if i < len(wantLines) {
			w = wantLines[i]
		}
		if g != w && shown < 20 {
			shown++
			t.Errorf("line %d:\n got %s\nwant %s", i+1, g, w)
		}
	}
	if f, err := os.CreateTemp("", "who-may-act-*.txt"); err == nil {
		f.WriteString(text)
		f.Close()
		t.Errorf("the whole table as labd answers now is in %s: compare it with %s", f.Name(), file)
	}
}
