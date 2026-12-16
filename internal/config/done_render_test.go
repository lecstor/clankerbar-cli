package config

import (
	"strings"
	"testing"
)

const renderTip = "0123456789abcdef0123456789abcdef01234567"

func renderAttribution() Attribution {
	return Attribution{Harness: "opencode", Model: "model-x", PrevHarness: "claude", PrevModel: "prev-model"}
}

func TestRenderReviewBlock(t *testing.T) {
	t.Run("every severity, with and without a location", func(t *testing.T) {
		rep := DoneReport{
			Verdict:     "findings",
			ReviewedTip: renderTip,
			Findings: []DoneFinding{
				{
					Severity:     "must",
					EvidenceKind: "gate",
					Evidence:     "go test ./... fails",
					File:         "internal/a.go",
					Line:         12,
					Summary:      "the guard is not covered",
					RequiredFix:  "cover it",
				},
				{
					Severity: "should",
					File:     "internal/b.go",
					Summary:  "the name misleads",
				},
				{Severity: "nit", Summary: "a typo in the doc comment"},
			},
		}
		want := `## Review
- reviewed tip: ` + renderTip + `
- implemented by: harness claude, model prev-model
- reviewed by: harness opencode, model model-x
- verdict: findings

### Findings
- R1 [must] (gate): go test ./... fails internal/a.go:12 - the guard is not covered. Required fix: cover it.
- R2 [should] internal/b.go - the name misleads.
- R3 [nit] - a typo in the doc comment.`
		if got := RenderReviewBlock(renderAttribution(), rep); got != want {
			t.Errorf("RenderReviewBlock() =\n%s\nwant\n%s", got, want)
		}
	})

	t.Run("a pass carries - none, the omitted count and notes", func(t *testing.T) {
		rep := DoneReport{
			Verdict:     "pass",
			ReviewedTip: renderTip,
			Omitted:     2,
			Notes:       "I also read the docs.",
		}
		// An empty harness/model renders the driver's own fallbacks, not a bare
		// word: a brief that says "model " followed by nothing reads as a
		// truncated write.
		want := `## Review
- reviewed tip: ` + renderTip + `
- implemented by: harness unknown harness, model harness default
- reviewed by: harness opencode, model harness default
- verdict: pass

### Findings
- none
(2 further finding(s) were left out of the durable record's 20-finding cap.)

### Notes
I also read the docs.`
		if got := RenderReviewBlock(Attribution{Harness: "opencode"}, rep); got != want {
			t.Errorf("RenderReviewBlock() =\n%s\nwant\n%s", got, want)
		}
	})

	t.Run("a MUST with no evidence", func(t *testing.T) {
		// No `(<kind>):` prefix at all: that is what the driver's digest reads
		// as a downgraded finding.
		rep := DoneReport{
			Verdict:     "findings",
			ReviewedTip: renderTip,
			Findings:    []DoneFinding{{Severity: "must", Summary: "unproven"}},
		}
		want := `## Review
- reviewed tip: ` + renderTip + `
- implemented by: harness claude, model prev-model
- reviewed by: harness opencode, model model-x
- verdict: findings

### Findings
- R1 [must] - unproven.`
		if got := RenderReviewBlock(renderAttribution(), rep); got != want {
			t.Errorf("RenderReviewBlock() =\n%s\nwant\n%s", got, want)
		}
	})
}

func TestRenderFixesSection(t *testing.T) {
	t.Run("every disposition", func(t *testing.T) {
		rep := DoneReport{
			Summary: "Fixed the guard.",
			Notes:   "See the PR.",
			Tests:   "- go test ./...: pass",
			FindingUpdates: []DoneFindingUpdate{
				{FindingID: "1.review-1.1", Status: "fixed", FixCommit: "abcdef1"},
				{FindingID: "1.review-1.2", Status: "refuted", RefutedReason: "the path is unreachable"},
				{FindingID: "1.review-1.3", Status: "filed", FiledTaskRef: "CLA-900"},
				{FindingID: "1.review-1.4", Status: "open"},
			},
		}
		want := `### Fixes
- 1.review-1.1: fixed in abcdef1
- 1.review-1.2: refuted - the path is unreachable
- 1.review-1.3: filed as CLA-900
- 1.review-1.4: not fixed

Fixed the guard.

See the PR.

**Tests**
- go test ./...: pass

fixed by: harness opencode, model model-x`
		att := Attribution{Harness: "opencode", Model: "model-x"}
		if got := RenderFixesSection(att, rep); got != want {
			t.Errorf("RenderFixesSection() =\n%s\nwant\n%s", got, want)
		}
	})

	t.Run("no findings to fix and no tests reported", func(t *testing.T) {
		// The **Tests** section is present even when the session reported
		// nothing: the plane refuses an in_review move without it.
		want := `### Fixes
- no findings to fix

**Tests** — not reported by the session.

fixed by: harness unknown harness, model harness default`
		if got := RenderFixesSection(Attribution{}, DoneReport{}); got != want {
			t.Errorf("RenderFixesSection() =\n%s\nwant\n%s", got, want)
		}
	})
}

