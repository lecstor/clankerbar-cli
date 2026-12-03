package supervisor

// The already-merged close-out's tests (CLA-1063).
//
// A close-out session can die between merging its PR and completing the task. The
// task then sits approved with no OPEN PR, so the open-PR path finds nothing and
// the agent close-out has nothing to merge: no deterministic path ever closes it.
// These tests drive the merged read against the same real git fixture and fake
// plane the open-PR tests use, with the PR landed on the remote exactly as a
// close-out session's merge would land it.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lecstor/clankerbar-cli/internal/config"
	"github.com/lecstor/clankerbar-cli/internal/delivery"
)

// mergedPR is one entry the fake gh's merged list answers with.
type mergedPR struct {
	number      int
	base        string
	mergeCommit string
}

// writeMergedPRList rewrites what `gh pr list --state merged` answers: one entry
// per merged pull request the test declares, all on the fixture's task branch.
func (f *closeOutFixture) writeMergedPRList(entries ...mergedPR) {
	f.t.Helper()
	parts := make([]string, 0, len(entries))
	for _, e := range entries {
		parts = append(parts, fmt.Sprintf(
			`{"number":%d,"url":"https://github.com/%s/pull/%d","baseRefName":%q,"headRefName":%q,"headRefOid":%q,"mergeCommit":{"oid":%q}}`,
			e.number, closeOutTestRepo, e.number, e.base, closeOutTestHead, f.headOID, e.mergeCommit))
	}
	body := "[" + strings.Join(parts, ",") + "]"
	if err := os.WriteFile(filepath.Join(f.ghDir, "prlist-merged.json"), []byte(body), 0o600); err != nil {
		f.t.Fatalf("write merged list: %v", err)
	}
}

// failMergedPRList makes `gh pr list --state merged` fail, so a test can drive
// the stand-down for a merged read the close-out could not ask.
func (f *closeOutFixture) failMergedPRList() {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.ghDir, "merged-list-fail"), nil, 0o600); err != nil {
		f.t.Fatalf("write merged list failure: %v", err)
	}
}

// mergeTaskBranchIntoBase lands the fixture's task branch on the remote base the
// way a close-out session's merge would, and returns the merge commit. The
// fleet's clone is deliberately left stale: the close-out must read the remote.
func (f *closeOutFixture) mergeTaskBranchIntoBase(t *testing.T) string {
	t.Helper()
	mustGit(t, f.seed, "fetch", "-q", "origin")
	mustGit(t, f.seed, "checkout", "-q", f.base)
	mustGit(t, f.seed, "merge", "-q", "--no-ff", closeOutTestHead, "-m", fmt.Sprintf("Merge pull request #%d", closeOutTestPR))
	mustGit(t, f.seed, "push", "-q", "origin", f.base)
	return strings.TrimSpace(mustGit(t, f.seed, "rev-parse", "HEAD"))
}

func TestCloseOutClosesATaskWhosePRWasAlreadyMerged(t *testing.T) {
	f := newCloseOutFixture(t, false)
	f.servePlane(t, "clanker")
	f.writePRList() // no OPEN PR: the close-out that merged it was killed
	mergeSHA := f.mergeTaskBranchIntoBase(t)
	f.writeMergedPRList(mergedPR{number: closeOutTestPR, base: closeOutTestBase, mergeCommit: mergeSHA})
	d := f.supervisor(0)

	lines := f.run(d)

	claims := f.callsFor("claim_task")
	if len(claims) != 1 {
		t.Fatalf("claim_task calls = %d, want 1 (the merged PR's task must be claimed through the close-out door): %v", len(claims), f.plane.planeCalls())
	}
	if got := claims[0].args["taskId"]; got != closeOutTestTask {
		t.Errorf("claim_task taskId = %v, want %q", got, closeOutTestTask)
	}
	if got := f.mergeArgs(); got != "" {
		t.Errorf("an already-merged PR was merged again: %q", got)
	}

	closed := f.callsFor("complete_task")
	if len(closed) != 1 {
		t.Fatalf("complete_task calls = %d, want 1: %v", len(closed), f.plane.planeCalls())
	}
	if got := closed[0].args["runId"]; got != closeOutTestRunCredential {
		t.Errorf("close runId = %v, want the claim's run credential (%s)", got, closeOutTestRunCredential)
	}
	decl, ok := closed[0].args["delivery"].(map[string]any)
	if !ok {
		t.Fatalf("done call carries no delivery block: %v", closed[0].args)
	}
	if got := decl["commit"]; got != mergeSHA {
		t.Errorf("delivery.commit = %v, want the PR's merge commit (%s)", got, mergeSHA)
	}
	if got := decl["pr"]; got != fmt.Sprintf("#%d", closeOutTestPR) {
		t.Errorf("delivery.pr = %v, want #%d", got, closeOutTestPR)
	}
	if got := decl["integrationBranch"]; got != closeOutTestBase {
		t.Errorf("delivery.integrationBranch = %v, want %q", got, closeOutTestBase)
	}
	if got := decl["mergeVerified"]; got != true {
		t.Errorf("delivery.mergeVerified = %v, want true (the driver ran the ancestor check)", got)
	}

	if want := fmt.Sprintf("PR #%d was already merged as %s", closeOutTestPR, mergeSHA[:8]); !strings.Contains(lines, want) {
		t.Errorf("the close line does not say %q:\n%s", want, lines)
	}
	if !strings.Contains(lines, "task closed done") {
		t.Errorf("the close-out did not report the close:\n%s", lines)
	}
}

