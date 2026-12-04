package config

import (
	"strconv"
	"strings"
	"testing"
)

// RunnerDoneReportFor is what a handoff successor of a runner-claimed phase is
// told, so each runner brief must map to exactly the report ITS phase gives and
// every other brief must map to nothing.
func TestRunnerDoneReportFor_NamesTheReportOfTheRunnerBrief(t *testing.T) {
	cases := []struct {
		name  string
		brief string
		// want is a field only that phase's report list carries.
		want string
	}{
		{name: "implement", brief: RunnerImplementBrief(), want: "park"},
		{name: "review-only", brief: RunnerReviewOnlyBrief(), want: "verdict"},
		{name: "fix (last)", brief: RunnerFixBrief(), want: "risk"},
		{name: "fix-verify", brief: RunnerFixVerifyBrief(), want: "findingUpdates"},
		{name: "verify", brief: RunnerVerifyBrief(), want: "verdict"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := RunnerDoneReportFor(tc.brief)
			if got == "" {
				t.Fatalf("RunnerDoneReportFor(%s) = \"\"; a successful handoff of that phase would not know the report format", tc.name)
			}
			if !strings.Contains(got, DoneMarker) {
				t.Errorf("the note for %s does not name the marker %q: %s", tc.name, DoneMarker, got)
			}
			if !strings.Contains(got, tc.want) {
				t.Errorf("the note for %s does not name the field %q its phase reports: %s", tc.name, tc.want, got)
			}
		})
	}
}

func TestRunnerDoneReportFor_IsEmptyForEveryOtherBrief(t *testing.T) {
	// The close-out is a runner brief too, but it reports nothing: its session
	// only closes the task. A note demanding a report there would ask for answers
	// the phase has no business giving.
	briefs := []struct{ name, brief string }{
		{"close-out", RunnerCloseOutBrief()},
		{"implement", BuiltinImplementBrief()},
		{"review-only", ReviewOnlyBrief()},
		{"fix", FixBrief()},
		{"fix-verify", FixVerifyBrief()},
		{"verify", VerifyBrief()},
		{"empty", ""},
		{"custom", "review it yourself and say what you found"},
		{"custom mentioning a report", "end with a done report of your own shape"},
	}
	for _, tc := range briefs {
		if got := RunnerDoneReportFor(tc.brief); got != "" {
			t.Errorf("RunnerDoneReportFor(%s) = %q, want \"\"", tc.name, got)
		}
	}
}

// doneReportFields returns the part of a report note between "Fields: " and the
// sentence that closes it, so a test pins what the report itself asks for rather
// than anything the surrounding prose happens to mention.
func doneReportFields(t *testing.T, note string) string {
	t.Helper()
	const open, closing = "Fields: ", ". The runner writes"
	i := strings.Index(note, open)
	if i < 0 {
		t.Fatalf("the note has no Fields list:\n%s", note)
	}
	rest := note[i+len(open):]
	j := strings.Index(rest, closing)
	if j < 0 {
		t.Fatalf("the note's Fields list has no closing sentence:\n%s", note)
	}
	return rest[:j]
}

// CLA-1058: the verify round's hand-over report is what the runner reads the risk
// declaration from, and a handoff successor is given only this paragraph - so risk
// must sit in the Fields list, not only the brief's prose above it. Reports
// generated from a list without it omitted risk and blocked per-batch approval.
func TestRunnerDoneReportFor_VerifyFieldsRequireRisk(t *testing.T) {
	fields := doneReportFields(t, RunnerDoneReportFor(RunnerVerifyBrief()))
	if !strings.Contains(fields, runnerRiskField) {
		t.Errorf("the verify Fields list does not carry the risk field, so a hand-over report can omit risk:\n%s", fields)
	}
	for _, want := range []string{
		"required when no MUST remains open",
		"hands the task to in_review",
	} {
		if !strings.Contains(fields, want) {
			t.Errorf("the verify Fields list does not say risk is %q:\n%s", want, fields)
		}
	}
}

// The fix phases differ by exactly one field: only the LAST fix hands the task
// over, so only it must be asked for a risk declaration.
func TestRunnerDoneReportFor_FixLastAsksForRiskAndFixVerifyDoesNot(t *testing.T) {
	last := RunnerDoneReportFor(RunnerFixBrief())
	verify := RunnerDoneReportFor(RunnerFixVerifyBrief())
	if !strings.Contains(last, "risk") {
		t.Errorf("the last fix's report note does not ask for the risk declaration the hand-over needs: %s", last)
	}
	if strings.Contains(verify, "risk") {
		t.Errorf("the fix-verify note asks for a risk declaration its phase never uses: %s", verify)
	}
	if !strings.Contains(verify, "findingUpdates") {
		t.Errorf("the fix-verify note does not name findingUpdates: %s", verify)
	}
}

// The plane refuses an over-bound record whole, so the brief has to state the
// limits: they come from the same constants ValidateReview enforces.
func TestRunnerDoneReportStatesTheFindingBounds(t *testing.T) {
	for _, want := range []string{
		"summary at most " + strconv.Itoa(boundFindingSummary),
		"requiredFix at most " + strconv.Itoa(boundFindingRequiredFix),
		"evidence at most " + strconv.Itoa(boundFindingEvidence),
		"evidenceKind " + strconv.Itoa(boundFindingEvidenceKind),
		"file " + strconv.Itoa(boundFindingFile),
		"kind " + strconv.Itoa(boundFindingKind),
	} {
		if !strings.Contains(runnerDoneFindingShape, want) {
			t.Errorf("the finding shape does not state %q, so a session can only guess the plane's limit: %s",
				want, runnerDoneFindingShape)
		}
	}
	if want := "at most " + strconv.Itoa(boundFindingRefutedReason) + " characters"; !strings.Contains(runnerFindingUpdatesField, want) {
		t.Errorf("the findingUpdates field does not state %q: %s", want, runnerFindingUpdatesField)
	}
	// The filed follow-up's ref is bounded too, so a session does not learn the
	// limit by having the plane refuse its report whole.
	if want := "filedTaskRef: <the follow-up's ref alone, at most " + strconv.Itoa(boundFindingFiledTaskRef) + " characters>"; !strings.Contains(runnerFindingUpdatesField, want) {
		t.Errorf("the findingUpdates field does not state %q: %s", want, runnerFindingUpdatesField)
	}
}