func TestRenderDeliverySection(t *testing.T) {
	t.Run("summary and tests", func(t *testing.T) {
		rep := DoneReport{Summary: "Covered the parser.", Tests: "- go build ./...: pass"}
		want := `## Delivery

Covered the parser.

**Tests**
- go build ./...: pass

implemented by: harness opencode, model model-x`
		att := Attribution{Harness: "opencode", Model: "model-x"}
		if got := RenderDeliverySection(att, rep); got != want {
			t.Errorf("RenderDeliverySection() =\n%s\nwant\n%s", got, want)
		}
	})

	t.Run("nothing reported", func(t *testing.T) {
		want := `## Delivery

**Tests** — not reported by the session.

implemented by: harness unknown harness, model harness default`
		if got := RenderDeliverySection(Attribution{}, DoneReport{}); got != want {
			t.Errorf("RenderDeliverySection() =\n%s\nwant\n%s", got, want)
		}
	})
}

func TestAppendOutcome(t *testing.T) {
	const section = "## Review\n- verdict: pass"
	cases := []struct {
		name     string
		existing string
		section  string
		want     string
	}{
		{name: "empty", existing: "", section: section, want: section},
		{name: "whitespace only", existing: " \n\t\n", section: section, want: section},
		{name: "appends below the existing record", existing: "Delivery record.", section: section, want: "Delivery record.\n\n" + section},
		{name: "trailing blanks are not doubled", existing: "Delivery record.\n\n\n", section: section, want: "Delivery record.\n\n" + section},
		{
			name:     "a retry leaves an outcome that already carries the section alone",
			existing: "Delivery record.\n\n" + section,
			section:  section,
			want:     "Delivery record.\n\n" + section,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := AppendOutcome(tc.existing, tc.section); got != tc.want {
				t.Errorf("AppendOutcome(%q, ...) = %q, want %q", tc.existing, got, tc.want)
			}
		})
	}

	// Appending twice is the same as appending once: a retried write must not
	// stack the block.
	once := AppendOutcome("Delivery record.", section)
	twice := AppendOutcome(once, section)
	if twice != once {
		t.Errorf("a second append changed the outcome:\n%s\nwant\n%s", twice, once)
	}
	if n := strings.Count(twice, section); n != 1 {
		t.Errorf("the section appears %d times after two appends, want 1", n)
	}
}

// reviewBlockFor renders a review block the way the driver writes one, so these tests read the real
// block shape rather than a stand-in that could drift from it.
func reviewBlockFor(verdict, tip, notes string) string {
	return RenderReviewBlock(renderAttribution(), DoneReport{Verdict: verdict, ReviewedTip: tip, Notes: notes})
}

