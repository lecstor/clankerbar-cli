package config

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Attribution is who wrote what: the session that produced this report, and the one whose work it
// is about. The runner resolves it because a session cannot reliably name its own model and cannot
// see its predecessor's.
type Attribution struct {
	Harness, Model, PrevHarness, PrevModel string
}

// RenderReviewBlock renders the LEGACY `## Review` block a runner-claimed review session's report
// becomes. The driver parses this back - the fix phase reads findings by id and the seam gates on
// the heading - so the shape is an interface, not cosmetics: the severity bracket and the
// `(<kind>): <evidence>` prefix after it are load-bearing (see reviewFindingsDigest).
func RenderReviewBlock(a Attribution, r DoneReport) string {
	var b strings.Builder
	b.WriteString(ReviewRecordHeading + "\n")
	b.WriteString("- reviewed tip: " + r.ReviewedTip + "\n")
	b.WriteString("- implemented by: harness " + harnessOr(a.PrevHarness) + ", model " + modelOr(a.PrevModel) + "\n")
	b.WriteString("- reviewed by: harness " + harnessOr(a.Harness) + ", model " + modelOr(a.Model) + "\n")
	b.WriteString("- verdict: " + r.Verdict + "\n")
	b.WriteString("\n### Findings\n")
	if len(r.Findings) == 0 {
		b.WriteString("- none\n")
	}
	for i, f := range r.Findings {
		b.WriteString(renderFindingLine(i+1, f) + "\n")
	}
	if r.Omitted > 0 {
		fmt.Fprintf(&b, "(%d further finding(s) were left out of the durable record's 20-finding cap.)\n", r.Omitted)
	}
	if notes := strings.TrimSpace(r.Notes); notes != "" {
		b.WriteString("\n### Notes\n" + notes + "\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// renderFindingLine renders one finding in the shape the driver parses back: id, bracketed
// severity, then a MUST's evidence prefix, location, summary and fix.
func renderFindingLine(n int, f DoneFinding) string {
	line := fmt.Sprintf("- R%d [%s]", n, f.Severity)
	if f.Severity == "must" {
		if f.EvidenceKind != "" {
			line += " (" + f.EvidenceKind + "):"
			if f.Evidence != "" {
				line += " " + f.Evidence
			}
		} else if f.Evidence != "" {
			line += " " + f.Evidence
		}
	}
	if loc := findingLoc(f); loc != "" {
		line += " " + loc
	}
	if summary := strings.TrimSpace(f.Summary); summary != "" {
		line += " - " + summary + "."
	}
	if fix := strings.TrimSpace(f.RequiredFix); fix != "" {
		line += " Required fix: " + fix + "."
	}
	return line
}

// findingLoc is `file:line`, or `file` when the session gave no line, or "" when it named no file -
// the caller drops the whole location clause then.
func findingLoc(f DoneFinding) string {
	if f.File == "" {
		return ""
	}
	if f.Line > 0 {
		return f.File + ":" + strconv.Itoa(f.Line)
	}
	return f.File
}

// RenderFixesSection renders the fix phase's outcome section: the disposition of every finding,
// then the fix session's own evidence. The **Tests** section is always present because the plane
// refuses an in_review move whose outcome lacks one.
func RenderFixesSection(a Attribution, r DoneReport) string {
	var b strings.Builder
	b.WriteString("### Fixes\n")
	if len(r.FindingUpdates) == 0 {
		b.WriteString("- no findings to fix")
	} else {
		lines := make([]string, 0, len(r.FindingUpdates))
		for _, u := range r.FindingUpdates {
			lines = append(lines, fixUpdateLine(u))
		}
		b.WriteString(strings.Join(lines, "\n"))
	}

	parts := []string{b.String()}
	if summary := strings.TrimSpace(r.Summary); summary != "" {
		parts = append(parts, summary)
	}
	if notes := strings.TrimSpace(r.Notes); notes != "" {
		parts = append(parts, notes)
	}
	parts = append(parts, RenderTestsSection(r.Tests),
		"fixed by: harness "+harnessOr(a.Harness)+", model "+modelOr(a.Model))
	return strings.Join(parts, "\n\n")
}

// fixUpdateLine renders one findingUpdate. An unrecognised status is printed as given rather than
// guessed at; ValidateFindingUpdates refuses it before a record is written.
func fixUpdateLine(u DoneFindingUpdate) string {
	switch u.Status {
	case "fixed":
		return "- " + u.FindingID + ": fixed in " + u.FixCommit
	case "refuted":
		return "- " + u.FindingID + ": refuted - " + u.RefutedReason
	case "filed":
		return "- " + u.FindingID + ": filed as " + u.FiledTaskRef
	case "open":
		return "- " + u.FindingID + ": not fixed"
	default:
		return "- " + u.FindingID + ": " + u.Status
	}
}

// RenderDeliverySection renders the delivery record an implement session's report becomes: what it
// did, what it verified, and who did it.
func RenderDeliverySection(a Attribution, r DoneReport) string {
	parts := []string{"## Delivery"}
	if summary := strings.TrimSpace(r.Summary); summary != "" {
		parts = append(parts, summary)
	}
	parts = append(parts, RenderTestsSection(r.Tests),
		"implemented by: harness "+harnessOr(a.Harness)+", model "+modelOr(a.Model))
	return strings.Join(parts, "\n\n")
}

// TestsHeading is the heading the rendered sections write.
const TestsHeading = "**Tests**"

// testsSection mirrors the plane's in_review guard (TESTS_SECTION in the plane's
// repositories/tasks/delivery.ts): the header must open a line, and `__Tests__` and `## Tests`
// count too.
var testsSection = regexp.MustCompile(`(?im)^[ \t]*(?:[-*+]|\d+[.)]|>|\|)?[ \t]*(?:\*\*[ \t]*tests\b[^*\n]*\*\*|__[ \t]*tests(?:[^a-z0-9_\n][^_\n]*)?__|#{1,6}[ \t]+tests\b)`)

// HasTestsSection reports whether the plane would accept outcome's **Tests** section, so the runner
// repairs exactly the outcomes it would refuse.
func HasTestsSection(outcome string) bool { return testsSection.MatchString(outcome) }

// RenderTestsSection is the **Tests** block every outcome section carries. The absence is stated
// rather than omitted: the plane requires the section, and a missing one is the whole call refused.
func RenderTestsSection(tests string) string {
	if strings.TrimSpace(tests) == "" {
		return TestsHeading + " — not reported by the session."
	}
	return TestsHeading + "\n" + strings.TrimSpace(tests)
}

// AppendOutcome appends section to an outcome as it stands. A section already present verbatim is
// left alone: a retried write must not stack the same block twice.
func AppendOutcome(existing, section string) string {
	if strings.TrimSpace(existing) == "" {
		return section
	}
	if strings.Contains(existing, section) {
		return existing
	}
	return appendOutcomeBlock(existing, section)
}

// appendOutcomeBlock appends section without AppendOutcome's verbatim check, for a caller that has
// already decided the write is not a retry.
func appendOutcomeBlock(existing, section string) string {
	if strings.TrimSpace(existing) == "" {
		return section
	}
	return strings.TrimRight(existing, "\n ") + "\n\n" + section
}

// AppendReviewBlock appends a rendered `## Review` block to an outcome, REPLACING the last one when
// it records the same reviewed tip as block. A lease reclaimed with the review phase's tip marker
// unmoved re-runs review at a tip the outcome already carries, and appending on every re-run grew one
// task's outcome to 257 identical-tip blocks (CLA-1073). A different tip still appends, and only the
// LAST block is ever replaced: the fix brief reads the LAST block and the seam gate refuses an old one
// (CLA-663), so an earlier round's block is never touched.
//
// Only the block's own text is swapped. A section the driver appended UNDER it - the fix phase's
// `### Fixes`, the hand-over's `**Tests**`, a park note - stays in place, below the new block, and
// answers the round it was written for rather than the block it now follows.
func AppendReviewBlock(existing, block string) string {
	loc, ok := lastReviewBlockIn(existing)
	if !ok {
		// No block yet: nothing can be a retry of a block, so the first write always lands.
		return appendOutcomeBlock(existing, block)
	}
	// A retried write of the block already there is a no-op. Against the LAST block, not the whole
	// outcome: an identical earlier block must not swallow a new round's write.
	if strings.TrimSpace(existing[loc.start:loc.own]) == strings.TrimSpace(block) {
		return existing
	}
	// An absent tip line is never a match: two blocks that record no tip cannot be known to review
	// the same revision, so the new block appends.
	newTip := reviewedTipOf(block)
	if newTip == "" || !sameReviewedTip(reviewedTipOf(existing[loc.start:loc.own]), newTip) {
		return appendOutcomeBlock(existing, block)
	}
	parts := make([]string, 0, 4)
	// The replaced block keeps its place, so a `## ` section after it stays after the new block.
	if before := strings.TrimRight(existing[:loc.start], "\n "); before != "" {
		parts = append(parts, before)
	}
	parts = append(parts, block)
	// A section a later phase appended under the block is not the review's own text, so it survives
	// the replacement instead of being replaced with it.
	if kept := strings.TrimRight(existing[loc.own:loc.end], "\n "); kept != "" {
		parts = append(parts, kept)
	}
	if after := strings.TrimLeft(existing[loc.end:], "\n"); after != "" {
		parts = append(parts, after)
	}
	return strings.Join(parts, "\n\n")
}

// reviewBlockLoc locates the LAST `## Review` block in an outcome. start is the offset of its heading
// line; own is the offset where a section the driver appended under the block begins (equal to end
// when there is none); end is the offset of the next `## ` heading, or the length of the outcome,
// because a block runs to the next level-2 heading.
type reviewBlockLoc struct{ start, own, end int }

// lastReviewBlockIn finds the last `## Review` block. Only the last: an earlier block is an earlier
// round, and the fix brief's reading of the LAST block is what makes the newest review the one that
// counts.
func lastReviewBlockIn(outcome string) (reviewBlockLoc, bool) {
	var loc reviewBlockLoc
	found, inBlock := false, false
	offset := 0
	for _, line := range strings.SplitAfter(outcome, "\n") {
		text := strings.TrimSuffix(line, "\n")
		switch {
		case isReviewHeadingLine(text):
			loc = reviewBlockLoc{start: offset, own: -1, end: len(outcome)}
			found, inBlock = true, true
		case inBlock && isLevel2Heading(text):
			loc.end, inBlock = offset, false
		case inBlock && loc.own < 0 && isLaterPhaseHeading(text):
			loc.own = offset
		}
		offset += len(line)
	}
	if !found {
		return reviewBlockLoc{}, false
	}
	if loc.own < 0 {
		loc.own = loc.end
	}
	return loc, true
}

// isReviewHeadingLine reports whether a line is the review block's heading, tolerating trailing
// whitespace (a CRLF paste, a stray trailing space) as the rest of the driver does.
func isReviewHeadingLine(line string) bool {
	return strings.TrimRight(line, " \t\r") == ReviewRecordHeading
}

// isLevel2Heading reports whether a line opens a new `## ` section. `### Findings` is level 3 and does
// not match: it is part of the block it sits in.
func isLevel2Heading(line string) bool {
	return strings.HasPrefix(strings.TrimRight(line, " \t\r"), "## ")
}

// isLaterPhaseHeading reports whether a line opens a section the driver itself appends UNDER a review
// block: the fix phase's `### Fixes`, the hand-over's `**Tests**` and a park note. The set is closed
// on purpose: `### Notes` is the review session's own prose and may carry any heading of its own, so
// treating an unrecognised one as a boundary would strand that prose under the replacement.
func isLaterPhaseHeading(line string) bool {
	trimmed := strings.TrimSpace(strings.TrimRight(line, " \t\r"))
	if strings.EqualFold(trimmed, TestsHeading) {
		return true
	}
	if !strings.HasPrefix(trimmed, "### ") {
		return false
	}
	title := strings.TrimSpace(strings.TrimPrefix(trimmed, "### "))
	return strings.EqualFold(title, "Fixes") || strings.EqualFold(title, "Parked by the session")
}

// reviewedTipOf returns the tip a rendered review block records, "" when it carries no tip line.
func reviewedTipOf(block string) string {
	for _, line := range strings.Split(block, "\n") {
		text := strings.TrimRight(line, " \t\r")
		if !strings.HasPrefix(text, "- reviewed tip:") {
			continue
		}
		return strings.Trim(strings.TrimSpace(strings.TrimPrefix(text, "- reviewed tip:")), "`")
	}
	return ""
}

// minTipPrefix is the shortest hex prefix treated as naming a revision. A session records the tip in
// whatever notation its brief handed it (the full SHA the driver verified, or the short one it read
// from git), so the shorter of two must be long enough to be an identity rather than a guess.
const minTipPrefix = 7

// sameReviewedTip reports whether two recorded tips name the same revision: equal, or one a hex
// prefix of the other when both are hex and the shorter is at least minTipPrefix.
func sameReviewedTip(recorded, newTip string) bool {
	if recorded == "" || newTip == "" {
		return false
	}
	if strings.EqualFold(recorded, newTip) {
		return true
	}
	short, long := recorded, newTip
	if len(short) > len(long) {
		short, long = long, short
	}
	if len(short) < minTipPrefix || !isHexTip(short) || !isHexTip(long) {
		return false
	}
	return strings.HasPrefix(strings.ToLower(long), strings.ToLower(short))
}

func isHexTip(s string) bool {
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9', r >= 'a' && r <= 'f', r >= 'A' && r <= 'F':
		default:
			return false
		}
	}
	return s != ""
}

// harnessOr and modelOr render an attribution value for a record line. An empty model is normal
// (the harness default) and must not render as the bare word "model" followed by nothing, which
// reads like a truncated write.
func harnessOr(v string) string { return doneAttributionOr(v, "unknown harness") }

func modelOr(v string) string { return doneAttributionOr(v, "harness default") }

func doneAttributionOr(v, fallback string) string {
	if strings.TrimSpace(v) == "" {
		return fallback
	}
	return v
}
