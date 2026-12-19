---
status: accepted
---

# Only Admin acts on a Mac without a Lease

Until now a Maintainer could do almost everything on any free Mac without a Lease: run jobs, boot a kernel once, Hard reset, and watch the screen and the journal, even of a Mac another person held. Only `lab exec`, Installed runs and recovery mode asked for their own Lease (spec, "Access to a Mac, in three rules" and "The Lease"). With more Maintainers and Macs, that leaves no record of who had a Mac when something ran on it, and nothing stops two people working on one Mac at once.

We decided that whatever a person does that runs or changes something on a Mac, or watches it live, needs that person's own Lease on it, Maintainers included.

## What needs the person's own Lease

- `lab exec`, as today.
- Jobs: `lab run`, Mesa jobs, crash tests, retries and the boot flow. The Lease is asked when the job is taken and again when it starts: a Maintainer's job starts only under their own Lease, as an M team member's does today. A Lease's end cancels its holder's queued jobs, as today, and a job that reaches its start without its person's Lease is cancelled: none waits for a new Lease.
- Hard reset and Proving reset.
- Promotion, because it writes the Mac's Known-good kernel.
- Signing a Lab-owned Mac in with `lab sign-in`.
- The live screen and the journal.
- Installed runs, freeze-entry and recovery mode. They ask everyone for their own Lease today, Admin included, and still do.

A Compare and a Performance rerun still take the Lease themselves when the Mac is free and give it back when they end.

The serial console stays out of the lab: its routes answer as today, 410 to whoever could reach them, and are no act of this rule.

## Admin

Admin may do these on a free Mac without a Lease: run a command or a job, reset, promote, sign a Lab-owned Mac in, and watch. It is there mostly to update the lab's own tooling.

- Never under another person's Lease. Admin waits, or ends the Lease, which is recorded, as a Maintainer does today.
- A Volunteer's Access level and Availability window bind Admin like everyone. What is never done on a Volunteer's Mac (resets, Installed runs, Promotion) still is not.
- Agent update by a person becomes Admin's alone, and still needs the Mac free of any Lease. The lab's own Agent rollout is untouched.
- A Mac with no baseline takes no Lease, so the first baseline of a Lab-owned Mac is Admin's to run. A Volunteer's Mac gets its own from the lab, as today.
- Each act without a Lease is posted to the Lab group in one line and kept in `labd`'s log. A `lab exec` is in the Exec record as always, marked as run without a Lease.
- Admin is still set only in `labd`'s configuration.

## What needs no Lease

For a Maintainer, as today:

- cancelling a job (an M team member cancels only their own)
- ending someone else's Lease
- ending an enrollment, or forgetting a Mac
- pressing Done, which the lending Volunteer may also do
- reading what is finished: jobs, results, logs, kept screens, and the state of the fleet
- asking the Builder to build for a Mac, which touches no Mac

New, and narrow: a Maintainer may ask for a Hard reset of a Mac in Needs hands that nobody holds. In any other state they take a Lease first, which a Mac that is offline or in Needs hands still gives.

The at-the-Mac macOS run stays as it is. The person is at the Mac, the lab's own job does the work, and the lab takes the Mac for it only when nobody holds a Lease.

A Volunteer holds no Lease and needs none for their own Mac: its controls, its screens and logs, its macOS set-up, and signing it in.

The lab's own work is not a person and is not fenced: the first baseline, scheduled Performance runs, macOS runs, the Known-good refresh, the Agent rollout, the recovery ladder, the reset of an idle Mac, and the Builder.

## Considered options

- **Keep today's rule.** Rejected by the owner: a Maintainer's work on a free Mac leaves no Lease behind it.
- **No exceptions at all, Admin included.** Updating the lab's tooling on every Mac would then mean taking a Lease on each, one by one.
- **Lease-free cancel and reset for nobody.** A runaway job or a hung Mac nobody holds would wait for someone to take a Lease first.
- **A Lease for the at-the-Mac macOS run.** The lab's own job needs the Mac free of Leases, so the person's Lease would have to be handed to the lab as the run starts. That is machinery for no gain: the person is already at the Mac.

## Consequences

- Rule 1 of "Access to a Mac, in three rules" becomes: a Maintainer may do everything on a Mac they lease; Admin may also act on a free Mac. "What it fences", "Maintainers wait" and "Hard reset" in "The Lease" change to match, with the other lines of the spec, the README, `lab`'s usage and the MCP tools' descriptions that state the old rule.
- About twenty places in `labd` decide for themselves today whether a person may act on a Mac. They come to ask one function first, with no change in behaviour, and the rule changes there.
- About 150 tests have a Maintainer act on a free Mac without a Lease. The test harness gains an Admin, and each test says which it means.
- The gate test for `lab exec` turns round: Admin passes on a free Mac and is recorded; a Maintainer without a Lease is refused.
- A refusal for lack of a Lease says how to take one.
- `/api/auth` keeps its `role` word for older `lab` versions. Its `kind`, and `/api/me`, tell Admin from Maintainer.
- Maintainers who used to act on a free Mac now take a Lease first. A Maintainer may still ask for up to 24 hours and is not held to one per Configuration.
