package supervisor

// Finishing an approved task whose PR was ALREADY merged.
//
// A close-out session killed between its merge and its complete_task leaves the
// task approved with no OPEN PR, so nothing else can close it: a merged PR never
// returns to OPEN. This path reuses the open-PR path's own base resolution, ancestor
// check and completion, so the two cannot disagree about what "merged into the
// integration branch" means; anything else it finds stands down and says which.

import (
	"context"
	"strings"

	"github.com/lecstor/clankerbar-cli/internal/config"
	"github.com/lecstor/clankerbar-cli/internal/delivery"
	"github.com/lecstor/clankerbar-cli/internal/plane"
)

// closeOutAlreadyMerged finishes one approved task whose PR was merged before a
// close-out could complete it. It runs only after OpenPRs found nothing: a task
// that still has an OPEN PR belongs to the merge path, not here.
func (d *Supervisor) closeOutAlreadyMerged(ctx context.Context, cfg *config.Config, slug string, client plane.CloseOutAPI, verifier *delivery.Verifier, dir string, bases *closeOutBases, task plane.CloseOutTask, label, key string) {
	merged, err := verifier.MergedPRs(ctx, dir, task.Repo, task.Branch)
	if err != nil {
		d.closeOutSay(key, "close-out: %s could not be asked about a merged pull request (%v) - leaving it to the agent close-out", label, err)
		return
	}
	switch len(merged) {
	case 0:
		d.closeOutSay(key, "close-out: %s has no OPEN pull request whose head is %s, and no merged one to finish the close from - leaving it to the agent close-out", label, task.Branch)
		return
	case 1:
	default:
		d.closeOutSay(key, "close-out: %s has %d merged pull requests whose head is %s (%s) - refusing to guess which one carries the delivery", label, len(merged), task.Branch, mergedPRBases(merged))
		return
	}
	pr := merged[0]

	base := d.resolveCloseOutBase(ctx, dir, cfg, slug, task.Repo, bases)
	if isPromotionBranch(base) {
		d.closeOutSay(key, "close-out: %s integrates into %s, which is a release branch - promotion is the operator's, so an approved task here is not closed from a merged PR", label, base)
		return
	}
	switch {
	case strings.TrimSpace(pr.Base) == "":
		d.closeOutSay(key, "close-out: %s PR #%d was merged but was read without a base branch, so its merge target is not proven to be %q - leaving it to the agent close-out", label, pr.Number, base)
		return
	case pr.Base != base && isPromotionBranch(pr.Base):
		d.closeOutSay(key, "close-out: %s PR #%d targets %q, a promotion branch, not this project's merge target %q - a release-targeted PR is the operator's promotion; leaving it", label, pr.Number, pr.Base, base)
		return
	case pr.Base != base:
		d.closeOutSay(key, "close-out: %s PR #%d targets %q, not this project's merge target %q - refusing to close a delivery merged into another branch; leaving it", label, pr.Number, pr.Base, base)
		return
	}

	// Read-only checks run BEFORE the claim: a claim this path cannot finish has
	// no safe release, because the PR is merged and returning the task to approved
	// leaves neither path anything to find. Prove the delivery first.
	// The ancestor test is the same one the delivery gate records as mergeVerified,
	// run on the commit GitHub made.
	check := d.verifyMerge(ctx, verifier, dir, base, pr.MergeCommit)
	if check.Status != delivery.Pass {
		d.closeOutSay(key, "close-out: %s PR #%d was merged as %s, but that merge is not proven to be an ancestor of %q on origin (%s) - leaving it to the agent close-out", label, pr.Number, shortSHA(pr.MergeCommit), base, check.Detail)
		return
	}

	claim, err := client.ClaimCloseOut(ctx, task.ID)
	if err != nil {
		d.closeOutSay(key, "close-out: %s PR #%d was already merged as %s into %s, but the claim was refused (%v) - leaving it to whoever holds it", label, pr.Number, shortSHA(pr.MergeCommit), base, err)
		return
	}
	// The verified merge check rides along in the state: an evidence_required
	// refusal from the plane then gets this close-out's one evidence-bearing retry
	// (closeOutGatedCheckFor), citing the check it proved rather than waiting on a
	// takeover. Without it that retry is skipped and the task sits held.
	state := delivery.PRState{PRRef: pr.PRRef, Check: check}
	d.settleMergedCloseOut(client, label, key, task.ID, claim.RunID, state, base, pr.MergeCommit, check, true)
}

// mergedPRBases renders the merged PRs one branch has, with the base each one
// targeted, for the "refusing to guess" line - the shape the open-PR path keeps
// for the same reason.
func mergedPRBases(prs []delivery.MergedPR) string {
	refs := make([]delivery.PRRef, 0, len(prs))
	for _, pr := range prs {
		refs = append(refs, pr.PRRef)
	}
	return prBases(refs)
}