// An already-merged close must still be able to serve the plane's one
// evidence_required retry: the check it cites is the merge ancestry it proved,
// the only check this path verified, so the task does not wait on a takeover.
func TestCloseOutAlreadyMergedAnswersAnEvidenceRefusalWithTheMergeCheck(t *testing.T) {
	const stored = "the close-out session merged the PR and was killed before it could complete the task."
	f := evidenceFixture(t, stored)
	f.writePRList()
	mergeSHA := f.mergeTaskBranchIntoBase(t)
	f.writeMergedPRList(mergedPR{number: closeOutTestPR, base: closeOutTestBase, mergeCommit: mergeSHA})
	d := f.supervisor(0)

	lines := f.run(d)

	closed := f.callsFor("complete_task")
	if len(closed) != 2 {
		t.Fatalf("complete_task calls = %d, want 2 (the refused close, then the evidence retry): %v", len(closed), f.plane.planeCalls())
	}
	retry := closed[1].args
	outcome, _ := retry["outcome"].(string)
	if !config.HasTestsSection(outcome) {
		t.Errorf("the asserted outcome would still be refused for missing evidence:\n%s", outcome)
	}
	if !strings.HasPrefix(outcome, stored) {
		t.Errorf("the asserted outcome does not keep the stored text as read:\n%q", outcome)
	}
	want := fmt.Sprintf("- %s (PR #%d, head %s): %s", delivery.CommitMerged, closeOutTestPR, f.headOID, delivery.Pass)
	if !strings.Contains(outcome, want) {
		t.Errorf("the **Tests** section does not cite the merge check %q:\n%s", want, outcome)
	}
	attestation, ok := retry["ciAttestation"].(map[string]any)
	if !ok {
		t.Fatalf("the retry carries no ciAttestation: %v", retry)
	}
	if attestation["check"] != string(delivery.CommitMerged) || attestation["conclusion"] != string(delivery.Pass) {
		t.Errorf("ciAttestation = %+v, want the merge check this close-out verified", attestation)
	}
	for _, want := range []string{"evidence_required", "task closed done"} {
		if !strings.Contains(lines, want) {
			t.Errorf("the close-out line does not say %q:\n%s", want, lines)
		}
	}
}

