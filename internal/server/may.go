package server

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/omacom/omarchy-maclab/internal/api"
)

// may.go is the one place that says whether someone may act on a Mac: who
// asks, which Mac, which kind of act. Handlers, pages and the runner ask
// may; the rules it applies stay beside what they guard (the fence and the
// Lease rule in lease.go, Scope's Access levels in scope.go).

// actor is who asks to act on a Mac: a person, or one of the lab's own
// actors, which carry no person.
type actor struct {
	Person
	// as is who the person is to Scope (callerOf, callerAs).
	as caller
	// lab is which of the lab's own actors asks; "" for a person.
	lab labActor
}

// labActor is one of the lab's own actors: what labd does to a Mac with
// nobody asking.
type labActor string

const (
	labFirstBaseline labActor = "the first baseline"
	labPerfRun       labActor = "a scheduled Performance run"
	labMacOSRun      labActor = "a macOS run"
	labRefresh       labActor = "the Known-good refresh"
	labRollout       labActor = "the Agent rollout"
	labLadder        labActor = "the recovery ladder"
	labIdleReset     labActor = "the reset of an idle Mac"
	labBuilder       labActor = "the Builder"
	// labJob is a job labd holds for no person: one of the actors above
	// queued it, and a stored job does not say which.
	labJob labActor = "a job the lab queued"
)

// theLab is one of the lab's own actors.
func theLab(a labActor) actor { return actor{as: labdItself, lab: a} }

// actorOf is who r asks as.
func actorOf(r *http.Request) actor { return actor{Person: leaser(r), as: callerOf(r)} }

// actorFor is p asking on the lab's pages, or through what acts for them.
func actorFor(p Person) actor { return actor{Person: p, as: callerAs(p)} }

// actorOfJob is who a stored job acts for: its person, with their roles
// now, or the lab for a job it queued itself.
func (s *Server) actorOfJob(j *api.Job) actor {
	if j.AccountID == 0 && j.Maintainer == "" {
		return theLab(labJob)
	}
	return actorFor(s.submitter(j))
}

// actorOfOwner is who a queued job of o's acts for as far as the queue
// keeps it: the account and the names, without the roles they have now.
func actorOfOwner(o jobOwner) actor {
	if o.account == 0 && o.maintainer == "" {
		return theLab(labJob)
	}
	return actor{Person: Person{AccountID: o.account, Handle: o.maintainer}}
}

// act is one kind of thing asked of a Mac, with what its answer depends on.
type act struct {
	kind actKind
	// spec is the job asked for; job the stored job acted on, and for
	// jobAct the job as it starts; owner whose a queued job is, to a Lease.
	spec  *api.JobSpec
	job   *api.Job
	owner jobOwner
	// holder is a holder label; lease the Lease the caller read; force
	// that a Lease is ended whoever holds it; mine that the caller found
	// the person holds the Mac's Lease.
	holder string
	lease  *api.Lease
	force  bool
	mine   bool
	// why is what a job needs Access level Full for; build that an upload
	// is a build's input; macs the Macs of a Release's manifest.
	why   string
	build bool
	macs  []string
	// asAdmin is that an Availability window is changed as the Admin's
	// override; enrollment the enrollment the form was made for.
	asAdmin    bool
	enrollment string
	// found is where the Lease rule says what it found, and override
	// where the window's says the change is an Admin's override.
	found    *leaseAsked
	override *bool
}

// actKind names an act: what a route for a Mac is registered with (macActs).
type actKind string