func TestAppendReviewBlock(t *testing.T) {
	const otherTip = "fedcba9876543210fedcba9876543210fedcba98"
	first := reviewBlockFor("pass", renderTip, "read the diff")
	second := reviewBlockFor("pass", renderTip, "read it again")
	newTip := reviewBlockFor("pass", otherTip, "after the fix")

	t.Run("the outcome carries no review block yet", func(t *testing.T) {
		if got, want := AppendReviewBlock("## Delivery\n\nbuilt it.", first), "## Delivery\n\nbuilt it.\n\n"+first; got != want {
			t.Errorf("AppendReviewBlock() =\n%s\nwant\n%s", got, want)
		}
		if got := AppendReviewBlock("", first); got != first {
			t.Errorf("AppendReviewBlock(\"\", ...) =\n%s\nwant\n%s", got, first)
		}
	})

	// The bug: a review re-run at a tip the outcome already records must not stack another block.
	t.Run("a second review at the same tip replaces the first", func(t *testing.T) {
		got := AppendReviewBlock("## Delivery\n\nbuilt it.\n\n"+first, second)
		if want := "## Delivery\n\nbuilt it.\n\n" + second; got != want {
			t.Errorf("AppendReviewBlock() =\n%s\nwant\n%s", got, want)
		}
		if n := strings.Count(got, ReviewRecordHeading); n != 1 {
			t.Errorf("the outcome carries %d review blocks, want 1", n)
		}
		if strings.Contains(got, "read the diff") {
			t.Errorf("the replaced block's notes are still in the outcome:\n%s", got)
		}
	})

	// Only the LAST block is a replacement candidate: an earlier round's block stays byte for byte,
	// because the seam gate reads the newest one and an earlier one is history.
	t.Run("a new tip appends after the last block, newest last", func(t *testing.T) {
		got := AppendReviewBlock("## Delivery\n\nbuilt it.\n\n"+first, newTip)
		want := "## Delivery\n\nbuilt it.\n\n" + first + "\n\n" + newTip
		if got != want {
			t.Errorf("AppendReviewBlock() =\n%s\nwant\n%s", got, want)
		}
		if i, j := strings.Index(got, first), strings.Index(got, newTip); i < 0 || j < i {
			t.Errorf("the newest block is not last:\n%s", got)
		}
	})

	t.Run("a retried identical write leaves the outcome unchanged", func(t *testing.T) {
		existing := "## Delivery\n\nbuilt it.\n\n" + first
		if got := AppendReviewBlock(existing, first); got != existing {
			t.Errorf("AppendReviewBlock() =\n%s\nwant the outcome unchanged\n%s", got, existing)
		}
	})

	t.Run("text after the replaced block survives, below the new one", func(t *testing.T) {
		existing := "## Delivery\n\nbuilt it.\n\n" + first + "\n\n## Appendix\n\nkept regardless"
		got := AppendReviewBlock(existing, second)
		want := "## Delivery\n\nbuilt it.\n\n" + second + "\n\n## Appendix\n\nkept regardless"
		if got != want {
			t.Errorf("AppendReviewBlock() =\n%s\nwant\n%s", got, want)
		}
	})

	// A fix phase appends `### Fixes` UNDER the block it answers, so it sits inside the block's
	// extent; it is not the review's own text and a replacement must not swallow it.
	t.Run("a fix section under the replaced block survives", func(t *testing.T) {
		const fixes = "### Fixes\n- 1.review-1.1: fixed in abc1234\n\nfixed by: harness opencode, model model-x"
		existing := "## Delivery\n\nbuilt it.\n\n" + first + "\n\n" + fixes
		got := AppendReviewBlock(existing, second)
		want := "## Delivery\n\nbuilt it.\n\n" + second + "\n\n" + fixes
		if got != want {
			t.Errorf("AppendReviewBlock() =\n%s\nwant\n%s", got, want)
		}
	})

	// `### Notes` is the review session's own prose, so a heading inside it is not a later phase's
	// section: it belongs to the block and must be replaced with the rest of it.
	t.Run("a heading inside the replaced block's notes is replaced, not stranded", func(t *testing.T) {
		notesWithHeading := reviewBlockFor("pass", renderTip, "### What I checked\n- the diff\n- the tests")
		existing := "## Delivery\n\nbuilt it.\n\n" + notesWithHeading
		got := AppendReviewBlock(existing, second)
		if want := "## Delivery\n\nbuilt it.\n\n" + second; got != want {
			t.Errorf("AppendReviewBlock() =\n%s\nwant\n%s", got, want)
		}
		if strings.Contains(got, "What I checked") {
			t.Errorf("the replaced block's notes tail survived:\n%s", got)
		}
	})

	// Plain text under the block is the block's own text unless it is a section the driver appends
	// there; it goes with the block.
	t.Run("plain text under the replaced block is replaced with it", func(t *testing.T) {
		existing := "## Delivery\n\nbuilt it.\n\n" + first + "\n\nOperator note: keep an eye on this."
		got := AppendReviewBlock(existing, second)
		if want := "## Delivery\n\nbuilt it.\n\n" + second; got != want {
			t.Errorf("AppendReviewBlock() =\n%s\nwant\n%s", got, want)
		}
	})

	// The hand-over appends `**Tests**` under the last block when the outcome carries none; like
	// `### Fixes` it is the driver's, not the review's, and survives the replacement.
	t.Run("a hand-over tests section under the replaced block survives", func(t *testing.T) {
		const tests = "**Tests**\ngo test ./..."
		existing := "## Delivery\n\nbuilt it.\n\n" + first + "\n\n" + tests
		got := AppendReviewBlock(existing, second)
		if want := "## Delivery\n\nbuilt it.\n\n" + second + "\n\n" + tests; got != want {
			t.Errorf("AppendReviewBlock() =\n%s\nwant\n%s", got, want)
		}
	})

	// The same revision recorded as a short SHA and as a full one is one tip, not two.
	t.Run("a short and a full SHA of one commit are the same tip", func(t *testing.T) {
		short := reviewBlockFor("pass", renderTip[:8], "read the diff")
		full := reviewBlockFor("pass", renderTip, "read it again")
		got := AppendReviewBlock("## Delivery\n\nbuilt it.\n\n"+short, full)
		if want := "## Delivery\n\nbuilt it.\n\n" + full; got != want {
			t.Errorf("AppendReviewBlock() =\n%s\nwant\n%s", got, want)
		}
		if n := strings.Count(got, ReviewRecordHeading); n != 1 {
			t.Errorf("the outcome carries %d review blocks, want 1", n)
		}
	})

	// The retried-write no-op is scoped to the LAST block: a new block that happens to duplicate an
	// EARLIER one while the last block names another tip still lands, newest last.
	t.Run("a block identical to an earlier one is still appended when the last block differs", func(t *testing.T) {
		existing := "## Delivery\n\nbuilt it.\n\n" + first + "\n\n" + newTip
		got := AppendReviewBlock(existing, first)
		if want := existing + "\n\n" + first; got != want {
			t.Errorf("AppendReviewBlock() =\n%s\nwant\n%s", got, want)
		}
	})

	t.Run("an earlier same-tip block is left alone", func(t *testing.T) {
		// first also reviews renderTip, but it is the EARLIER block: only the last one is a
		// replacement candidate, so a new block appends.
		existing := first + "\n\n" + reviewBlockFor("findings", otherTip, "the earlier round")
		got := AppendReviewBlock(existing, second)
		if want := existing + "\n\n" + second; got != want {
			t.Errorf("AppendReviewBlock() =\n%s\nwant\n%s", got, want)
		}
		// With the LAST block at the same tip, exactly that one is replaced.
		existing = first + "\n\n" + reviewBlockFor("pass", renderTip, "the earlier round")
		got = AppendReviewBlock(existing, second)
		if want := first + "\n\n" + second; got != want {
			t.Errorf("AppendReviewBlock() =\n%s\nwant\n%s", got, want)
		}
	})

	t.Run("a last block that records no tip is appended after", func(t *testing.T) {
		existing := "## Delivery\n\nbuilt it.\n\n" + ReviewRecordHeading + "\n- verdict: pass\n\n### Notes\nhand written"
		got := AppendReviewBlock(existing, first)
		if want := existing + "\n\n" + first; got != want {
			t.Errorf("AppendReviewBlock() =\n%s\nwant\n%s", got, want)
		}
		// And a new block that records no tip never replaces, even a block that records none either.
		noTip := reviewBlockFor("pass", "", "second pass")
		if got := AppendReviewBlock(existing, noTip); got != existing+"\n\n"+noTip {
			t.Errorf("AppendReviewBlock() =\n%s\nwant an append\n%s", got, existing+"\n\n"+noTip)
		}
	})
}

func TestHasTestsSectionMatchesThePlaneRule(t *testing.T) {
	cases := map[string]bool{
		"**Tests**\ngo test ./...":                    true,
		"- **Tests:** ran it":                         true,
		"## Tests\nran it":                            true,
		"__Tests__ ran":                               true,
		"> **tests** quoted":                          true,
		"the **Tests** section is in the Fixes block": false,
		"__Testsuite__":                               false,
		"no section at all":                           false,
		RenderTestsSection(""):                        true,
	}
	for outcome, want := range cases {
		if got := HasTestsSection(outcome); got != want {
			t.Errorf("HasTestsSection(%q) = %v, want %v", outcome, got, want)
		}
	}
}
