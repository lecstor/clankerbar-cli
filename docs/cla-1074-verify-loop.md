# CLA-1074: why MAK-594's verify hand-over looped 255 times and never parked

Diagnosis record for makesPDF MAK-594 (task `9e4e6f92-f28c-4d04-ad91-c468ce49e4b1`),
2026-12-15 23:53 UTC to 2026-12-16 08:10 UTC. No code changed here; the two fixes are
filed as CLA-1075 and CLA-1076.

## Evidence

- **Prod D1 event rows** quoted in CLA-1074 (read-only `wrangler d1 execute` on
  2026-12-16): per cycle `task_reclaimed` -> `task_updated {outcome}` ->
  `lease_ended {"reason":"driver ended a dead session's lease","previousLeaseSeconds":1800,"driverReleased":true}`
  -> `phase_session {"phase":"verify"}`, then the next `task_reclaimed` ~3 s later.
  At park time `phasesDone` had `implement`, `review`, `fix` and no `verify`; the park
  message was the reclaim-bound wording ("3 expired leases without reaching `in_review`
  again ... each hand-over charged against this budget recorded nothing").
  A fresh prod query was not possible in this session (no `CLOUDFLARE_API_TOKEN`); the
  headless logs below corroborate every row.
- **Headless iteration logs still exist** on this Linux host:
  `~/.local/state/clankerbar/loop/roster/headless-clanker1-29bd62029d4f0422/` and
  `headless-clanker2-90e533cc05726e93/`.
  `daemon.log` has 217 verify sessions on clanker1 (09:53:02 to 17:06:32 AEST =
  23:53 to 07:06 UTC) and 38 on clanker2 (17:13:38 to 18:10:57 AEST = 07:13 to
  08:10 UTC): 255 total. Every one logged the same refusal:
  `submit_for_review refused: {"error":{"code":"stale_delivery_commit", ...}}`
  (first: clanker1 `daemon.log` line 30014; last: clanker2 line 32354).
  One verify iteration log is
  `iteration-20261216-101905-d2-pverify-a0-6f04ca2e.log` (done report:
  `verdict: pass`, `reviewedTip: f81d8e68403e...`, findingUpdates marking
  `1.review-1.1` fixed at `5d6b8022`, `2.review-1.1` at `401390dc`, `3.review-2.1` at
  `f81d8e68`).
- **Code**: clankerbar-cli at this worktree's base `5b50a88` (the deployed binary was
  v0.33.2, whose verify path is unchanged), and the plane at production main
  `a23b6746` (2026-12-15 13:54 +1000). The plane citations below are specific to
  `a23b6746`: on `origin/staging` (where the CLA-1075/1076 fixes will land) these files
  carry the same logic, except `stale.ts`, whose park check is at shifted lines
  (508-511 instead of 486-497; the `claimWindowProgress` read is at line 498).

## Question 1: why a passing verify session ended without `phasesDone.verify` or `in_review`

The outcome and the durable record **did** write; the hand-over **failed at the plane**:

1. `drainPhase` applies the done report before judging the round
   (`internal/loop/drain_phase.go:113`). `applyVerifyReport`
   (`internal/loop/done_apply.go:316-359`) calls `UpdateFindings` (line 321),
   `RecordOutcome` (line 331) and `AppendReview` (line 352). All succeed: this is the
   `task_updated {outcome}` row in the D1 cycle, and the review-2 verification record
   with `reviewedTip = f81d8e68`.
2. `judgeVerifyRound` (`internal/loop/phase_seam.go:12-50`) then calls
   `handOverVerifiedRound` (`internal/loop/done_apply.go:364-400`). That calls
   `handOverPR` (`internal/loop/pr_handover.go:37-73`), which reads the pushed head
   `f81d8e68`, reuses PR #767, and calls `RecordDelivery` (line 66) -- the
   "runner recorded it as the task's delivery" log line.
3. `handOverVerifiedRound` then calls `SubmitForReview` (`done_apply.go:391`;
   `internal/plane/report_writes.go:286-305`). The plane refuses with
   `stale_delivery_commit` (`apps/web/src/server/mcp/task-write/transition.ts:349-357`),
   so `noteReportWrite` returns without setting `verifyStatus` and the task stays
   `in_progress`. `handBackClaim` then ends the lease for pushed work
   (`internal/loop/claims.go:83-95`), keeping the branch for takeover.

### Candidate rulings

- **CLI verify finish path writes outcome then skips/fails the marker/status write --
  IN for the status write, by-design for the marker.** The status write is attempted
  and fails at the plane refusal above. The phase marker is never attempted:
  `markPhaseDone` (`internal/loop/drain_start.go:213-242`) handles only `implement`,
  `fix` and `review` and returns on the default branch (lines 229-230) for `verify`;
  `handOverVerifiedRound` has no `RecordPhaseDone` call. The start table never reads
  `phasesDone.verify` (`internal/loop/start_phase.go` reads only `implement` and
  `fix`), so the absent marker is not itself what blocked `in_review` or caused the
  retry; it is simply not part of the CLI's verify finish path.