const (
	execAct           actKind = "lab exec"
	execHeldAct       actKind = "lab exec, its Lease still held"
	execSentAct       actKind = "lab exec, as its command is queued"
	jobAskedAct       actKind = "a job, as it is asked for"
	jobScriptAct      actKind = "a job that needs Access level Full"
	installedAct      actKind = "an Installed run"
	jobAct            actKind = "a job"
	turnAct           actKind = "a job's turn on the Mac"
	bootAct           actKind = "the boot flow"
	crashAct          actKind = "a Crash test"
	retryOfferAct     actKind = "a retry, offered on the job's page"
	resetAct          actKind = "a Hard reset"
	resetOfferAct     actKind = "a Hard reset, offered on Macs"
	proveAct          actKind = "a Proving reset"
	watchAct          actKind = "the live screen and journal"
	screensAct        actKind = "the kept screens"
	leaseAct          actKind = "a Lease"
	renewAct          actKind = "a Lease made longer"
	releaseAct        actKind = "the release of their Lease"
	endLeaseAct       actKind = "the end of a Lease"
	scheduleAct       actKind = "the lab's own schedule"
	agentUpdateAct    actKind = "an agent update"
	freezeAct         actKind = "freeze-entry"
	freezeManifestAct actKind = "a Release's manifest, frozen"
	promoteAct        actKind = "Promotion"
	recoverySetAct    actKind = "the Mac's recovery policy"
	recoveryModeAct   actKind = "recovery mode"
	compareAct        actKind = "a Compare"
	perfRerunAct      actKind = "a Performance rerun"
	signInAct         actKind = "lab sign-in"
	atMacAct          actKind = "the at-the-Mac macOS run"
	cancelAct         actKind = "the cancel of a job"
	publishAct        actKind = "a job's report, published"
	doneAct           actKind = "Done"
	buildAct          actKind = "a build for the Mac"
	uploadForAct      actKind = "an upload for a job on the Mac"
	agentUploadAct    actKind = "a file the Mac adds to its job"
	configAct         actKind = "the Mac's kernel config, for a build"
	ownMacAct         actKind = "the Volunteer's controls of their Mac"
	windowAct         actKind = "a change to the Availability window"
	windowOverrideAct actKind = "an Admin's override of the window, on the API"
	countedAct        actKind = "the Counted mark"
)

var (
	// toExec is lab exec; toKeepExec that its Lease is still held once the
	// request is a session of it; toSendExec the last look, as the command
	// is queued for the Mac.
	toExec     = act{kind: execAct}
	toKeepExec = act{kind: execHeldAct}
	toSendExec = act{kind: execSentAct}
	// toRunJob is a job on the Mac as labd takes it, and toStartJob the
	// same job as it starts: one act, asked at both moments.
	toRunJob = act{kind: jobAct}
	// toBoot is the boot flow offering to queue a job on the Mac; toCrash a
	// Crash test asked there.
	toBoot  = act{kind: bootAct}
	toCrash = act{kind: crashAct}
	// toReset is a Hard reset, toProve a Proving reset before its port is
	// read.
	toReset = act{kind: resetAct}
	toProve = act{kind: proveAct}
	// toWatch is the Mac's live screen and journal; toSeeScreens its kept
	// screens.
	toWatch      = act{kind: watchAct}
	toSeeScreens = act{kind: screensAct}
	// toRelease is the person's own Lease released on the lab's pages.
	toRelease = act{kind: releaseAct}
	// toSchedule is work the lab's own schedule puts on a Mac, and
	// toUpdateAgent the Mac's lab-agent replaced by the lab's: both leave
	// a Mac under a Lease alone.
	toSchedule    = act{kind: scheduleAct}
	toUpdateAgent = act{kind: agentUpdateAct}
	// toFreeze is freeze-entry and toPromote a Promotion.
	toFreeze  = act{kind: freezeAct}
	toPromote = act{kind: promoteAct}
	// toSetRecovery is the Mac's recovery policy set by hand.
	toSetRecovery = act{kind: recoverySetAct}
	// toCompare is a Compare and toRerunPerf a Performance rerun, before
	// either takes the Lease itself.
	toCompare   = act{kind: compareAct}
	toRerunPerf = act{kind: perfRerunAct}
	// toSignIn is lab sign-in of the Mac, and toSayAtMac a person saying
	// they are at it for its macOS run.
	toSignIn   = act{kind: signInAct}
	toSayAtMac = act{kind: atMacAct}
	// toBuild is asking the Builder to build for the Mac, toAddFiles the
	// Mac adding files to its own job and toReadConfig the Builder reading
	// the Mac's kernel config.
	toBuild      = act{kind: buildAct}
	toAddFiles   = act{kind: agentUploadAct}
	toReadConfig = act{kind: configAct}
	// toControlOwnMac is the Volunteer's controls of a Mac they lend, and
	// toMarkCounted a Volunteer's Mac marked Counted, or not.
	toControlOwnMac = act{kind: ownMacAct}
	toMarkCounted   = act{kind: countedAct}
)

