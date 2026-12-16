package loop

// closeout_merged_test.go: a close-out claim whose branch GitHub deleted on merge is closed from
// the merged PR, and one with nothing merged is still refused.

import (
	"context"
	"fmt"
	"testing"

	"github.com/lecstor/clankerbar-cli/internal/config"
	"github.com/lecstor/clankerbar-cli/internal/plane"
)

const mergedCommit = "69ad49e7c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0"

type completeCall struct {
	taskID, runID string
	d             plane.CloseOutDelivery
}

// completingReleaser is startReleaser plus the plane's complete_task.
type completingReleaser struct {
	*startReleaser
	completes []completeCall
	err       error
}

func (r *completingReleaser) CompleteCloseOut(_ context.Context, taskID, runID string, d plane.CloseOutDelivery) error {
	r.completes = append(r.completes, completeCall{taskID, runID, d})
	return r.err
}

// closeOutBrief is an approved task offered for its close-out.
func closeOutBrief(ref string) plane.TaskBrief {
	return plane.TaskBrief{
		ID: walkClaimTaskID, Ref: ref, Repo: "acme/repo", Branch: "clanker/11111111-merged",
		HasWIP: true, AwaitingMerge: true,
		PhasesDone: map[string]plane.PhaseDone{config.ImplementPhaseName: {Tip: startTip}},
	}
}

// newMergedCloseOutFixture is a close-out drain whose branch is gone from origin, with the
// pre-claim check, origin read and worktree prep all saying so; lookup answers the merged-PR read.
func newMergedCloseOutFixture(t *testing.T, lookup func() (mergedDelivery, error)) (*startFixture, *completingReleaser, *int) {
	t.Helper()
	brief := closeOutBrief("CLA-1068")
	f := newStartFixture(t, brief, plane.TaskState{Status: "approved"}, twoPhases(), nil)
	rel := &completingReleaser{startReleaser: f.rel}
	f.d.targets[0].Releaser = rel
	f.d.targets[0].Repos = map[string]string{"acme/repo": t.TempDir()}
	gone := originBranchFacts{Known: true}
	f.origin = gone
	f.d.worktreeCheck = func(context.Context, worktreeRequest, string) (string, originBranchFacts, error) {
		return fmt.Sprintf("the branch %s is not on origin", brief.Branch), gone, nil
	}
	f.prepErr = fmt.Errorf("the branch %s is not on origin", brief.Branch)
	lookups := 0
	f.d.mergedDelivery = func(_ context.Context, _, slug, branch, _ string) (mergedDelivery, error) {
		lookups++
		if slug != "acme/repo" || branch != brief.Branch {
			t.Errorf("merged lookup for %s %s, want acme/repo %s", slug, branch, brief.Branch)
		}
		return lookup()
	}
	return f, rel, &lookups
}

func TestCloseOut_MergedPRClosesTheTaskWithoutAWorktree(t *testing.T) {
	f, rel, lookups := newMergedCloseOutFixture(t, func() (mergedDelivery, error) {
		return mergedDelivery{PR: 724, Base: "integration", Commit: mergedCommit}, nil
	})

	if _, _, stop, err := drainPhasesOnce(t, f.d); err != nil || stop {
		t.Fatalf("drainPhases: err=%v stop=%v", err, stop)
	}
	if *lookups != 2 {
		t.Errorf("merged lookups = %d, want one before the claim and one after", *lookups)
	}
	if len(f.preps) != 0 {
		t.Errorf("prepared a worktree %d time(s), want none: the branch is gone and the work merged", len(f.preps))
	}
	if f.h.invokeCalls != 0 {
		t.Errorf("spawned %d session(s), want none", f.h.invokeCalls)
	}
	want := completeCall{walkClaimTaskID, "run-" + walkClaimTaskID, plane.CloseOutDelivery{
		Commit: mergedCommit, PR: "#724", IntegrationBranch: "integration", MergeVerified: true,
	}}
	if len(rel.completes) != 1 || rel.completes[0] != want {
		t.Fatalf("completes = %+v, want %+v", rel.completes, want)
	}
	if got := handbacks(&f.rel.claimingReleaser, walkClaimTaskID); got != 0 {
		t.Errorf("handed the completed task back %d time(s), want none", got)
	}
	if len(f.rel.parks) != 0 {
		t.Errorf("parks = %+v, want none", f.rel.parks)
	}
	if n := f.d.startRefusals[walkClaimTaskID]; n != 0 {
		t.Errorf("refusal streak = %d, want 0", n)
	}
}

func TestCloseOut_NothingMergedKeepsTheRefusal(t *testing.T) {
	f, rel, lookups := newMergedCloseOutFixture(t, func() (mergedDelivery, error) {
		return mergedDelivery{}, fmt.Errorf("%w: 0 merged pull requests have head x", errNotMerged)
	})

	if _, _, stop, err := drainPhasesOnce(t, f.d); err != nil || stop {
		t.Fatalf("drainPhases: err=%v stop=%v", err, stop)
	}
	if *lookups != 1 {
		t.Errorf("merged lookups = %d, want the pre-claim one", *lookups)
	}
	if len(f.rel.claimCalls) != 0 {
		t.Errorf("claimed %d time(s), want the offer declined", len(f.rel.claimCalls))
	}
	if len(rel.completes) != 0 {
		t.Errorf("completes = %+v, want none: nothing merged", rel.completes)
	}
	if n := f.d.startRefusals[walkClaimTaskID]; n != 1 {
		t.Errorf("refusal streak = %d, want 1", n)
	}
}

// Without a pre-claim read (no resolvable checkout), the post-claim start makes the same call.
func TestCloseOut_AfterTheClaimNothingMergedRefusesThePrep(t *testing.T) {
	f, rel, lookups := newMergedCloseOutFixture(t, func() (mergedDelivery, error) {
		return mergedDelivery{}, errNotMerged
	})
	f.d.targets[0].Repos = nil

	if _, _, stop, err := drainPhasesOnce(t, f.d); err != nil || stop {
		t.Fatalf("drainPhases: err=%v stop=%v", err, stop)
	}
	if *lookups != 1 {
		t.Errorf("merged lookups = %d, want the post-claim one", *lookups)
	}
	if len(rel.completes) != 0 {
		t.Errorf("completes = %+v, want none", rel.completes)
	}
	if len(f.preps) != 1 {
		t.Errorf("prepared %d time(s), want the prep to run and refuse", len(f.preps))
	}
	if got := handbacks(&f.rel.claimingReleaser, walkClaimTaskID); got != 1 {
		t.Errorf("handed back %d time(s), want 1", got)
	}
}
