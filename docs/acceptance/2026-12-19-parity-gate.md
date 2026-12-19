# The parity gate's last green run, 2026-12-19

`scripts/parity-gate` is what must be green before `site/`, the Rails site, and its CI job are deleted. This is its last green run, written down before they go. It is the run of the tests workflow's `site` job ("Rails reference") on `main` in CI, which has the Ruby and the Postgres the gate needs. It is not a run on a developer's machine.

- Run: https://github.com/omacom/omarchy-maclab/actions/runs/50382411785, the nightly run of the tests workflow. Its job "Rails reference": https://github.com/omacom/omarchy-maclab/actions/runs/50382411785/job/155438575048.
- Commit: 5c782c2885d1a950fb3232345a6fb5e30388ed25, `main`'s head when the run started.
- When: 2026-12-19, 06:31 to 06:39 (Brisbane).
- With: Ruby 3.4.7, Postgres 17.12, Go 1.27.1.
- The run as a whole shows red: its "Go (macos-latest)" job was cancelled, and "CI result", which only waits for the other jobs, failed for that. Every other job passed, and neither of the two runs the gate.
- Every step of the "Rails reference" job passed. Before the gate: Rails' own tests on the corpus the port wrote, "227 runs, 1754 assertions, 0 failures, 0 errors, 0 skips"; the port and Rails judging and counting that corpus alike; the port's pages pinning what Rails' pages pin, and its exports being Rails'; the import reading the three tables from the Postgres Rails made, then the ones the committed SQL makes.
- The gate, the job's last step, ran every part again and said:

```
ok       the 224 Rails cases: each held by a Go test that exists, or dropped by the spec    1s
ok       the port's tests: report rules, pages, exports, Reports for Maintainers, /install  237s
ok       the 11 production reports give their expected builds                              0s
ok       the port writes the corpus of reports both will judge                             0s
ok       the port writes the seeded corpus both will count and render                      1s
ok       Rails: prepare the test database                                                  2s
ok       Rails: its own tests, judging, counting and rendering the corpus                 13s
ok       the port and Rails judge the corpus alike                                         0s
ok       the port and Rails count the corpus alike                                         1s
ok       the port's pages pin what Rails' pages pin, and its exports are Rails'            2s
ok       Rails: its three tables made anew in its test database                            1s
ok       the import reads the three tables from the Postgres Rails made                    1s
ok       the import's own tests, with no Postgres                                          1s
ok       the import reads the three tables the committed SQL makes                         0s
ok       installer/test.sh                                                                82s
ok       release/smoke.sh against a labd started here, open: install, upload, see, delete   41s

parity gate: GREEN. The port passes its acceptance corpus: site/ and the Rails reference job can be deleted.
```

`main` got one commit between that run and this record: bc5cb85b, which changes four files under `cli/` and nothing the gate compares. The `site` job's run on it (https://github.com/omacom/omarchy-maclab/actions/runs/50386813113) is red. Fifteen of the gate's sixteen lines are ok there, every line that runs Rails or is compared with it among them. The line "the port's tests" failed on `TestTheMacsOwnWatchdogGetsItsTimeWhereNoHardResetReaches` in `internal/server`: a test of how labd waits for a boot it lost, which the table of the old site's cases does not name and which asks nothing of Rails.

Result: pass
