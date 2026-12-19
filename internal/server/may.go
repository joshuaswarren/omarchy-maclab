package server

import (
	"errors"
	"fmt"
	"net/http"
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
	// actJob the job as it starts.
	spec *api.JobSpec
	job  *api.Job
	// owner is whose the job is, to a Lease.
	owner jobOwner
	// holder is a holder label; lease the Lease the caller read; force
	// that a Lease is ended whoever holds it; mine that the caller found
	// the person holds the Mac's Lease.
	holder string
	lease  *api.Lease
	force  bool
	mine   bool
	// why is what a job needs Access level Full for.
	why string
	// found is where the Lease rule says what it found.
	found *leaseAsked
}

// actKind names an act: what a route is registered with (macActs).
type actKind string

const (
	actExecKind      actKind = "lab exec"
	actExecHeld      actKind = "lab exec, its Lease still held"
	actExecSent      actKind = "lab exec, as its command is queued"
	actJobAsked      actKind = "a job, as it is asked for"
	actJobScript     actKind = "a job that needs Access level Full"
	actJobInstalled  actKind = "an Installed run"
	actJob           actKind = "a job"
	actJobTurn       actKind = "a job's turn on the Mac"
	actBoot          actKind = "the boot flow"
	actCrash         actKind = "a Crash test"
	actReset         actKind = "a Hard reset"
	actResetOffered  actKind = "a Hard reset, offered on Macs"
	actProve         actKind = "a Proving reset"
	actWatchLive     actKind = "the live screen and journal"
	actKeptScreens   actKind = "the kept screens"
	actLeaseTake     actKind = "a Lease"
	actLeaseRenew    actKind = "a Lease made longer"
	actLeaseRelease  actKind = "the release of their Lease"
	actLeaseEnd      actKind = "the end of a Lease"
	actSchedule      actKind = "the lab's own schedule"
	actAgentUpdate   actKind = "an agent update"
	actFreeze        actKind = "freeze-entry"
	actPromote       actKind = "Promotion"
	actRecoverySet   actKind = "the Mac's recovery policy"
	actRecoveryMode  actKind = "recovery mode"
	actCompare       actKind = "a Compare"
	actPerfRerun     actKind = "a Performance rerun"
	actCancel        actKind = "the cancel of a job"
	actPublish       actKind = "a job's report, published"
	actHands         actKind = "Done"
	actBuilderConfig actKind = "the Mac's kernel config, for a build"
)

// toExec is lab exec; toKeepExec that its Lease is still held once the
// request is a session of it; toSendExec the last look, as the command is
// queued for the Mac.
var (
	toExec     = act{kind: actExecKind}
	toKeepExec = act{kind: actExecHeld}
	toSendExec = act{kind: actExecSent}
)

// toAskJob is a job as labd first hears of it, before it reads the rest:
// what an M team member's job needs, and what stays with Maintainers.
func toAskJob(spec *api.JobSpec) act { return act{kind: actJobAsked, spec: spec} }

// toRunScript is a job that needs Access level Full, and why says for what.
func toRunScript(why string) act { return act{kind: actJobScript, why: why} }

// toRunInstalled is an Installed run under this holder label; seen is the
// Mac's Lease as the job's admission read it.
func toRunInstalled(holder string, seen *api.Lease) act {
	return act{kind: actJobInstalled, holder: holder, lease: seen}
}

// toRunJob is a job on the Mac as labd takes it, and toStartJob the same
// job as it starts: one act, asked at both moments.
var toRunJob = act{kind: actJob}

func toStartJob(j *api.Job) act { return act{kind: actJob, job: j} }

// toTakeTurn is a job of o's having the Mac now, asked when labd takes the
// job and for as long as it is queued: the Lease's own rule, which goes by
// whose the job is, whoever asks.
func toTakeTurn(o jobOwner) act { return act{kind: actJobTurn, owner: o} }