func TestCloseOutStandsDownOnAnAlreadyMergedPRItCannotProve(t *testing.T) {
	cases := []struct {
		name        string
		remoteBase  string // "" = the fixture's staging default; else origin's default branch
		setup       func(t *testing.T, f *closeOutFixture)
		refuseClaim bool
		wantClaims  int
		wants       []string
	}{
		{
			name: "no merged PR",
			setup: func(t *testing.T, f *closeOutFixture) {
				f.writePRList()
				f.writeMergedPRList()
			},
			wants: []string{"no merged one"},
		},
		{
			name: "the merged read fails",
			setup: func(t *testing.T, f *closeOutFixture) {
				f.writePRList()
				f.failMergedPRList()
			},
			wants: []string{"could not be asked about a merged pull request"},
		},
		{
			name: "two merged PRs",
			setup: func(t *testing.T, f *closeOutFixture) {
				f.writePRList()
				f.writeMergedPRList(
					mergedPR{number: closeOutTestPR, base: closeOutTestBase, mergeCommit: f.headOID},
					mergedPR{number: closeOutTestPR + 1, base: closeOutTestBase, mergeCommit: f.headOID},
				)
			},
			wants: []string{"refusing to guess", fmt.Sprintf("#%d", closeOutTestPR+1)},
		},
		{
			// The resolved base itself is a promotion branch: origin defaults to
			// main and has no staging, so the guard on the RESOLVED base fires
			// before the PR's own base is compared. The case below exercises the
			// different PR-base guard.
			name:       "the resolved base is a promotion branch",
			remoteBase: "main",
			setup: func(t *testing.T, f *closeOutFixture) {
				f.writePRList()
				f.writeMergedPRList(mergedPR{number: closeOutTestPR, base: "main", mergeCommit: f.headOID})
			},
			wants: []string{"integrates into main, which is a release branch"},
		},
		{
			name: "merged onto a promotion branch",
			setup: func(t *testing.T, f *closeOutFixture) {
				f.writePRList()
				f.writeMergedPRList(mergedPR{number: closeOutTestPR, base: "main", mergeCommit: f.headOID})
			},
			wants: []string{"release-targeted"},
		},
		{
			name: "the merged PR has no base branch",
			setup: func(t *testing.T, f *closeOutFixture) {
				f.writePRList()
				f.writeMergedPRList(mergedPR{number: closeOutTestPR, base: "", mergeCommit: f.headOID})
			},
			wants: []string{"read without a base branch"},
		},
		{
			name: "merged into another branch",
			setup: func(t *testing.T, f *closeOutFixture) {
				f.writePRList()
				f.writeMergedPRList(mergedPR{number: closeOutTestPR, base: "release-2", mergeCommit: f.headOID})
			},
			wants: []string{`not this project's merge target "staging"`},
		},
		{
			name: "the merge commit is not on the base",
			setup: func(t *testing.T, f *closeOutFixture) {
				f.writePRList()
				// The branch tip is a real commit, but it was never merged into base.
				f.writeMergedPRList(mergedPR{number: closeOutTestPR, base: closeOutTestBase, mergeCommit: f.headOID})
			},
			wants: []string{"not proven to be an ancestor"},
		},
		{
			name: "the claim is refused",
			setup: func(t *testing.T, f *closeOutFixture) {
				f.writePRList()
				mergeSHA := f.mergeTaskBranchIntoBase(t)
				f.writeMergedPRList(mergedPR{number: closeOutTestPR, base: closeOutTestBase, mergeCommit: mergeSHA})
			},
			refuseClaim: true,
			wantClaims:  1,
			wants:       []string{"claim was refused"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newCloseOutFixture(t, false)
			if tc.remoteBase != "" {
				f = newCloseOutFixtureOn(t, false, tc.remoteBase)
			}
			f.servePlane(t, "clanker")
			tc.setup(t, f)
			if tc.refuseClaim {
				f.plane.refuseWhen = func(tool string, _ map[string]any) string {
					if tool == "claim_task" {
						return "claim_lost: the task changed hands after this call started"
					}
					return ""
				}
			}
			// A failing ancestor check retries for the verifier's poll window; a
			// small one keeps the stand-down test off the production 30 seconds.
			d := f.supervisor(150 * time.Millisecond)

			lines := f.run(d)

			if got := len(f.callsFor("claim_task")); got != tc.wantClaims {
				t.Errorf("claim_task calls = %d, want %d: %v", got, tc.wantClaims, f.plane.planeCalls())
			}
			if got := f.callsFor("complete_task"); len(got) != 0 {
				t.Errorf("complete_task calls = %d, want 0 (a stand-down must not close): %v", len(got), got)
			}
			if got := f.releases(); got != 0 {
				t.Errorf("release_task calls = %d, want 0: %v", got, f.plane.planeCalls())
			}
			for _, want := range tc.wants {
				if !strings.Contains(lines, want) {
					t.Errorf("the stand-down does not say %q:\n%s", want, lines)
				}
			}
		})
	}
}