- **Plane refusal of that write (outcome gate, `revisionDrift`, guard in task-write) --
  IN, specifically `stale_delivery_commit`; the outcome gate and `revisionDrift` are
  OUT.** `RecordOutcome` succeeded (the outcome event exists), and the refusal code is
  `stale_delivery_commit`. `assertDeliveryCommitFresh` (`transition.ts:319-358`, called
  at line 388 for `submit_for_review`) computes the effective commit
  `f81d8e68` (the CLI's `submit_for_review` carries no delivery argument, so
  `transition.ts:329` falls back to the stored `before.deliveryCommit` written by the
  `RecordDelivery` in step 2), reads all non-void review records in the newest cycle
  (line 340-341),
  and refuses when some record's `reviewedTip` matches that commit (line 342) **and**
  some finding in that cycle is marked `fixed` at a different commit (lines 343-347).
  In MAK-594 all records were cycle 1 (no human verdict yet): the verify record just
  appended by the CLI had `reviewedTip = f81d8e68`, while review-1 findings from
  earlier rounds in the same cycle were fixed at `5d6b8022` and `401390dc`. The guard
  fired on the post-fix HEAD, i.e. a false positive.
- **Driver treating the session as dead before it finishes -- OUT.** The session ran
  to an orderly exit and the done report was parsed; the logs show the record append,
  the delivery record and the refused `submit_for_review` all completing. The
  `lease_ended` reason "driver ended a dead session's lease" is the plane's wording for
  `release_task(expire: true, driver: true)` (`release.ts:500-503`), which the driver
  sends *after* the phase ends as its pushed-work handback (`claims.go:83-95,162-172`;
  `plane.go:329-355`). `expireLeaseNow` sets `leaseSeconds = 0`
  (`repositories/runs.ts:173-189`), which is why `lastHeartbeatAt == leaseExpiredAt`
  in the next `task_reclaimed`; it is not evidence of a premature kill or a 30-minute
  timeout.

## Question 2: why the no-progress park did not stop the loop

**Counter and rule:** the reclaim ladder's `task.reclaim_count` against
`RECLAIM_BOUND = 2` (`apps/web/src/server/mcp/stale.ts:28`). A dead-lease takeover or
release charges `reclaim_count` only when the dead run's claim window recorded no
progress (`repositories/tasks/claim.ts:171,340,353`), and the sweep parks once
`reclaim_count >= RECLAIM_BOUND` and progress is false (`stale.ts:486-497`; the
takeover door mirrors it in `claim_task.ts:151-165`). The `release-loop.ts`
`no_progress_releases` / `RELEASE_LOOP_BOUND = 3` ladder is **not** involved: it only
covers branchless `release: true` handbacks, while this task kept its branch and
stayed `in_progress` on a dead lease.

**The rule that was true:** `claimWindowProgress` (`claim-window.ts:19-38`) returns
true at line 27 whenever `deliveryDeclaredAt && deliveryAttestedByRun === heldByRunId`.
Every verify cycle's `handOverPR` called `RecordDelivery` *before* the refused
`submit_for_review` (`pr_handover.go:66`). That is a `record_progress(delivery)` call,
which the plane stores via `declareDelivery` with `attestedByRun: before.claimedByRun`
(`patch-write.ts:164-169`) and stamps as `deliveryDeclaredAt`/`deliveryAttestedByRun`
(`repositories/tasks/delivery.ts:58-69`). So each dead verify run attested a delivery,
`claimWindowProgress` returned true, and `reclaim_count` never moved.

**The outcome-only `task_updated` hypothesis is OUT:** `claimWindowProgress` counts
only `task_updated` payloads carrying `branch` or `phasesDone`, or a status move
(`claim-window.ts:30-36`); prose outcomes are deliberately excluded. The progress fact
was the delivery declaration.

**Why the park fired only after the writes stopped:** the growing outcome
(CLA-1073/CLA-1072) eventually made `claim_task` fail to decode its response -- "claiming
MAK-594 failed (claim_task: decode response: unexpected end of JSON input)" at 18:11:01
(clanker2 `daemon.log:32362`), 18:41:28 (clanker1 `daemon.log:34413`) and 19:12:00
(clanker2 `daemon.log:32667`). Those claims ran no session and declared no delivery, so
the expired leases that followed were no-progress. The exact sequence: the 08:11 UTC
reclaim charged 0 (it took over the last verify run, whose delivery was attested); the
08:41 reclaim charged 1; the 09:11 reclaim charged 2; and the 09:45 UTC sweep parked the
lease from the 09:12 failed claim at `reclaimCount == 2`, producing the park and operator
question quoted in the task.

## Fix tasks filed

- **CLA-1075** (plane, `lecstor/clankerbar`) -- fix the `stale_delivery_commit` guard so
  a post-fix HEAD with an earlier finding fixed at a different commit in the same cycle
  is accepted, while the CLA-1065 pre-fix case still refuses.
- **CLA-1076** (plane, `lecstor/clankerbar`) -- make the reclaim progress rule require a
  durable change, so re-recording an unchanged delivery is not progress and the reclaim
  ladder charges and parks a refused hand-over loop.