var (
	// toBoot is the boot flow offering to queue a job on the Mac; toCrash a
	// Crash test asked there.
	toBoot  = act{kind: actBoot}
	toCrash = act{kind: actCrash}
	// toReset is a Hard reset, toProve a Proving reset before its port is
	// read.
	toReset = act{kind: actReset}
	toProve = act{kind: actProve}
	// toWatch is the Mac's live screen and journal; toSeeScreens its kept
	// screens.
	toWatch      = act{kind: actWatchLive}
	toSeeScreens = act{kind: actKeptScreens}
	// toRelease is the person's own Lease released on the lab's pages.
	toRelease = act{kind: actLeaseRelease}
	// toSchedule is work the lab's own schedule puts on a Mac, and
	// toUpdateAgent the Mac's lab-agent replaced by the lab's: both leave
	// a Mac under a Lease alone.
	toSchedule    = act{kind: actSchedule}
	toUpdateAgent = act{kind: actAgentUpdate}
	// toFreeze is freeze-entry and toPromote a Promotion.
	toFreeze  = act{kind: actFreeze}
	toPromote = act{kind: actPromote}
	// toSetRecovery is the Mac's recovery policy set by hand.
	toSetRecovery = act{kind: actRecoverySet}
	// toCompare is a Compare and toRerunPerf a Performance rerun, before
	// either takes the Lease itself.
	toCompare   = act{kind: actCompare}
	toRerunPerf = act{kind: actPerfRerun}
	// toReadConfig is the Builder reading the Mac's kernel config.
	toReadConfig = act{kind: actBuilderConfig}
)

// toLease is a Lease taken or renewed under this holder label; found is
// what the Lease rule found.
func toLease(holder string, found *leaseAsked) act {
	return act{kind: actLeaseTake, holder: holder, found: found}
}

// toRenew is l, the Lease the lab's pages read on the Mac, made longer.
func toRenew(l *api.Lease) act { return act{kind: actLeaseRenew, lease: l} }

// toEndLease is the end of l, the Mac's Lease: the person's own under this
// holder label, or with force another person's.
func toEndLease(l *api.Lease, holder string, force bool) act {
	return act{kind: actLeaseEnd, lease: l, holder: holder, force: force}
}

// toBeOfferedReset is the Hard reset in the Mac's menu on Macs; mine is
// whether the page found the person holds the Mac's Lease.
func toBeOfferedReset(mine bool) act { return act{kind: actResetOffered, mine: mine} }

// toChangeRecoveryMode is the Mac's recovery mode changed under the
// person's Lease, held under this label; seen is the Lease as read.
func toChangeRecoveryMode(holder string, seen *api.Lease) act {
	return act{kind: actRecoveryMode, holder: holder, lease: seen}
}

// toCancel is the cancel of j, toPublish its report published by hand and
// toPressDone the Done of its hands step.
func toCancel(j *api.Job) act    { return act{kind: actCancel, job: j} }
func toPublish(j *api.Job) act   { return act{kind: actPublish, job: j} }
func toPressDone(j *api.Job) act { return act{kind: actHands, job: j} }

// errLeased is the answer to what leaves a Mac under a Lease alone,
// errNoLease to what needs the person's own Lease still, and errNotTheirs to
// what is someone else's to do: the caller has the words for each.
var (
	errLeased    = errors.New("the Mac is under a Lease")
	errNoLease   = errors.New("the person's own Lease on the Mac ended")
	errNotTheirs = errors.New("not this person's to do")
)