// toAskJob is a job as labd first hears of it, before it reads the rest:
// what an M team member's job needs, and what stays with Maintainers.
func toAskJob(spec *api.JobSpec) act { return act{kind: jobAskedAct, spec: spec} }

// toRunScript is a job that needs Access level Full, and why says for what.
func toRunScript(why string) act { return act{kind: jobScriptAct, why: why} }

// toRunInstalled is an Installed run under this holder label; seen is the
// Mac's Lease as the job's admission read it.
func toRunInstalled(holder string, seen *api.Lease) act {
	return act{kind: installedAct, holder: holder, lease: seen}
}

func toStartJob(j *api.Job) act { return act{kind: jobAct, job: j} }

// toTakeTurn is a job of o's having the Mac now, asked when labd takes the
// job and for as long as it is queued: the Lease's own rule, which goes by
// whose the job is, whoever asks.
func toTakeTurn(o jobOwner) act { return act{kind: turnAct, owner: o} }

// toBeOfferedRetry is Retry on j's page.
func toBeOfferedRetry(j *api.Job) act { return act{kind: retryOfferAct, job: j} }

// toBeOfferedReset is the Hard reset in the Mac's menu on Macs; mine is
// whether the page found the person holds the Mac's Lease.
func toBeOfferedReset(mine bool) act { return act{kind: resetOfferAct, mine: mine} }

// toLease is a Lease taken or renewed under this holder label; found is
// what the Lease rule found.
func toLease(holder string, found *leaseAsked) act {
	return act{kind: leaseAct, holder: holder, found: found}
}

// toRenew is l, the Lease the lab's pages read on the Mac, made longer.
func toRenew(l *api.Lease) act { return act{kind: renewAct, lease: l} }

// toEndLease is the end of l, the Mac's Lease: the person's own under this
// holder label, or with force another person's.
func toEndLease(l *api.Lease, holder string, force bool) act {
	return act{kind: endLeaseAct, lease: l, holder: holder, force: force}
}

// toFreezeManifest is a Release's manifest frozen; macs are its Macs.
func toFreezeManifest(macs []string) act { return act{kind: freezeManifestAct, macs: macs} }

// toChangeRecoveryMode is the Mac's recovery mode changed under the
// person's Lease, held under this label; seen is the Lease as read.
func toChangeRecoveryMode(holder string, seen *api.Lease) act {
	return act{kind: recoveryModeAct, holder: holder, lease: seen}
}

// toCancel is the cancel of j, toPublish its report published by hand and
// toPressDone the Done of its hands step.
func toCancel(j *api.Job) act    { return act{kind: cancelAct, job: j} }
func toPublish(j *api.Job) act   { return act{kind: publishAct, job: j} }
func toPressDone(j *api.Job) act { return act{kind: doneAct, job: j} }

// toUploadFor is an artifact uploaded for a job on the Mac; build is
// whether it is a build's input.
func toUploadFor(build bool) act { return act{kind: uploadForAct, build: build} }

// toChangeWindow is a change to a Volunteer's Mac's Availability window or
// its site Pause: by its Volunteer, or as an Admin's override (asAdmin, the
// form on the Mac's page, made for this enrollment). override is where the
// rule says which it is.
func toChangeWindow(asAdmin bool, enrollment string, override *bool) act {
	return act{kind: windowAct, asAdmin: asAdmin, enrollment: enrollment, override: override}
}

