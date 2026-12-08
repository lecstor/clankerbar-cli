package config

import (
	"strings"
	"testing"
)

// CLA-1067: a session-claimed code hand-over must declare the task's delivery - the pushed head
// and the PR - inside the submit_for_review call itself. The runner-claimed path already records
// both from origin before the hand-over (internal/loop/pr_handover.go, CLA-1046); this text is the
// only route for a session-claimed phase. Without it a per-batch CI project with a trusted
// reporter sees no_delivery_commit (null) or ci_head_moved (a pre-fix SHA) and strands a clean task
// in in_review (sniptin SNI-139, SNI-142, SNI-120).
func TestSessionHandOverBriefsDeclareTheDelivery(t *testing.T) {
	// reviewTerminalStep rides the review phase, the fix phase and their handoff continuations;
	// verifyTerminalStep ends the verification round that opens the PR when no MUST remains.
	for name, text := range map[string]string{
		"review terminal step":    reviewTerminalStep,
		"review brief":            builtinPhasePrompts[ReviewPhaseName],
		"unverified review brief": unverifiedReviewBrief,
		"fix brief":               fixBrief,
		"review handoff":          HandoffContinuation(ReviewPhaseName),
		"fix handoff":             HandoffContinuation(FixPhaseName),
		"verify terminal step":    verifyTerminalStep,
		"verify brief":            verifyBrief,
	} {
		if !strings.Contains(text, handOverDeliveryShape) {
			t.Errorf("the %s does not prescribe %q, so its hand-over can leave delivery.commit/pr null:\n%s",
				name, handOverDeliveryShape, text)
		}
		if !strings.Contains(text, handOverDeliveryRule) {
			t.Errorf("the %s does not carry the delivery rule (the post-push SHA and why a stale one fails):\n%s",
				name, text)
		}
	}

	// The argument must ride the hand-over CALL, not float in the surrounding prose: a session
	// that copies only the call shape would otherwise omit the one write that records it.
	for name, text := range map[string]string{
		"review terminal step": reviewTerminalStep,
		"verify terminal step": verifyTerminalStep,
	} {
		spans, ok := submitForReviewCalls(text)
		if !ok {
			t.Fatalf("the %s has an unbalanced submit_for_review( call:\n%s", name, text)
		}
		if len(spans) != 1 {
			t.Fatalf("the %s carries %d submit_for_review call(s), want exactly 1", name, len(spans))
		}
		for _, span := range spans {
			if !strings.Contains(span, "delivery: { commit:") || !strings.Contains(span, `pr: "#<n>"`) {
				t.Errorf("the %s's submit_for_review call does not carry the delivery argument (%s):\n%s",
					name, span, text)
			}
		}
	}

	// The rule's load-bearing facts: a full 40-char SHA read after the push, the pushed tip it
	// must be (never the pre-fix SHA), and the two refusal names that tell a session the cost.
	for _, want := range []string{
		"full 40-char HEAD SHA",
		"`git rev-parse HEAD`",
		"after the last push",
		"pushed tip",
		"per-batch CI",
		"no_delivery_commit",
		"ci_head_moved",
		`"#123"`,
	} {
		if !strings.Contains(handOverDeliveryRule, want) {
			t.Errorf("handOverDeliveryRule does not say %q, so a session cannot fill the delivery in correctly:\n%s",
				want, handOverDeliveryRule)
		}
	}

	// Position, per the doneWhen: the delivery is declared AFTER the fixes are pushed and the PR
	// is opened/confirmed - not before, where the SHA it names would be stale by construction.
	for name, tc := range map[string]struct{ before, text string }{
		"review terminal step": {before: "Open a PR", text: reviewTerminalStep},
		"verify terminal step": {before: "confirm the branch is pushed", text: verifyTerminalStep},
	} {
		beforeIdx, deliveryIdx := strings.Index(tc.text, tc.before), strings.Index(tc.text, handOverDeliveryShape)
		if beforeIdx == -1 || deliveryIdx == -1 || deliveryIdx < beforeIdx {
			t.Errorf("the %s does not declare the delivery after %q (before %d, delivery %d):\n%s",
				name, tc.before, beforeIdx, deliveryIdx, tc.text)
		}
	}

	// The branchless endings have no commit and no PR to declare: sending a delivery there would
	// name a branch the task does not have. The fix-verify shape is branch-shaped but stops
	// holding the task - the verification round owns the hand-over - so it declares nothing either.
	for name, text := range map[string]string{
		"no-code review terminal step": noCodeReviewTerminalStep,
		"no-code verify terminal step": noCodeVerifyTerminalStep,
		"fix-verify brief":             fixVerifyBrief,
		"fix-verify handoff":           FixVerifyHandoffContinuation(),
		"no-code review brief":         noCodeReviewBrief,
		"no-code verify brief":         noCodeVerifyBrief,
		"no-code fix brief":            noCodeFixBrief,
		"no-code fix-verify brief":     noCodeFixVerifyBrief,
	} {
		if strings.Contains(text, "delivery: {") || strings.Contains(text, "no_delivery_commit") {
			t.Errorf("the %s prescribes a delivery, but its hand-over has no commit or PR to declare:\n%s",
				name, text)
		}
	}
}