// may is why who may not do a on v now, or nil. v is nil only for an act
// asked before its Mac is looked up (toCompare, toPromote, toCancel,
// toPublish). The caller does not hold v.mu.
func (s *Server) may(who actor, v *dev, a act) error {
	switch a.kind {
	case actExecHeld:
		if !s.holdsLease(v, who.Person) {
			return errNoLease
		}
	case actJobInstalled:
		d := v.snapshot()
		switch seen := a.lease; {
		case who.Handle != "" && !s.holdsLease(v, who.Person):
			return refuse(409, "an Installed run on %s needs your own Lease on it, a Maintainer's too: `lab lease %s`", d.Name, d.Name)
		case who.Handle == "" && (seen == nil || seen.Holder != a.holder || s.now().After(seen.Expires)):
			return refuse(409, "%s must be leased by the job's holder (%q) for an installed job", d.Name, a.holder)
		}
	case actCrash:
		if !who.isMaintainer() {
			return refuse(403, "a Crash test is a Maintainer's")
		}
	case actProve:
		if !who.isMaintainer() {
			return refuse(http.StatusForbidden, "a Proving reset is a Maintainer's: it is aimed at a port, not at a Mac")
		}
	case actLeaseTake:
		found, err := s.mayLease(v, who.Person, a.holder)
		if a.found != nil {
			*a.found = found
		}
		return err
	case actLeaseRenew:
		if l := a.lease; l == nil || !leaseIsOf(l, who.Person) {
			return refuse(409, "you hold no Lease on %s to renew", v.snapshot().Name)
		}
	case actLeaseRelease:
		if !s.holdsLease(v, who.Person) {
			return refuse(409, "you hold no Lease on %s to release", v.snapshot().Name)
		}
	case actResetOffered:
		if !who.isMaintainer() && !a.mine {
			return errNotTheirs
		}
	case actLeaseEnd:
		switch l, p, name := a.lease, who.Person, v.snapshot().Name; {
		case leaseIsOf(l, p) && (a.holder == "" || l.Holder == a.holder):
		case !a.force && !leaseIsOf(l, p):
			return refuse(409, "%s is leased by %s %s; only %s can release it, or a Maintainer with `lab release %s --force`", name, l.Who(), until(l), orStr(l.Owner(), l.Holder), name)
		case !a.force:
			return refuse(409, "leased by %s, not %s", l.Holder, a.holder)
		case !p.isMaintainer():
			return refuse(403, "only a Maintainer ends another person's Lease")
		}
	case actFreeze:
		return s.mayFreeze(v, who.Person)
	case actPromote:
		if !who.isMaintainer() {
			return refuse(403, "Promotion stays with Maintainers")
		}
		if v != nil && v.snapshot().IsVolunteer() {
			return refusedOnVolunteers("a Promotion", v.snapshot().Name)
		}
	case actRecoveryMode:
		seen := a.lease
		if !s.holdsLease(v, who.Person) || seen == nil || seen.Holder != a.holder || seen.Expires.Sub(s.now()) < 30*time.Second {
			return errNoLease
		}
	case actCompare:
		if !who.isMaintainer() {
			return refuse(403, "a Compare is for Maintainers")
		}
	case actPerfRerun:
		if !who.isMaintainer() && !s.holdsLease(v, who.Person) {
			name := v.snapshot().Name
			return refuse(403, "a Performance rerun is a Maintainer's, or the Lease holder's of %s: `lab lease %s` first", name, name)
		}
	case actCancel:
		return mayCancel(who.Person, a.job)
	case actPublish:
		return mayPublish(who.Person, a.job)
	case actHands:
		if !s.mayHands(who.Person, a.job) {
			return errNotTheirs
		}
	case actBuilderConfig:
		// The Builder reads a Mac's kernel config whoever holds the Mac.
	default:
		if v == nil {
			return errNotSeen
		}
		v.mu.Lock()
		defer v.mu.Unlock()
		return s.mayLocked(who, v, a)
	}
	return nil
}

// mayLocked is may for the acts answered from the Mac's own state. Caller
// holds v.mu.
func (s *Server) mayLocked(who actor, v *dev, a act) error {
	switch a.kind {
	case actExecKind:
		if err := s.fenceLocked(v, who.Person, fenceExec); err != nil {
			return err
		}
		if err := s.mayDoLocked(who.as, v, actExec); err != nil {
			return refuse(403, "%v", err)
		}
	case actExecSent:
		switch l := v.liveLeaseLocked(); {
		case l != nil && leaseIsOf(l, who.Person) && l.Extended:
			return refuse(409, "%s", extendedOnly(l, v.d.Name, fenceExec.what))
		case l == nil || !leaseIsOf(l, who.Person):
			return errNoLease
		}
	case actJobAsked:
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
	case actJobScript:
		return s.mayDoLocked(callerFor(who.Handle), v, actScript(a.why))
	case actJob:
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
	case actJobTurn:
		if l := v.liveLeaseLocked(); l != nil && !leaseCovers(l, a.owner) {
			return refuse(409, "%s is leased by %s %s", v.d.Name, l.Who(), until(l))
		}
	case actBoot:
		return s.fenceLocked(v, who.Person, fenceJobs)
	case actReset:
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
	case actWatchLive:
		return s.mayDoLocked(who.as, v, actWatch)
	case actKeptScreens:
		if who.as.team != "" {
			return s.mayDoLocked(who.as, v, actWatch)
		}
	case actSchedule, actAgentUpdate:
		if v.liveLeaseLocked() != nil {
			return errLeased
		}
	case actRecoverySet:
		if err := s.mayDoLocked(who.as, v, actRecovery); err != nil {
			return refuse(403, "%v", err)
		}
	default:
		panic(fmt.Sprintf("may: %s is not asked under the Mac's lock", a.kind))
	}
	return nil
}
