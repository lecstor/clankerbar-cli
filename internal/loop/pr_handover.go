package loop

// pr_handover.go — the runner owns the pull request a runner-claimed task is
// reviewed through (CLA-1035). A session used to open it and reclaim its tree
// in the gap before its done report; a session that died there left a PR the
// task never named and a worktree nobody removed. The runner now opens (or
// reuses) the PR, records the delivery (the pushed head and the PR), and only
// then hands the task over. The commit is load-bearing: the plane's
// auto-approve CI arm compares it with the trusted report's head (CLA-1046).

import (
	"context"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strings"
	"time"

	"github.com/lecstor/clankerbar-cli/internal/config"
	"github.com/lecstor/clankerbar-cli/internal/delivery"
	"github.com/lecstor/clankerbar-cli/internal/plane"
)

// prHandOverTimeout bounds the whole PR step - the open read, the create and its
// one retry - so a wedged gh cannot hold a finished phase open indefinitely.
const prHandOverTimeout = 2 * time.Minute

// handOverPR opens (or reuses) the PR for branch, records the delivery (the
// pushed head commit AND the PR), and reports whether the hand-over may proceed.
// It fails closed: a task whose pushed head cannot be read, or whose PR cannot
// be opened or linked, is not handed to in_review, because that is exactly the
// state this step exists to prevent. The caller keeps its claim live, so the
// ordinary handback preserves the pushed branch for takeover.
func (r *phaseRun) handOverPR(ctx context.Context, at *phaseAttempt, w plane.ReportWriter, st plane.TaskState, rep config.DoneReport, branch string) bool {
	if strings.TrimSpace(branch) == "" {
		r.noteReportProblem("the task names no branch to open a pull request from, so it was not handed over")
		return false
	}
	// The plane's auto-approve CI arm compares delivery.commit with the trusted
	// report's head, so this must be the pushed tip - never the session's report
	// and never a local branch that may hold commits origin does not have.
	commit, err := r.pushedHead(ctx, at, branch)
	if err != nil {
		r.noteReportProblem("the pushed head of %s could not be read (%v) — the task was not handed over, and its pushed branch is kept for takeover", branch, err)
		return false
	}
	number, err := r.ensurePR(ctx, at, st, rep, branch)
	if err != nil {
		r.noteReportProblem("opening the pull request for %s failed (%v) — the task was not handed over, and its pushed branch is kept for takeover", branch, err)
		return false
	}
	if number <= 0 {
		r.noteReportProblem("the pull request opener returned no usable number (%d) for %s — the task was not handed over, and its pushed branch is kept for takeover", number, branch)
		return false
	}
	pr := fmt.Sprintf("#%d", number)
	// The delivery lands BEFORE submit_for_review: a later refusal of the
	// hand-over must still leave the PR and the exact head it carries linked to
	// the task, so a retry reuses them and the plane's CI evidence can match.
	if err := w.RecordDelivery(ctx, at.res.Claim.TaskID, at.res.Claim.RunID, commit, pr); err != nil {
		r.noteReportWrite("recording the delivery ("+pr+" at "+shortSHA(commit)+")", err)
		return false
	}
	log.Printf("%siteration %d: the %s phase: PR %s is open for %s (base %s) at %s — the runner recorded it as the task's delivery",
		labelOf(r.t), r.drainNum, r.phaseLabel(), pr, branch, r.prBase, shortSHA(commit))
	return true
}