// toOverrideWindow is what only an Admin changes of a window on the API;
// refusal is what anyone else is told.
func toOverrideWindow(refusal string) act { return act{kind: windowOverrideAct, why: refusal} }

// macActs is every route through which a person asks something of a Mac,
// and the act its handler asks may about: a page that offers several is
// under one of them. A route that is not here asks nothing of a Mac, or
// has skipped may: TestEveryRouteSaysWhatItAsksOfAMac holds each route to
// one or the other, and the table of who may act to asking.
var macActs = map[string]actKind{
	"POST /api/devices/{name}/exec":                execAct,
	"POST /api/jobs":                               jobAct,
	"POST /api/mesa/jobs":                          jobAct,
	"POST /api/jobs/{id}/retry":                    jobAct,
	"POST /api/jobs/{id}/cancel":                   cancelAct,
	"POST /api/jobs/{id}/publish":                  publishAct,
	"POST /api/devices/{name}/reset":               resetAct,
	"POST /api/devices/{name}/lease":               leaseAct,
	"DELETE /api/devices/{name}/lease":             endLeaseAct,
	"POST /api/devices/{name}/screenshot":          watchAct,
	"GET /api/devices/{name}/logs":                 watchAct,
	"GET /api/stream":                              watchAct,
	"GET /api/devices/{name}/screen":               screensAct,
	"GET /api/devices/{name}/screens":              screensAct,
	"GET /api/devices/{name}/screens/{file}":       screensAct,
	"POST /api/devices/{name}/sign-in":             signInAct,
	"GET /auth/github/callback":                    signInAct, // when it ends a lab sign-in
	"POST /api/devices/{name}/recovery-mode":       recoveryModeAct,
	"POST /api/devices/{name}/agent-update":        agentUpdateAct,
	"POST /api/devices/{name}/window":              windowAct,
	"POST /api/devices/{name}/counted":             countedAct,
	"POST /api/devices/{name}/macos/at-mac":        atMacAct,
	"POST /api/installed/{release}/manifest":       freezeManifestAct,
	"POST /api/installed/{release}/entry/{device}": freezeAct,
	"POST /api/installed/{release}/promote":        promoteAct,
	"POST /api/compares":                           compareAct,
	"POST /api/perf/rerun":                         perfRerunAct,
	"POST /api/builds":                             buildAct,
	"POST /api/artifacts":                          uploadForAct,
	"POST /api/artifacts/uploads":                  uploadForAct,
	"PUT /api/artifacts/uploads/{sha}/parts/{n}":   uploadForAct,
	"POST /api/artifacts/uploads/{sha}/close":      uploadForAct,
	"POST /api/agent/upload":                       agentUploadAct,

	"GET /boot":                                   bootAct,
	"POST /boot":                                  bootAct,
	"GET /jobs/{id}":                              cancelAct,
	"POST /jobs/{id}/cancel":                      cancelAct,
	"POST /jobs/{id}/retry":                       jobAct,
	"POST /jobs/{id}/publish":                     publishAct,
	"POST /compares/{id}/done":                    doneAct,
	"GET /macs":                                   leaseAct,
	"GET /macs/{name}":                            watchAct,
	"POST /macs/{name}/lease":                     leaseAct,
	"POST /macs/{name}/renew":                     renewAct,
	"POST /macs/{name}/release":                   releaseAct,
	"POST /macs/{name}/hard-reset":                resetAct,
	"POST /macs/{name}/window":                    windowAct,
	"POST /macs/{name}/counted":                   countedAct,
	"POST /macs/{name}/macos/at-mac":              atMacAct,
	"POST /people/{id}/leases/{mac}/end":          endLeaseAct,
	"GET /releases":                               promoteAct,
	"POST /releases/{release}/macs/{mac}/promote": promoteAct,
	"GET /my-macs":                                ownMacAct,
	"GET /my-macs/{name}":                         ownMacAct,
	"POST /my-macs/{name}/pause":                  ownMacAct,
	"POST /my-macs/{name}/resume":                 ownMacAct,
	"POST /my-macs/{name}/limit":                  ownMacAct,
	"POST /my-macs/{name}/remove-limit":           ownMacAct,
	"POST /my-macs/{name}/window":                 ownMacAct,
	"POST /my-macs/{name}/macos":                  ownMacAct,
	"POST /my-macs/{name}/leave":                  ownMacAct,
	"POST /my-macs/{name}/reports/{id}/delete":    ownMacAct,
}

