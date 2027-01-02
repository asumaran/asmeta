## v0.18.0 (2027-01-02)

* ci(release): build without the plugin manifest (5ced7a3)
* test(hook): pin the turn written under desktop-turn.sh's id (35d5cff)
* chore: drop the herdr plugin manifest and install standalone (877ca41)
* feat(hook): take Herdr Desktop's terminal id without herdr (72bf2b7)

## v0.17.0 (2027-01-02)

* test(tokens): pin that the Coder's own branch is enough for the mark (52b0555)
* feat(tokens): mark the Coder bot's work with $coder (b2a37b8)

## v0.16.0 (2026-12-31)

* fix(folders): match the TUI's descriptor and survive slow or lone runs (22c372b)
* feat(folders): keep a descriptor per linked worktree (699cee3)

## v0.15.1 (2026-12-29)

* fix(harness): take a checkout's ticket from the lineage record (132a8d2)

## v0.15.0 (2026-12-29)

* feat: refresh the ticket and PR caches of folders with no workspace (5f7b80e)

## v0.14.1 (2026-12-24)

* fix(turn): write the stop reason in English (fde430c)

## v0.14.0 (2026-12-24)

* fix(turn): claim no pending items only when GitHub just answered (fd455be)
* fix(turn): trust a pending list only for its own stop and with known facts (00fb068)
* feat(turn): list what is pending when an agent stops, off by default (08cbb1c)

## v0.13.0 (2026-12-24)

* fix(turn): keep questions a passing idle or a moved pane would lose (a4bd479)
* fix(turn): survive early, late and lost turn events (bc78967)
* feat(turn): say why each space's agent stopped (9b598d8)

## v0.12.0 (2026-12-19)

* feat(ai): pick the descriptor language per repo owner (0b8c56b)
* feat(ai): write descriptors in english by default (523766c)

## v0.11.1 (2026-12-14)

* fix(prs): borrow a ticket's PR only when it fits the space's branch (b7aaaa1)
* refactor(prs): move the ticket branch match into the shared PR cache file (f4a4ef6)

## v0.11.0 (2026-12-09)

* feat: publish the ticket state under a token per tracker (2497cb3)
* feat(jira): publish the ticket state and priority tokens (4982c2a)
* feat: publish the PR label in parts for the sidebar to style (32a70f2)
* style: make the worktree separator a dotted rule (3f0c63f)
* feat: publish a separator token on linked worktrees (a9b537c)
* fix: report tokens in calls of at most 16, test the Linear priority query (758a556)
* feat(linear): publish the ticket priority as a token (e4cbaca)
* feat(linear): publish the full state name as its own token (649e840)
* feat(linear): publish the state code only in its own token (2fcbe7f)
* feat(linear): write the ticket state code in lower case (a0831bd)

## v0.10.0 (2026-12-08)

* feat(linear): read Linear tickets and publish session and URL tokens (7535554)
* fix(label): keep a hand-typed label on a space asmeta owns (baa53e1)
* docs: sync README, manifest, and CLAUDE.md with current tokens (b482d4c)
* fix: deduplicate Jira, PR search, and pane lookups and expand tests (f406851)

## v0.9.4 (2026-11-25)

* fix(ai): build the descriptor from titles (342a040)

## v0.9.3 (2026-11-15)

* fix(ticket): read lower-case tickets from branches (a023629)

## v0.9.2 (2026-11-07)

* fix(harness): keep native records blocked on the user (a03eea1)

## v0.9.1 (2026-11-06)

* fix(harness): ignore finished native lineage records (5a57ae9)

## v0.9.0 (2026-11-05)

* feat(sidebar): show a ticket's PR opened from another branch (2d40139)
* docs(readme): row 2 no longer shows the branch (7dc6b8f)

## v0.8.0 (2026-11-02)

* feat(sidebar): show a GitHub-issue ticket as #n (f4dea27)
* feat(sidebar): PR review state, conflicts and checks (fdfd0b9)

## v0.7.0 (2026-11-01)

* feat(sidebar): keep a deleted worktree's row (77a2dad)

## v0.6.1 (2026-10-30)

* fix(sidebar): give back labels asmeta set (7441e95)
* fix(harness): ignore lineage records of gone agents (b762241)

## v0.6.0 (2026-10-29)

* feat(prs): per-account graphql refresh (2f3d949)

## v0.5.1 (2026-10-20)

* fix(sidebar): drop stale PR tag on main checkouts (4f03939)

## v0.5.0 (2026-10-17)

* feat(harness): deterministic record pick in shared workspaces (8e04335)

## v0.4.1 (2026-10-17)

* fix(sidebar): lowercase issue#/pr# token prefixes (349d69c)

## v0.4.0 (2026-10-17)

* feat(sidebar): bare titles, Issue#n/PR#n tokens (2d0f2dc)
* feat(sidebar): let herdr own space labels, rename only owned spaces (3e744ee)
* fix(harness): match lineage records by workspace id (03a1b65)

## v0.3.0 (2026-10-08)

* feat: render aswork coordinator spaces in the sidebar (47f1549)
* feat: publish harness and harness_ref workspace tokens (e0e7659)

## v0.2.0 (2026-10-08)

* perf: replay last published tokens at startup (c360370)

## v0.1.0 (2026-10-03)

* feat: write the shared pr cache with one query per refresh (7f45d2b)
* feat: rewrite asmeta in go (23eff44)
* docs: add readme and license for the standalone repo (0537ec3)
* feat(herdr): two-line sidebar rows with ai descriptors (365d0d4)
* feat(herdr): add the asmeta sidebar plugin (577746f)