// pushedHead is the sha the branch's pull request carries on origin. It runs the
// delivery gate's own branch check, whose Tip is the remote head git resolved -
// the same verified origin tip a checkpoint hands the review phase. A check that
// cannot pass has no tip, and the hand-over refuses rather than record a commit
// the auto-approve CI arm would compare against and reject as moved.
func (r *phaseRun) pushedHead(ctx context.Context, at *phaseAttempt, branch string) (string, error) {
	if r.d.newVerifier == nil || strings.TrimSpace(at.inv.WorkDir) == "" {
		return "", errors.New("there is no working tree to read the pushed head from")
	}
	v := r.d.newVerifier(at.inv.WorkDir, r.d.cfg.AllowUncheckedPRFor(r.t.Name))
	hctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), deliveryCheckTimeout)
	defer cancel()
	out := v.Verify(hctx, delivery.Claim{Label: claimLabel(at.res.Claim), Branch: branch})
	for _, c := range out.Checks {
		if c.Kind != delivery.BranchPushed {
			continue
		}
		if c.Status == delivery.Pass && strings.TrimSpace(c.Tip) != "" {
			return strings.TrimSpace(c.Tip), nil
		}
		if detail := strings.TrimSpace(c.Detail); detail != "" {
			return "", errors.New(detail)
		}
		return "", fmt.Errorf("%s is not verified on the origin remote", branch)
	}
	return "", errors.New("the delivery check returned no branch-push result")
}

// worktreeReclaimTimeout bounds the local git commands that remove the tree.
const worktreeReclaimTimeout = 30 * time.Second

// reclaimHandedOverWorktree removes the task worktree the runner prepared, after
// the hand-over landed. It never fails the phase: the task is already in
// in_review with its PR open and linked, so a leftover tree is a warning. It
// outlives a cancellation for the same reason the handback does: a stop that
// lands here must not leave the tree behind.
func (r *phaseRun) reclaimHandedOverWorktree(ctx context.Context, branch string) {
	if strings.TrimSpace(r.opts.taskDir) == "" {
		return
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), worktreeReclaimTimeout)
	defer cancel()
	if err := reclaimTaskWorktree(rctx, r.opts.taskDir, branch); err != nil {
		log.Printf("%siteration %d: the %s phase: the task is handed over and its PR is linked, but the runner could not reclaim the task worktree %s (%v) — leaving it in place",
			labelOf(r.t), r.drainNum, r.phaseLabel(), r.opts.taskDir, err)
		return
	}
	log.Printf("%siteration %d: the %s phase: reclaimed the task worktree %s after the hand-over",
		labelOf(r.t), r.drainNum, r.phaseLabel(), r.opts.taskDir)
}

// ensurePR is the one call the two terminal reports share: the runner's PR
// opener, given the deterministic spec the task already carries.
func (r *phaseRun) ensurePR(ctx context.Context, at *phaseAttempt, st plane.TaskState, rep config.DoneReport, branch string) (int, error) {
	if strings.TrimSpace(at.inv.WorkDir) == "" {
		return 0, errors.New("there is no working tree to open the pull request from")
	}
	if r.d.newPROpener == nil {
		return 0, errors.New("this driver has no pull request opener configured")
	}
	if strings.TrimSpace(r.prBase) == "" {
		return 0, errors.New("the repository's PR base branch could not be resolved")
	}
	vctx, cancel := context.WithTimeout(ctx, prHandOverTimeout)
	defer cancel()
	return r.d.newPROpener(at.inv.WorkDir).EnsurePR(vctx, delivery.PRSpec{
		Repo:  at.inv.WorkDir,
		Slug:  r.taskRepoSlug(),
		Base:  r.prBase,
		Head:  branch,
		Title: r.prTitle(st, branch),
		Body:  r.prBody(st, rep, branch),
	})
}

// taskRepoSlug is the GitHub repository the task's work belongs to: the task's
// own repo identity, else the project's primary repo. Empty lets the opener
// resolve it from the worktree's origin, which is what the branch was pushed to.
func (r *phaseRun) taskRepoSlug() string {
	if r.opts.runner != nil {
		if slug := strings.TrimSpace(r.opts.runner.task.Repo); slug != "" {
			return slug
		}
	}
	return strings.TrimSpace(r.t.PrimaryRepo)
}

// prTitle is "<ref>: <task title>", so the PR is always matched back to its task
// (the promotion deck's mapping depends on the ref). With no ref, the title
// alone; with no title, the ref alone; with neither, the branch - gh refuses an
// empty title, and the branch still identifies the work.
func (r *phaseRun) prTitle(st plane.TaskState, branch string) string {
	title := ""
	if r.opts.runner != nil {
		title = strings.TrimSpace(r.opts.runner.task.Title)
	}
	ref := strings.TrimSpace(st.Ref)
	if ref == "" && r.opts.runner != nil {
		ref = strings.TrimSpace(r.opts.runner.task.Ref)
	}
	switch {
	case ref != "" && title != "":
		return ref + ": " + title
	case title != "":
		return title
	case ref != "":
		return ref
	}
	return branch
}