// errLeased is the answer to what leaves a Mac under a Lease alone,
// errNoLease to what needs the person's own Lease still, and errNotTheirs to
// what is someone else's to do: the caller has the words for each.
var (
	errLeased    = errors.New("the Mac is under a Lease")
	errNoLease   = errors.New("the person's own Lease on the Mac ended")
	errNotTheirs = errors.New("not this person's to do")
)

// may is why who may not do a on v now, or nil. v is nil when the lab has
// no Mac of the name asked for. The caller does not hold v.mu.
func (s *Server) may(who actor, v *dev, a act) error {
	if heard := s.asked.Load(); heard != nil {
		(*heard)(who, v, a.kind)
	}
	switch a.kind {
	case execHeldAct:
		if !s.holdsLease(v, who.Person) {
			return errNoLease
		}
	case installedAct:
		name := v.snapshot().Name
		switch seen := a.lease; {
		case who.Handle != "" && !s.holdsLease(v, who.Person):
			return refuse(409, "an Installed run on %s needs your own Lease on it, a Maintainer's too: `lab lease %s`", name, name)
		case who.Handle == "" && (seen == nil || seen.Holder != a.holder || s.now().After(seen.Expires)):
			return refuse(409, "%s must be leased by the job's holder (%q) for an installed job", name, a.holder)
		}
	case crashAct:
		if !who.isMaintainer() {
			return refuse(403, "a Crash test is a Maintainer's")
		}
	case retryOfferAct:
		if !who.OnMTeam() || a.job.Spec.Compare != nil && !who.isMaintainer() {
			return errNotTheirs
		}
	case resetOfferAct:
		if !who.isMaintainer() && !a.mine {
			return errNotTheirs
		}
	case proveAct:
		if !who.isMaintainer() {
			return refuse(http.StatusForbidden, "a Proving reset is a Maintainer's: it is aimed at a port, not at a Mac")
		}
	case leaseAct:
		found, err := s.mayLease(v, who.Person, a.holder)
		if a.found != nil {
			*a.found = found
		}
		return err
	case renewAct:
		if l := a.lease; l == nil || !leaseIsOf(l, who.Person) {
			return refuse(409, "you hold no Lease on %s to renew", v.snapshot().Name)
		}
	case releaseAct:
		if !s.holdsLease(v, who.Person) {
			return refuse(409, "you hold no Lease on %s to release", v.snapshot().Name)
		}
	case endLeaseAct:
		switch l, p, name := a.lease, who.Person, v.snapshot().Name; {
		case leaseIsOf(l, p) && (a.holder == "" || l.Holder == a.holder):
		case !a.force && !leaseIsOf(l, p):
			return refuse(409, "%s is leased by %s %s; only %s can release it, or a Maintainer with `lab release %s --force`", name, l.Who(), until(l), orStr(l.Owner(), l.Holder), name)
		case !a.force:
			return refuse(409, "leased by %s, not %s", l.Holder, a.holder)
		case !p.isMaintainer():
			return refuse(403, "only a Maintainer ends another person's Lease")
		}
	case freezeAct:
		return s.mayFreeze(v, who.Person)
	case freezeManifestAct:
		if !who.isMaintainer() && !slices.ContainsFunc(a.macs, func(name string) bool { return s.leasesMac(who.Person, name) }) {
			return refuse(403, "an M team member freezes a Release's manifest under their own Lease on one of its Macs (%s): `lab lease <mac>` first", strings.Join(a.macs, ", "))
		}
	case promoteAct:
		if !who.isMaintainer() {
			return refuse(403, "Promotion stays with Maintainers")
		}
		if v != nil && v.snapshot().IsVolunteer() {
			return refusedOnVolunteers("a Promotion", v.snapshot().Name)
		}
	case recoveryModeAct:
		// The Maintainer's own Lease by account, as every fence asks; the
		// holder label is checked apart.
		if seen := a.lease; !s.holdsLease(v, who.Person) || seen == nil || seen.Holder != a.holder || seen.Expires.Sub(s.now()) < 30*time.Second {
			return errNoLease
		}
	case compareAct:
		if !who.isMaintainer() {
			return refuse(403, "a Compare is for Maintainers")
		}
	case perfRerunAct:
		if !who.isMaintainer() && !s.holdsLease(v, who.Person) {
			name := v.snapshot().Name
			return refuse(403, "a Performance rerun is a Maintainer's, or the Lease holder's of %s: `lab lease %s` first", name, name)
		}
	case signInAct:
		return s.maySignIn(v, &who.Person)
	case atMacAct:
		if d := v.snapshot(); !mayAtMac(who.Person, d) {
			return refuse(403, "only %s's Volunteer or a Maintainer says they are at it", d.Name)
		}
	case cancelAct:
		return mayCancel(who.Person, a.job)
	case publishAct:
		return mayPublish(who.Person, a.job)
	case doneAct:
		if !s.mayHands(who.Person, a.job) {
			return errNotTheirs
		}
	case buildAct:
		switch {
		case who.as.team == "":
		case !s.cfg.MTeamBuilds:
			return refuse(403, "%s", teamBuildsClosed)
		case v == nil || !s.holdsLease(v, who.Person):
			return refuse(403, "an M team member builds only for a job on a Mac they lease: name the Mac (--device MAC) while you hold its Lease")
		}
	case uploadForAct:
		switch {
		case who.as.team == "":
		case a.build && !s.cfg.MTeamBuilds:
			return refuse(403, "%s", teamBuildsClosed)
		case v == nil || !s.holdsLease(v, who.Person):
			return refuse(403, "%s", teamUploadsNeed)
		}
	case configAct:
		// The Builder reads a Mac's kernel config whoever holds the Mac.
	case windowOverrideAct:
		if !who.Admin || who.Blocked {
			return refuse(http.StatusForbidden, "%s", a.why)
		}
	case countedAct:
		if !who.isMaintainer() {
			return refuse(http.StatusForbidden, "Only a Maintainer marks a Mac Counted.")
		}
	default:
		if v == nil {
			return errNotSeen
		}
		v.mu.Lock()
		defer v.mu.Unlock()
		return s.underLock(who, v, a)
	}
	return nil
}

