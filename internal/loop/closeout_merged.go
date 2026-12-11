package loop

// A close-out claim whose PR has already merged. GitHub deletes the head branch on merge, so a
// close-out session that merged and died before complete_task leaves an approved task whose branch
// is gone from origin: the worktree prep can never succeed again. The merged PR is the delivery, so
// the runner closes the task from it instead of refusing, and refuses only when nothing merged.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"

	"github.com/lecstor/clankerbar-cli/internal/delivery"
	"github.com/lecstor/clankerbar-cli/internal/harness"
	"github.com/lecstor/clankerbar-cli/internal/plane"
)

// mergedDelivery is the merged PR that carried a task's branch, and the commit it landed as.
type mergedDelivery struct {
	PR     int
	Base   string
	Commit string
}

// closeOutCompleter is the plane call that records a delivery and closes the task done in the
// claim's run.
type closeOutCompleter interface {
	CompleteCloseOut(ctx context.Context, taskID, runID string, d plane.CloseOutDelivery) error
}

// errNotMerged means the lookup ran and found no merged delivery it can prove; any other error means
// it could not ask.
var errNotMerged = errors.New("no merged pull request delivers the branch")

// findMergedDelivery is the production lookup: exactly one merged PR whose head is branch, merged
// into base, whose merge commit is an ancestor of origin/<base> in checkout. checkout must already
// be fetched. A PR merged into another branch is not this task's delivery.
func findMergedDelivery(ctx context.Context, checkout, slug, branch, base string) (mergedDelivery, error) {
	if strings.TrimSpace(base) == "" {
		return mergedDelivery{}, errors.New("no PR base was resolved to prove the merge against")
	}
	if err := validateGitBranchRef(base); err != nil {
		return mergedDelivery{}, err
	}
	prs, err := delivery.New(checkout, "").MergedPRs(ctx, checkout, slug, branch)
	if err != nil {
		return mergedDelivery{}, err
	}
	if len(prs) != 1 {
		return mergedDelivery{}, fmt.Errorf("%w: %d merged pull requests have head %s", errNotMerged, len(prs), branch)
	}
	pr := prs[0]
	if pr.Base != base {
		return mergedDelivery{}, fmt.Errorf("%w: PR #%d merged into %q, not the PR base %q", errNotMerged, pr.Number, pr.Base, base)
	}
	if pr.MergeCommit == "" {
		return mergedDelivery{}, fmt.Errorf("%w: PR #%d was read with no merge commit", errNotMerged, pr.Number)
	}
	if err := validateGitBranchRef(pr.MergeCommit); err != nil {
		return mergedDelivery{}, err
	}
	if _, err := taskWorktreeGit(ctx, checkout, "merge-base", "--is-ancestor", "--", pr.MergeCommit, "refs/remotes/origin/"+base); err != nil {
		if negativeFact(err) {
			return mergedDelivery{}, fmt.Errorf("%w: PR #%d's merge commit %s is not on origin/%s", errNotMerged, pr.Number, pr.MergeCommit, base)
		}
		return mergedDelivery{}, err
	}
	return mergedDelivery{PR: pr.Number, Base: base, Commit: pr.MergeCommit}, nil
}

func (d *Driver) mergedDeliveryFn() func(ctx context.Context, checkout, slug, branch, base string) (mergedDelivery, error) {
	if d.mergedDelivery != nil {
		return d.mergedDelivery
	}
	return findMergedDelivery
}

// taskSlug is the GitHub repository a task's PR lives in: its own repo identity, else the target's
// primary repo.
func taskSlug(t Target, repo string) string {
	if slug := strings.TrimSpace(repo); slug != "" {
		return slug
	}
	return strings.TrimSpace(t.PrimaryRepo)
}

// mergedCloseOutOffer reports whether an offered close-out whose branch is gone from origin was
// already delivered by a merged PR, so the pre-claim check takes the claim instead of refusing it.
func (s *drainSeq) mergedCloseOutOffer(ctx context.Context, b *plane.TaskBrief, checkout string) bool {
	base := s.d.prBaseFor(ctx, s.t, checkout, b.Repo)
	md, err := s.d.mergedDeliveryFn()(ctx, checkout, taskSlug(s.t, b.Repo), b.Branch, base)
	if err != nil {
		log.Printf("%siteration %d: %s: the branch %s is not on origin and no merged delivery was proven (%v)",
			labelOf(s.t), s.drainNum, claimLabel(harness.Claim{TaskID: b.ID, Ref: b.Ref}), b.Branch, err)
		return false
	}
	log.Printf("%siteration %d: %s: the branch %s is gone from origin, but PR #%d merged it into %s as %s — claiming to finish the close-out",
		labelOf(s.t), s.drainNum, claimLabel(harness.Claim{TaskID: b.ID, Ref: b.Ref}), b.Branch, md.PR, md.Base, shortSHA(md.Commit))
	return true
}

// closeMergedCloseOut finishes a claimed close-out whose branch is gone from origin, when a merged
// PR delivered it. It reports whether it handled the claim: true means the drain must not prepare a
// worktree, with s.carried cleared when the task was closed. false leaves the start to the prep,
// which refuses the missing branch as before.
func (s *drainSeq) closeMergedCloseOut(ctx context.Context, checkout, repo, prBase string, claim harness.Claim, branch string) bool {
	md, err := s.d.mergedDeliveryFn()(ctx, checkout, taskSlug(s.t, repo), branch, prBase)
	if err != nil {
		log.Printf("%siteration %d: %s: the branch %s is not on origin and no merged delivery was proven (%v)",
			labelOf(s.t), s.drainNum, claimLabel(claim), branch, err)
		return false
	}
	c, ok := s.t.Releaser.(closeOutCompleter)
	if !ok {
		s.startRefused(ctx, claim, fmt.Errorf("PR #%d merged the branch %s into %s as %s, but this plane client cannot complete a task",
			md.PR, branch, md.Base, md.Commit))
		return true
	}
	decl := plane.CloseOutDelivery{
		Commit: md.Commit, PR: fmt.Sprintf("#%d", md.PR), IntegrationBranch: md.Base, MergeVerified: true,
	}
	if err := c.CompleteCloseOut(ctx, claim.TaskID, claim.RunID, decl); err != nil {
		// Counted as a refusal, so a close the plane keeps refusing reaches the operator with the
		// merge named instead of looping.
		s.startRefused(ctx, claim, fmt.Errorf("PR #%d merged the branch %s into %s as %s, but completing the task failed: %v",
			md.PR, branch, md.Base, md.Commit, err))
		return true
	}
	log.Printf("%siteration %d: %s: PR #%d had already merged %s into %s as %s — closed the task done from that merge",
		labelOf(s.t), s.drainNum, claimLabel(claim), md.PR, branch, md.Base, shortSHA(md.Commit))
	s.carried = nil
	s.d.clearStartRefusal(claim.TaskID)
	return true
}