// prBody assembles the PR body deterministically from what the task already
// records: the task ref, the branch, the session's summary, its tests (or the
// stored outcome's newest **Tests** section when the report omitted them), and
// the round's verdict (the report's own, else the newest released record's -
// the fix report carries no verdict field).
func (r *phaseRun) prBody(st plane.TaskState, rep config.DoneReport, branch string) string {
	tests := strings.TrimSpace(rep.Tests)
	if tests == "" {
		tests = outcomeTests(st.Outcome)
	}
	verdict := strings.TrimSpace(rep.Verdict)
	if verdict == "" {
		verdict = newestReleasedVerdict(st.Reviews)
	}
	ref := strings.TrimSpace(st.Ref)
	if ref == "" && r.opts.runner != nil {
		ref = strings.TrimSpace(r.opts.runner.task.Ref)
	}
	var b strings.Builder
	if ref != "" {
		fmt.Fprintf(&b, "Task: %s\n", ref)
	}
	fmt.Fprintf(&b, "Branch: `%s`\n", branch)
	if summary := strings.TrimSpace(rep.Summary); summary != "" {
		fmt.Fprintf(&b, "\n## Summary\n\n%s\n", summary)
	}
	if tests != "" {
		fmt.Fprintf(&b, "\n## Tests\n\n%s\n", tests)
	}
	if verdict != "" {
		fmt.Fprintf(&b, "\n## Review\n\n%s\n", verdict)
	}
	return strings.TrimSpace(b.String()) + "\n"
}

// newestReleasedVerdict is the verdict on the newest record whose round the
// plane has released; records still sealed carry no findings and are skipped.
func newestReleasedVerdict(records []plane.ReviewRecordState) string {
	verdict, round := "", 0
	for _, rec := range records {
		if rec.State != "open" || strings.TrimSpace(rec.Verdict) == "" {
			continue
		}
		if rec.Round >= round {
			verdict, round = strings.TrimSpace(rec.Verdict), rec.Round
		}
	}
	return verdict
}

// outcomeTestsHeading matches the **Tests** heading config.RenderTestsSection
// writes, plus the markdown spellings the plane's guard accepts.
var outcomeTestsHeading = regexp.MustCompile(`(?im)^[ \t]*(?:\*\*[ \t]*tests\b[^*\n]*\*\*|__[ \t]*tests\b[^_\n]*__|#{1,6}[ \t]+tests\b)[ \t]*$`)

// outcomeSectionHeading matches a line that ends a Tests block: a markdown
// heading, a bold pseudo-heading, or the renderer's attribution line.
var outcomeSectionHeading = regexp.MustCompile(`(?m)^[ \t]*(?:#{1,6}[ \t]+\S|\*\*[^*\n]+\*\*[ \t]*$|(?:fixed|implemented) by: harness[ \t])`)

// outcomeTests lifts the body of an outcome's NEWEST **Tests** section, so a
// fix report that omitted its own tests still gives the PR the gates the run
// actually executed - and a multi-round outcome gives the newest round's. The
// section stops at the renderer's "fixed by:" attribution line, which follows
// every Tests block and is not a gate.
func outcomeTests(outcome string) string {
	matches := outcomeTestsHeading.FindAllStringIndex(outcome, -1)
	if len(matches) == 0 {
		return ""
	}
	loc := matches[len(matches)-1]
	rest := strings.TrimLeft(outcome[loc[1]:], "\n")
	var body []string
	for _, line := range strings.Split(rest, "\n") {
		if outcomeSectionHeading.MatchString(line) {
			break
		}
		body = append(body, line)
	}
	return strings.TrimSpace(strings.Join(body, "\n"))
}