// mayLocked is may for the acts answered from the Mac's own state, asked
// by a caller that holds v.mu.
func (s *Server) mayLocked(who actor, v *dev, a act) error {
	if heard := s.asked.Load(); heard != nil {
		(*heard)(who, v, a.kind)
	}
	return s.underLock(who, v, a)
}

func (s *Server) underLock(who actor, v *dev, a act) error {
	switch a.kind {
	case execAct:
		if err := s.fenceLocked(v, who.Person, fenceExec); err != nil {
			return err
		}
		if err := s.mayDoLocked(who.as, v, actExec); err != nil {
			return refuse(403, "%v", err)
		}
	case execSentAct:
		switch l := v.liveLeaseLocked(); {
		case l != nil && leaseIsOf(l, who.Person) && l.Extended:
			return refuse(409, "%s", extendedOnly(l, v.d.Name, fenceExec.what))
		case l == nil || !leaseIsOf(l, who.Person):
			return errNoLease
		}
	case jobAskedAct:
		if who.AccountID == 0 || who.isMaintainer() {
			return nil
		}
		if err := s.fenceLocked(v, who.Person, fenceJobs); err != nil {
			return err
		}
		switch spec := a.spec; {
		case spec.Baseline:
			return refuse(403, "a baseline is a Maintainer's to run")
		case spec.Source != "" && spec.Kernel == "":
			return refuse(403, "building a kernel from source is a Maintainer's until M team builds open: boot a kernel that is already built")
		case spec.RecoveryMode != "" || spec.RecoveryTransaction != "":
			// The policy stays on the Mac past the job and the Lease.
			return refuse(403, "a Mac's recovery policy is a Maintainer's to set: leave recovery_mode out")
		}
	case jobScriptAct:
		return s.mayDoLocked(callerFor(who.Handle), v, actScript(a.why))
	case jobAct:
		if j := a.job; j != nil {
			// As it starts: an M team member's job runs only under their
			// own Lease.
			if j.AccountID == 0 || who.isMaintainer() {
				return nil
			}
			if l := v.liveLeaseLocked(); l != nil && leaseIsOf(l, who.Person) {
				return nil
			}
			return errors.New("@" + j.Maintainer + " holds no Lease on " + j.Spec.Device + " any more")
		}
		// As it is taken: the fence, for anyone but the lab's own actors.
		if who.Handle != "" {
			return s.fenceLocked(v, who.Person, fenceJobs)
		}
	case turnAct:
		if l := v.liveLeaseLocked(); l != nil && !leaseCovers(l, a.owner) {
			return refuse(409, "%s is leased by %s %s", v.d.Name, l.Who(), until(l))
		}
	case bootAct:
		return s.fenceLocked(v, who.Person, fenceJobs)
	case resetAct:
		switch who.lab {
		case labLadder:
			// The recovery ladder brings a Mac back whoever holds it.
			return nil
		case labIdleReset:
			if v.liveLeaseLocked() != nil {
				return errLeased
			}
			return nil
		}
		return s.fenceLocked(v, who.Person, fenceReset)
	case watchAct:
		return s.mayDoLocked(who.as, v, actWatch)
	case screensAct:
		if who.as.team != "" {
			return s.mayDoLocked(who.as, v, actWatch)
		}
	case scheduleAct:
		if v.liveLeaseLocked() != nil {
			return errLeased
		}
	case agentUpdateAct:
		if l := v.liveLeaseLocked(); l != nil {
			return refuse(409, "%s is not idle: %s holds a Lease on it until %s. lab agent-update waits for no job and no Lease", v.d.Name, l.Who(), l.Expires.Format(time.TimeOnly))
		}
	case recoverySetAct:
		if err := s.mayDoLocked(who.as, v, actRecovery); err != nil {
			return refuse(403, "%v", err)
		}
	case agentUploadAct:
		return s.mayDoLocked(who.as, v, actUpload)
	case ownMacAct:
		if v.forgotten || v.d.State == api.StateLeft || !v.d.IsVolunteer() || who.Blocked || who.AccountID == 0 || v.d.VolunteerID != who.AccountID {
			return refuse(http.StatusNotFound, "No Mac of yours has that name.")
		}
	case windowAct:
		// A stale form cannot change a Mac that took the name since.
		switch notTheirs := refuse(http.StatusNotFound, "No Mac of yours has that name."); {
		case v.forgotten || v.d.State == api.StateLeft || !v.d.IsVolunteer() || who.Blocked || who.AccountID == 0:
			return notTheirs
		case a.enrollment != "" && v.d.ID != a.enrollment:
			return refuse(http.StatusConflict, "This Mac's enrollment changed; reload the page and try again.")
		case a.asAdmin && !who.Admin:
			return notTheirs
		case a.asAdmin || v.d.VolunteerID != who.AccountID && who.Admin:
			*a.override = true
		case v.d.VolunteerID != who.AccountID:
			return notTheirs
		}
	default:
		panic(fmt.Sprintf("may: no rule for %q", a.kind))
	}
	return nil
}
