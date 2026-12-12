package harness

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// opencodeQuotaEventFixture is the verbatim terminal stream event CLA-736
// captured from the Command Code plan's rolling 5-hour window
// (2026-10-20T22:00 AEST) — the shape that was misread as a transient failure:
// a 429 whose error.type is provider.quota and whose message STATES the reset
// instant. Read from disk rather than inlined so the fixture stays the captured
// bytes, and so the wrapping it proves is pinned by a file rather than a
// comment:
//
//   - error.type / error.message / error.status survive as opencode's own fields
//   - the provider's raw body survives VERBATIM as a JSON string under
//     error.response.body, carrying code=RATE_LIMITED — opencode does not
//     re-parse it, so this adapter has to
//   - that body carried no rateLimit.window, which is why the window here comes
//     from the wording (CLA-752)
func opencodeQuotaEventFixture(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "opencode-quota-five-hour.jsonl"))
	if err != nil {
		t.Fatalf("reading the 2026-10-20 five-hour quota fixture: %v", err)
	}
	return strings.TrimRight(string(b), "\n")
}

// fireworksNexus429Event is the verbatim 2026-12-07 Fireworks Nexus payload
// from the headless incident (CLA-1070). opencode types it provider.rate-limit
// like a burst, but the provider's own body says `usage_limit_reached` and
// carries the reset as unix `resets_at` plus relative `resets_in_seconds`. The
// message says "usage cap", not "usage limit", which is why the wording arms
// missed it and the 429 rode the transient ladder.
const fireworksNexus429Event = `{"type":"error","error":{"type":"provider.rate-limit","message":"Your Nexus plan's rolling 5-hour usage cap has been reached. It resets on December 7, 2026 at 3:06 AM UTC. Convert to paid Pro to keep going now: https://nexus.fireworks.ai/settings/billing","status":429,"response":{"body":"{\"error\":{\"type\":\"usage_limit_reached\",\"code\":\"usage_limit_reached\",\"message\":\"Your Nexus plan's rolling 5-hour usage cap has been reached. It resets on December 7, 2026 at 3:06 AM UTC. Convert to paid Pro to keep going now: https://nexus.fireworks.ai/settings/billing\",\"param\":null,\"resets_at\":1796612812,\"resets_in_seconds\":15942}}"}}}`

// opencodeGoMonthlyCapEvent is the verbatim 2026-12-09 OpenCode Go monthly-cap
// event (CLA-1071), captured from stdout under --format json. opencode types it
// provider.go-limit; the message names a monthly window and the event's own
// retryAfterMs states when it lifts (2d 17h). The provider body's prose ("resets
// in 2d 17h") is a compound duration form parseOpencodeResetAt does not resolve,
// so retryAfterMs is the only machine-readable reset on this event.
const opencodeGoMonthlyCapEvent = `{"type":"error","error":{"type":"provider.go-limit","message":"OpenCode Go monthly usage limit reached. Switch to a free model, or turn on Extra Usage on the Go page in OpenCode Console to keep going.","status":429,"response":{"body":"{\"type\":\"error\",\"error\":{\"type\":\"GoUsageLimitError\",\"message\":\"OpenCode Go usage limit reached (monthly, resets in 2d 17h). ...\"},\"metadata\":{\"limitName\":\"monthly\",\"product\":\"go\"}}"},"retryAfterMs":235417000}}`

// TestOpencodeDetectLimitGoMonthlyCap pins CLA-1071: the OpenCode Go monthly cap
// STATES when it lifts (retryAfterMs, 2d 17h), so it is a waitable usage limit,
// not the hard stop that sidelined the route until RELOAD and left the fleet
// waiting on a window that had already reset.
func TestOpencodeDetectLimitGoMonthlyCap(t *testing.T) {
	res := Result{Stdout: opencodeGoMonthlyCapEvent}

	facts := opencodeErrorFactsOf(res)
	if facts.Status != 429 {
		t.Errorf("facts.Status = %d, want 429", facts.Status)
	}
	if facts.RetryAfterMs != 235417000 {
		t.Errorf("facts.RetryAfterMs = %d, want 235417000 (the event's own retryAfterMs)", facts.RetryAfterMs)
	}

	lim := (opencode{}).DetectLimit(res)
	if !lim.Limited {
		t.Fatal("DetectLimit.Limited = false — the monthly cap is a limit the wait can outlast")
	}
	if lim.Stop {
		t.Error("DetectLimit.Stop = true — the event states its reset, so the loop waits it out instead of sidelining the route")
	}
	if lim.Reason != "usage_limit" {
		t.Errorf("Reason = %q, want usage_limit", lim.Reason)
	}
	if lim.Window != "monthly" {
		t.Errorf("Window = %q, want monthly (the message names the monthly window)", lim.Window)
	}
	wantReset := time.Now().Add(235417000 * time.Millisecond)
	if d := lim.ResetAt.Sub(wantReset); d < -time.Second || d > time.Second {
		t.Errorf("ResetAt = %v, want ~%v (now + retryAfterMs)", lim.ResetAt, wantReset)
	}
	// CLA-381 mutual exclusion: the classifier that would retry the same 429 must
	// veto exactly what DetectLimit claims.
	if (opencode{}).IsTransient(res) {
		t.Error("IsTransient = true for the monthly cap — the route would be retried instead of cooled until the reset")
	}
	if (opencode{}).IsUnclassifiedTransient(res) {
		t.Error("IsUnclassifiedTransient = true for the monthly cap")
	}
}

// A monthly cap is a window only when the event states when it lifts. With no
// stated reset it keeps the pre-CLA-1071 hard stop, because there is no instant
// to wait for; the genuine hard stops stay Stop even beside a stated reset.
func TestOpencodeDetectLimitMonthlyCapWindows(t *testing.T) {
	const noReset = `{"type":"error","error":{"type":"provider.go-limit","message":"OpenCode Go monthly usage limit reached. Switch to a free model, or turn on Extra Usage on the Go page in OpenCode Console to keep going.","status":429,"response":{"body":"{\"type\":\"error\",\"error\":{\"type\":\"GoUsageLimitError\",\"message\":\"OpenCode Go usage limit reached (monthly).\"},\"metadata\":{\"limitName\":\"monthly\",\"product\":\"go\"}}"}}}`
	cases := []opencodeDetectLimitCase{
		{"monthly cap with no stated reset", Result{Stdout: noReset}, true, true, "", ""},
		{"monthly cap with a prose reset", Result{Stdout: `{"type":"error","error":{"message":"You have reached your monthly usage limit. Your limit resets at 2027-01-01T00:00:00Z","status":429}}`}, true, false, "2027-01-01T00:00:00Z", "monthly"},
		{"402 carrying a reset stays a Stop", Result{Stdout: `{"type":"error","error":{"message":"Payment Required","status":402,"retryAfterMs":235417000}}`}, true, true, "", ""},
		{"out of credits with a monthly reset stays a Stop", Result{Stdout: `{"type":"error","error":{"message":"You are out of credits; monthly usage limit resets at 2027-01-01T00:00:00Z","status":429}}`}, true, true, "", ""},
	}
	assertOpencodeDetectLimitCases(t, cases)
	// The doneWhen pins the REASON as well as the stop: every hard case above must
	// report budget_exhausted, and the prose-reset monthly cap usage_limit.
	for _, tc := range cases {
		wantReason := "usage_limit"
		if tc.wantStop {
			wantReason = "budget_exhausted"
		}
		if lim := (opencode{}).DetectLimit(tc.res); lim.Reason != wantReason {
			t.Errorf("%s: Reason = %q, want %q", tc.name, lim.Reason, wantReason)
		}
	}
}

// TestOpencodeDetectLimitFireworksNexusCap pins the verbatim 2026-12-07 Fireworks
// Nexus 429 (CLA-1070) end to end: the classifier must read the provider body's
// structured `usage_limit_reached` and its `resets_at`, label the 5-hour window,
// and stay mutually exclusive with the transient classifier (CLA-381) so the
// route cools until the reset instead of being retried and reclaim-charged.
func TestOpencodeDetectLimitFireworksNexusCap(t *testing.T) {
	res := Result{Stdout: fireworksNexus429Event}

	facts := opencodeErrorFactsOf(res)
	if facts.Status != 429 {
		t.Errorf("facts.Status = %d, want 429", facts.Status)
	}
	if facts.Code != "usage_limit_reached" || facts.Type != "usage_limit_reached" {
		t.Errorf("facts code/type = %q/%q, want usage_limit_reached from the provider body", facts.Code, facts.Type)
	}
	wantReset := time.Unix(1796612812, 0).UTC()
	if !facts.ResetsAt.Equal(wantReset) {
		t.Errorf("facts.ResetsAt = %v, want %v (the body's resets_at)", facts.ResetsAt, wantReset)
	}
	if facts.ResetsInSeconds != 15942 {
		t.Errorf("facts.ResetsInSeconds = %d, want 15942", facts.ResetsInSeconds)
	}

	lim := (opencode{}).DetectLimit(res)
	if !lim.Limited {
		t.Fatal("DetectLimit.Limited = false — the Nexus cap rode the transient ladder")
	}
	if lim.Stop {
		t.Error("DetectLimit.Stop = true — the 5-hour window lifts, so the loop waits it out")
	}
	if lim.Reason != "usage_limit" {
		t.Errorf("Reason = %q, want usage_limit", lim.Reason)
	}
	if lim.Window != "5-hour" {
		t.Errorf("Window = %q, want 5-hour (the message states a rolling 5-hour usage cap)", lim.Window)
	}
	if !lim.ResetAt.Equal(wantReset) {
		t.Errorf("ResetAt = %v, want %v (the exact resets_at instant)", lim.ResetAt, wantReset)
	}
	// CLA-381 mutual exclusion: the classifier that would retry the same 429 must
	// veto exactly what DetectLimit claims.
	if (opencode{}).IsTransient(res) {
		t.Error("IsTransient = true for the Nexus cap — the route would be retried instead of cooled until resets_at")
	}
	if (opencode{}).IsUnclassifiedTransient(res) {
		t.Error("IsUnclassifiedTransient = true for the Nexus cap")
	}
}

// The structural fields are sufficient on their own: a body that names
// usage_limit_reached classifies as a wait even when neither the message nor the
// body labels a window, and a missing `resets_at` falls back to
// `resets_in_seconds` rather than dropping the stated reset.
func TestOpencodeStructuredUsageLimit(t *testing.T) {
	const structuredOnly = `{"type":"error","error":{"type":"provider.rate-limit","message":"Rate limited","status":429,"response":{"body":"{\"error\":{\"code\":\"usage_limit_reached\",\"resets_at\":1796612812}}"}}}`
	const typeOnly = `{"type":"error","error":{"type":"provider.rate-limit","message":"Rate limited","status":429,"response":{"body":"{\"error\":{\"type\":\"usage_limit_reached\"}}"}}}`

	for _, tc := range []struct {
		name   string
		stdout string
	}{
		{"code only", structuredOnly},
		{"type only", typeOnly},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := Result{Stdout: tc.stdout}
			lim := (opencode{}).DetectLimit(res)
			if !lim.Limited || lim.Stop {
				t.Fatalf("DetectLimit = %+v, want a waitable limit", lim)
			}
			if lim.Reason != "usage_limit" {
				t.Errorf("Reason = %q, want usage_limit", lim.Reason)
			}
			if lim.Window != "" {
				t.Errorf("Window = %q, want empty: the failure names no window", lim.Window)
			}
			if (opencode{}).IsTransient(res) {
				t.Error("IsTransient = true on a structured usage_limit_reached")
			}
		})
	}

	// resets_in_seconds is the fallback when the absolute field is absent.
	now := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	if got, want := opencodeStatedReset(opencodeErrorFacts{ResetsInSeconds: 15942}, "", now), now.Add(15942*time.Second); !got.Equal(want) {
		t.Errorf("opencodeStatedReset(resets_in_seconds) = %v, want %v", got, want)
	}
	// resets_at outranks the relative field.
	if got, want := opencodeStatedReset(opencodeErrorFacts{ResetsAt: time.Unix(1796612812, 0).UTC(), ResetsInSeconds: 15942}, "", now), time.Unix(1796612812, 0).UTC(); !got.Equal(want) {
		t.Errorf("opencodeStatedReset(prefers resets_at) = %v, want %v", got, want)
	}
	// CLA-1071: retryAfterMs is a structured relative reset too, read after the provider body's own
	// fields and ahead of prose.
	const retryAfterEvent = `{"type":"error","error":{"status":429,"retryAfterMs":235417000}}`
	if got := opencodeErrorFactsOf(Result{Stdout: retryAfterEvent}).RetryAfterMs; got != 235417000 {
		t.Errorf("facts.RetryAfterMs = %d, want 235417000", got)
	}
	if got, want := opencodeStatedReset(opencodeErrorFacts{RetryAfterMs: 235417000}, "", now), now.Add(235417000*time.Millisecond); !got.Equal(want) {
		t.Errorf("opencodeStatedReset(retryAfterMs) = %v, want %v", got, want)
	}
	// retryAfterMs outranks the prose too: an event stating BOTH must take the
	// structured instant, so moving the retryAfterMs branch below the prose parse
	// fails this case.
	if got, want := opencodeStatedReset(opencodeErrorFacts{RetryAfterMs: 235417000}, "Your limit resets at 2027-01-01T00:00:00Z", now), now.Add(235417000*time.Millisecond); !got.Equal(want) {
		t.Errorf("opencodeStatedReset(retryAfterMs over prose) = %v, want %v", got, want)
	}
	// With no structured field, the prose is still read.
	if got, want := opencodeStatedReset(opencodeErrorFacts{}, "It resets on December 7, 2026 at 3:06 AM UTC.", now), time.Date(2026, 12, 7, 3, 6, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("opencodeStatedReset(calendar prose) = %v, want %v", got, want)
	}
	// End-to-end DetectLimit fallback to resets_in_seconds when resets_at is absent.
	const relOnly = `{"type":"error","error":{"type":"provider.rate-limit","message":"Rate limited","status":429,"response":{"body":"{\"error\":{\"code\":\"usage_limit_reached\",\"resets_in_seconds\":15942}}"}}}`
	relLim := (opencode{}).DetectLimit(Result{Stdout: relOnly})
	if !relLim.Limited || relLim.Stop || relLim.Reason != "usage_limit" {
		t.Fatalf("DetectLimit(resets_in_seconds only) = %+v, want waitable usage_limit", relLim)
	}
	if d := time.Until(relLim.ResetAt); d < 15942*time.Second-time.Minute || d > 15942*time.Second+time.Second {
		t.Errorf("ResetAt = %v (%v away), want ~15942s from now", relLim.ResetAt, d)
	}
	// Unix-millisecond resets_at and overflowing resets_in_seconds are ignored so
	// route_marks.json marshalling and time.Duration arithmetic cannot break.
	const msAndOverflow = `{"type":"error","error":{"type":"provider.rate-limit","message":"Rate limited","status":429,"response":{"body":"{\"error\":{\"code\":\"usage_limit_reached\",\"resets_at\":1796612812000,\"resets_in_seconds\":1000000000000000000}}"}}}`
	oobFacts := opencodeErrorFactsOf(Result{Stdout: msAndOverflow})
	if !oobFacts.ResetsAt.IsZero() {
		t.Errorf("unix-ms resets_at = %v, want zero", oobFacts.ResetsAt)
	}
	if oobFacts.ResetsInSeconds != 0 {
		t.Errorf("overflow resets_in_seconds = %d, want 0", oobFacts.ResetsInSeconds)
	}
	// A retryAfterMs beyond maxOpencodeRetryAfterMs is ignored for the same
	// reason: multiplying it by time.Millisecond would overflow time.Duration into
	// a bogus reset. The same monthly cap must then take no reset from it and keep
	// the hard stop, so deleting the bound fails this case.
	const retryAfterOverflow = `{"type":"error","error":{"message":"OpenCode Go monthly usage limit reached","status":429,"retryAfterMs":1000000000000000000}}`
	if retryFacts := opencodeErrorFactsOf(Result{Stdout: retryAfterOverflow}); retryFacts.RetryAfterMs != 0 {
		t.Errorf("overflow retryAfterMs = %d, want 0", retryFacts.RetryAfterMs)
	}
	if lim := (opencode{}).DetectLimit(Result{Stdout: retryAfterOverflow}); !lim.ResetAt.IsZero() {
		t.Errorf("DetectLimit(overflow retryAfterMs).ResetAt = %v, want zero", lim.ResetAt)
	}
}

type opencodeDetectLimitCase struct {
	name       string
	res        Result
	want       bool
	wantStop   bool
	wantReset  string // RFC3339; empty means the zero time
	wantWindow string // the labelled usage window, empty when none was named
}

func assertOpencodeDetectLimitCases(t *testing.T, cases []opencodeDetectLimitCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := (opencode{}).DetectLimit(tc.res)
			if got.Limited != tc.want {
				t.Fatalf("DetectLimit.Limited = %v, want %v (reason %q)", got.Limited, tc.want, got.Reason)
			}
			if got.Stop != tc.wantStop {
				t.Errorf("DetectLimit.Stop = %v, want %v — a hard budget stop must stop, a rolling quota must wait", got.Stop, tc.wantStop)
			}
			want := time.Time{}
			if tc.wantReset != "" {
				ts, err := time.Parse(time.RFC3339Nano, tc.wantReset)
				if err != nil {
					t.Fatalf("bad wantReset %q: %v", tc.wantReset, err)
				}
				want = ts
			}
			if !got.ResetAt.Equal(want) {
				t.Errorf("DetectLimit.ResetAt = %v, want %v", got.ResetAt, want)
			}
			if got.Window != tc.wantWindow {
				t.Errorf("DetectLimit.Window = %q, want %q", got.Window, tc.wantWindow)
			}
		})
	}
}

func TestOpencodeDetectLimit(t *testing.T) {
	// DetectLimit recognizes two shapes, and Stop is what separates them: a HARD
	// budget/credit exhaustion (Stop — no reset to wait for) and a ROLLING
	// subscription quota that states a window (wait-and-poll). Both scan only the
	// harness's own diagnostics (an error event, or stderr) — never the agent's
	// narration.
	quotaEvent := opencodeQuotaEventFixture(t)
	assertOpencodeDetectLimitCases(t, []opencodeDetectLimitCase{
		{"402 payment required (opencode error event)", Result{Stdout: `{"type":"error","error":{"data":{"message":"Payment Required","statusCode":402,"isRetryable":false}}}`}, true, true, "", ""},
		{"out of credits (error event)", Result{Stdout: `{"type":"error","error":{"data":{"message":"Your account is out of credits"}}}`}, true, true, "", ""},
		{"insufficient credits (error event)", Result{Stdout: `{"type":"error","error":{"data":{"message":"Insufficient credits to run this request"}}}`}, true, true, "", ""},
		{"openrouter credit balance too low (error event)", Result{Stdout: `{"type":"error","error":{"data":{"message":"Your credit balance is too low to access this model"}}}`}, true, true, "", ""},
		{"monthly limit reached (stderr diagnostic)", Result{Stderr: "opencode: you have reached your monthly limit"}, true, true, "", ""},
		{"spend cap (stderr diagnostic)", Result{Stderr: "spend cap exceeded for this workspace"}, true, true, "", ""},
		// CLA-736: the rolling 5-hour quota. Limited, NOT Stop, with the provider's
		// own stated reset parsed out of the message.
		{"provider.quota 5-hour window (verbatim CLA-736 event)", Result{Stdout: quotaEvent}, true, false, "2026-10-20T15:56:48.251Z", "5-hour"},
		// The same message with the reset sentence absent is still a rolling limit
		// — the wait falls back to interval probing, which is why a missing reset
		// must not demote it to "no limit".
		{"provider.quota 5-hour window without a stated reset", Result{Stdout: `{"type":"error","error":{"type":"provider.quota","message":"You've reached your 5-hour usage limit for your plan.","status":429}}`}, true, false, "", "5-hour"},
		// The hard-stop arm keeps winning when the event is typed as a quota: a
		// monthly cap with no stated reset is not a window to wait out (settled 2).
		{"provider.quota typed monthly cap is still a Stop", Result{Stdout: `{"type":"error","error":{"type":"provider.quota","message":"You have reached your monthly usage limit","status":429}}`}, true, true, "", ""},
		// Review 1.review-1.1 / 1.review-3.1: the GENERIC budget phrasings
		// ("usage limit reached", "insufficient ... quota") must not win over the
		// rolling classification. A provider.quota event carrying those words and
		// a stated reset is a WAIT with the reset parsed, not a hard stop that
		// discards it.
		{"provider.quota 'Usage limit reached' with a stated reset", Result{Stdout: `{"type":"error","error":{"type":"provider.quota","message":"Usage limit reached. Your limit resets at 2026-10-20T15:56:48.251Z. Please wait for the window to reset.","status":429}}`}, true, false, "2026-10-20T15:56:48.251Z", ""},
		{"provider.quota 'Insufficient quota remaining' with a stated reset", Result{Stdout: `{"type":"error","error":{"type":"provider.quota","message":"Insufficient quota remaining. Your limit resets at 2026-10-20T15:56:48.251Z.","status":429}}`}, true, false, "2026-10-20T15:56:48.251Z", ""},
		// Review 1.review-3.1's exact probe: the legacy phrase alone, typed as a
		// quota, with no stated reset — still waitable (interval probing).
		{"provider.quota '5-hour usage limit reached'", Result{Stdout: `{"type":"error","error":{"type":"provider.quota","message":"5-hour usage limit reached","status":429}}`}, true, false, "", "5-hour"},
		// Review 1.review-1.1's UNTYPED probe: a rolling window plus the legacy
		// phrase, with no error.type — the window arm must win before the generic
		// stop arm, or the loop never waits out the quota.
		{"untyped 5-hour window with 'usage limit reached'", Result{Stdout: `{"type":"error","error":{"message":"You've reached your 5-hour usage limit. Usage limit reached for your plan.","status":429}}`}, true, false, "", "5-hour"},
		// Review 1.review-5.1: the provider.quota TYPE alone classifies, with no
		// duration/window wording anywhere in the message. Removing that
		// alternative must fail this case.
		{"provider.quota type alone (no window wording)", Result{Stdout: `{"type":"error","error":{"type":"provider.quota","message":"Provider quota exhausted for this account.","status":429}}`}, true, false, "", ""},
		// Review 1.review-1.2: the window arm must not require the word "usage" —
		// an untyped "5-hour limit" is the same window.
		{"untyped '5-hour limit has been reached'", Result{Stdout: `{"type":"error","error":{"message":"Your 5-hour limit has been reached","status":429}}`}, true, false, "", "5-hour"},
		// The generic phrasings on their own are still a Stop: nothing says the
		// window lifts, so there is no reset to wait for.
		{"generic 'usage limit reached' alone is still a Stop", Result{Stdout: `{"type":"error","error":{"message":"Usage limit reached. Upgrade your plan to continue.","status":429}}`}, true, true, "", ""},
		{"generic 'insufficient quota' alone is still a Stop", Result{Stdout: `{"type":"error","error":{"message":"Insufficient quota to run this request.","status":429}}`}, true, true, "", ""},
		// A generic phrasing that STATES the reset is a wait even untyped: the
		// provider named when it lifts.
		{"untyped 'usage limit reached' with a stated reset", Result{Stdout: `{"type":"error","error":{"message":"Usage limit reached. Your limit resets at 2026-10-20T15:56:48.251Z.","status":429}}`}, true, false, "2026-10-20T15:56:48.251Z", ""},
		// The wording arm, for a provider that does not type the error: an
		// N-hour/N-minute/session/daily usage limit is a rolling window whichever
		// type carries it.
		{"untyped 5-hour usage limit on stderr", Result{Stderr: "You've reached your 5-hour usage limit for your plan"}, true, false, "", "5-hour"},
		{"untyped 30-minute usage limit (error event)", Result{Stdout: `{"type":"error","error":{"message":"You have reached your 30-minute usage limit"}}`}, true, false, "", ""},
		{"untyped session usage limit (error event)", Result{Stdout: `{"type":"error","error":{"message":"You have reached your session usage limit"}}`}, true, false, "", ""},
		{"untyped daily usage limit (error event)", Result{Stdout: `{"type":"error","error":{"message":"You have reached your daily usage limit"}}`}, true, false, "", "daily"},
		// Review 1.review-1.1: the WEEKLY window is the one this task adds, and a
		// prose weekly cap must classify exactly like its siblings — a rolling
		// limit labelled weekly — instead of reading as no limit at all (and, on
		// a 429, riding the transient ladder).
		{"untyped weekly usage limit on stderr", Result{Stderr: "You've reached your weekly usage limit for your plan"}, true, false, "", "weekly"},
		{"untyped weekly usage limit without the plan phrase", Result{Stderr: "You've reached your weekly usage limit."}, true, false, "", "weekly"},
		{"untyped weekly usage limit with a 429 but no plan phrase", Result{Stdout: `{"type":"error","error":{"message":"You've reached your weekly usage limit.","status":429}}`}, true, false, "", "weekly"},
		// Review 1.review-2.2: the same rolling window with the limit word FIRST
		// ("...has been reached (5-hour window)") matches neither the window-first
		// arm nor the generic arm (which wants "usage limit reached" adjacent), so
		// before the second rolling arm it rode the transient ladder instead of a
		// supervised wait.
		{"untyped limit with the window AFTER it", Result{Stdout: `{"type":"error","error":{"message":"Your usage limit has been reached (5-hour window)","status":429}}`}, true, false, "", "5-hour"},
		// Wording-only `cap` cases with no structured usage_limit_reached body,
		// pinning opencodeRollingQuotaRe independently of opencodeStructuredUsageLimit.
		{"untyped 5-hour usage cap (no structured body)", Result{Stdout: `{"type":"error","error":{"type":"provider.rate-limit","message":"Your Nexus plan's rolling 5-hour usage cap has been reached.","status":429}}`}, true, false, "", "5-hour"},
		{"untyped weekly usage cap (no structured body)", Result{Stdout: `{"type":"error","error":{"type":"provider.rate-limit","message":"Your plan's weekly usage cap has been reached.","status":429}}`}, true, false, "", "weekly"},
		{"untyped daily usage cap (no structured body)", Result{Stderr: "Error: daily usage cap exceeded"}, true, false, "", "daily"},
		{"untyped free usage cap (no structured body)", Result{Stderr: "Error: Free usage cap reached"}, true, false, "", ""},
	})
}

func TestOpencodeDetectLimitStructuredAndScoping(t *testing.T) {
	quotaEvent := opencodeQuotaEventFixture(t)
	assertOpencodeDetectLimitCases(t, []opencodeDetectLimitCase{
		// CLA-752: the STRUCTURED window, read from the provider's response body
		// that opencode passes through verbatim. The wording deliberately names no
		// window, so only the structured path can classify these.
		{"structured weekly window at the body's top level", Result{Stdout: `{"type":"error","error":{"type":"provider.quota","message":"Your plan limit has been reached.","status":429,"response":{"body":"{\"code\":\"RATE_LIMITED\",\"message\":\"Weekly usage limit reached\",\"rateLimit\":{\"window\":\"weekly\"}}"}}}`}, true, false, "", "weekly"},
		{"structured weekly window nested under the body's error object", Result{Stdout: `{"type":"error","error":{"message":"Rate limit reached.","status":429,"response":{"body":"{\"error\":{\"code\":\"RATE_LIMITED\",\"rateLimit\":{\"window\":\"weekly\"}}}"}}}`}, true, false, "", "weekly"},
		// The window may also sit on the error object itself, not in a body —
		// opencode's own ProviderError carries a rateLimit there.
		{"structured weekly window on the error object", Result{Stdout: `{"type":"error","error":{"message":"Rate limit reached.","status":429,"code":"RATE_LIMITED","rateLimit":{"window":"weekly"}}}`}, true, false, "", "weekly"},
		{"structured daily window", Result{Stdout: `{"type":"error","error":{"type":"provider.quota","message":"Your plan limit has been reached.","status":429,"response":{"body":"{\"code\":\"RATE_LIMITED\",\"rateLimit\":{\"window\":\"daily\"}}"}}}`}, true, false, "", "daily"},
		{"structured fiveHour window with a stated reset", Result{Stdout: `{"type":"error","error":{"message":"Your plan limit has been reached. Your limit resets at 2026-10-20T15:56:48.251Z.","status":429,"response":{"body":"{\"code\":\"RATE_LIMITED\",\"rateLimit\":{\"window\":\"fiveHour\"}}"}}}`}, true, false, "2026-10-20T15:56:48.251Z", "5-hour"},
		// The older APIError shape puts the same provider body under
		// error.data.responseBody (the tool-schema-rejection capture's wrapping).
		{"structured weekly window in error.data.responseBody", Result{Stdout: `{"type":"error","error":{"name":"APIError","data":{"message":"Rate limit reached.","statusCode":429,"responseBody":"{\"error\":{\"code\":\"RATE_LIMITED\",\"rateLimit\":{\"window\":\"weekly\"}}}"}}}`}, true, false, "", "weekly"},
		// Review 1.review-1.4: a token the closed map does not know names NO
		// window. Falling through to the wording default labelled an unknown cap
		// 5-hour — a guess the map's own contract forbids — while the provider
		// plainly named a window, so the limit survives with no label.
		{"unrecognised structured window token names no window", Result{Stdout: `{"type":"error","error":{"type":"provider.quota","message":"You've reached the usage limit for your plan.","status":429,"response":{"body":"{\"code\":\"RATE_LIMITED\",\"rateLimit\":{\"window\":\"monthly\"}}"}}}`}, true, false, "", ""},
		// The documented token is matched case- and separator-insensitively: a
		// "FiveHour" variant is the same window, not an invisible cap that rides
		// the transient ladder (review 1.review-1.4).
		{"structured FiveHour variant", Result{Stdout: `{"type":"error","error":{"message":"Rate limit reached.","status":429,"response":{"body":"{\"code\":\"RATE_LIMITED\",\"rateLimit\":{\"window\":\"FiveHour\"}}"}}}`}, true, false, "", "5-hour"},
		// Review 1.review-1.5: the body's own status is a restatement, never the
		// transport. A body that says 200 must not mask the wrapper's 429 and
		// send the cap down the transient ladder.
		{"wrapper 429 outranks a body's own 200 status", Result{Stdout: `{"type":"error","error":{"message":"You've reached your plan limit.","status":429,"response":{"body":"{\"status\":200,\"code\":\"RATE_LIMITED\",\"rateLimit\":{\"window\":\"weekly\"}}"}}}`}, true, false, "", "weekly"},
		// The message-only fallback, when no body survived the wrapping at all.
		{"plan-limit wording with no body (5-hour default)", Result{Stdout: `{"type":"error","error":{"message":"You've reached the usage limit for your plan. Your limit resets at 2026-10-20T15:56:48.251Z.","status":429}}`}, true, false, "2026-10-20T15:56:48.251Z", "5-hour"},
		{"plan-limit wording that says weekly", Result{Stdout: `{"type":"error","error":{"message":"You've reached the weekly usage limit for your plan.","status":429}}`}, true, false, "", "weekly"},
		// The gate both classifiers share: a named window is a PLAN limit only on a
		// rate-limit failure (429 or RATE_LIMITED). A 5xx carrying one is not a cap
		// to wait out, and the wording alone does not make it one either.
		{"structured window on a non-rate-limit status is not a plan limit", Result{Stdout: `{"type":"error","error":{"message":"Service unavailable","status":500,"response":{"body":"{\"rateLimit\":{\"window\":\"weekly\"}}"}}}`}, false, false, "", ""},
		{"plan-limit wording without a 429 or RATE_LIMITED is not a plan limit", Result{Stdout: `{"type":"error","error":{"message":"You've reached the usage limit for your plan.","status":500}}`}, false, false, "", ""},
		// A body that names the code but no window, with no plan-limit wording, is
		// still the transient burst limit — not a plan cap.
		{"RATE_LIMITED body with no window and no plan wording", Result{Stdout: `{"type":"error","error":{"message":"Rate limit exceeded","status":429,"response":{"body":"{\"error\":{\"code\":\"RATE_LIMITED\"}}"}}}`}, false, false, "", ""},
		// The hard stop keeps winning over a structured window (settled 3).
		{"structured window never outranks a hard budget stop", Result{Stdout: `{"type":"error","error":{"type":"provider.quota","message":"You have reached your monthly usage limit","status":429,"response":{"body":"{\"code\":\"RATE_LIMITED\",\"rateLimit\":{\"window\":\"weekly\"}}"}}}`}, true, true, "", ""},
		// CLA-1024: a FREE-TIER cap is a rolling limit even when it is not typed
		// provider.quota and states no reset. Reading it as a Stop (the generic
		// "usage limit reached" arm) ends the daemon on a cap that lifts, and
		// marks the account as depleted when only the free tier is spent.
		{"free usage limit, untyped with no reset", Result{Stdout: `{"type":"error","error":{"message":"Free usage limit reached"}}`}, true, false, "", ""},
		{"free usage limit on stderr", Result{Stderr: "Error: Free usage limit reached"}, true, false, "", ""},
		{"free tier usage limit with a stated reset", Result{Stdout: `{"type":"error","error":{"message":"Free usage limit reached. Your limit resets at 2026-11-20T03:00:00Z."}}`}, true, false, "2026-11-20T03:00:00Z", ""},
		// The paid-account stops stay Stop beside it: a free-tier cap lifting says
		// nothing about an exhausted balance, a 402 or a monthly cap.
		{"insufficient account funds stays a Stop", Result{Stdout: `{"type":"error","error":{"type":"provider.quota","message":"Upstream request failed: Insufficient account funds","status":402}}`}, true, true, "", ""},
		{"free and monthly cap together is still a Stop", Result{Stdout: `{"type":"error","error":{"message":"Free usage limit reached; you have reached your monthly usage limit"}}`}, true, true, "", ""},
		// Synthetic's spent subscription, verbatim: typed provider.rate-limit like a
		// burst, no window, no reset. Its wording names the subscription, so it is a
		// usage limit (route marked, session moved on), not a retry of the refusal.
		{"subscription rate limit typed provider.rate-limit (verbatim Synthetic)", Result{Stdout: synthetic429Event}, true, false, "", ""},
		{"subscription usage limit with a stated reset", Result{Stdout: `{"type":"error","error":{"type":"provider.rate-limit","message":"You've exceeded your subscription usage limit. Your limit resets at 2026-11-20T03:00:00Z.","status":429}}`}, true, false, "2026-11-20T03:00:00Z", ""},
		{"subscription wording without a 429 or RATE_LIMITED is not a limit", Result{Stdout: `{"type":"error","error":{"message":"You've exceeded your subscription rate limits.","status":500}}`}, false, false, "", ""},
		{"burst rate limit naming no subscription stays transient", Result{Stdout: `{"type":"error","error":{"type":"provider.rate-limit","message":"Rate limit reached for requests","status":429}}`}, false, false, "", ""},
		// CLA-1070: Fireworks' Nexus plan types its rolling cap provider.rate-limit,
		// phrases it "usage cap", and states the reset structurally. It is a wait,
		// labelled by the 5-hour window, with the exact epoch reset.
		{"Fireworks Nexus 5-hour usage cap (verbatim)", Result{Stdout: fireworksNexus429Event}, true, false, "2026-12-07T03:06:52Z", "5-hour"},
		{"structured usage_limit_reached code", Result{Stdout: `{"type":"error","error":{"type":"provider.rate-limit","message":"Rate limited","status":429,"response":{"body":"{\"error\":{\"code\":\"usage_limit_reached\",\"resets_at\":1796612812}}"}}}`}, true, false, "2026-12-07T03:06:52Z", ""},
		// A plain 429 rate limit names no window: still transient, not a limit.
		{"429 is transient not the cap", Result{Stdout: `{"type":"error","error":{"data":{"statusCode":429,"isRetryable":true}}}`}, false, false, "", ""},
		{"agent narration about credits is NOT a stop", Result{Stdout: `{"type":"text","part":{"type":"text","text":"The billing note says the account is out of credits and hit its monthly limit."}}`}, false, false, "", ""},
		// CLA-258 scoping: the quota sentence in assistant TEXT is narration, not a
		// provider diagnostic.
		{"quota sentence in assistant text is NOT a limit", Result{Stdout: `{"type":"text","part":{"type":"text","text":"You've reached your 5-hour usage limit for your plan. Your limit resets at 2026-10-20T15:56:48.251Z."}}`}, false, false, "", ""},
		// CLA-700: an error event the session RECOVERED from classifies nothing.
		// The same event followed by a further typed event is a session that
		// carried on, so there is no limit to wait out.
		{"quota event recovered by a later step is NOT a limit", Result{Stdout: quotaEvent + "\n" + `{"type":"step_start","part":{"type":"step-start"}}`}, false, false, "", ""},
		{"clean run", Result{Stdout: opencodeStream}, false, false, "", ""},
	})
}

// TestOpencodeDetectLimitReadsTheCapturedProviderBody pins WHAT SURVIVES
// opencode's error wrapping, using the real 2026-10-20 capture rather than a
// hand-built event (CLA-752): opencode lifts the provider's message and status
// onto `error` and passes its raw body through, as a JSON STRING, under
// `error.response.body`. That string is never re-parsed by opencode — the
// provider's `code` survives inside it verbatim — so the adapter has to decode
// it to see a structured `rateLimit.window` at all.
//
// The captured 5-hour body carried the code but no window, which is why the
// window is still resolved from the wording: the structured field is evidence
// when present, not a requirement.
func TestOpencodeDetectLimitReadsTheCapturedProviderBody(t *testing.T) {
	event := opencodeQuotaEventFixture(t)

	facts := opencodeErrorFactsOf(Result{Stdout: event})
	if facts.Status != 429 {
		t.Errorf("facts.Status = %d, want 429 — error.status is lifted by the wrapper", facts.Status)
	}
	if facts.Code != "RATE_LIMITED" {
		t.Errorf("facts.Code = %q, want RATE_LIMITED — the provider body survives inside error.response.body", facts.Code)
	}
	if facts.Window != "" {
		t.Errorf("facts.Window = %q, want empty — the captured body named no rateLimit.window", facts.Window)
	}

	lim := (opencode{}).DetectLimit(Result{Stdout: event})
	if !lim.Limited || lim.Stop {
		t.Fatalf("DetectLimit = %+v, want a waitable limit", lim)
	}
	if lim.Window != "5-hour" {
		t.Errorf("Window = %q, want 5-hour (the wording fallback)", lim.Window)
	}
	if got := lim.ResetAt.UTC().Format(time.RFC3339Nano); got != "2026-10-20T15:56:48.251Z" {
		t.Errorf("ResetAt = %s, want the reset the message states", got)
	}
}

// TestOpencodeErrorFactsOf pins the STRUCTURAL read: which envelopes carry the
// provider's code/window, that a JSON-string body is decoded at all, and that a
// stream with no terminal error event — or a body that is not JSON — yields no
// facts rather than a guess.
func TestOpencodeErrorFactsOf(t *testing.T) {
	tests := []struct {
		name       string
		stdout     string
		wantStatus int
		wantCode   string
		wantWindow string
	}{
		{
			// The 2.0.32 shape: error.status + error.response.body (a JSON string).
			name:       "response.body string is decoded",
			stdout:     `{"type":"error","error":{"message":"Rate limit","status":429,"response":{"body":"{\"error\":{\"code\":\"RATE_LIMITED\",\"rateLimit\":{\"window\":\"weekly\"}}}"}}}`,
			wantStatus: 429, wantCode: "RATE_LIMITED", wantWindow: "weekly",
		},
		{
			// The older APIError shape: error.data.statusCode + error.data.responseBody.
			name:       "data.responseBody string is decoded",
			stdout:     `{"type":"error","error":{"name":"APIError","data":{"statusCode":429,"responseBody":"{\"error\":{\"code\":\"RATE_LIMITED\",\"rateLimit\":{\"window\":\"daily\"}}}"}}}`,
			wantStatus: 429, wantCode: "RATE_LIMITED", wantWindow: "daily",
		},
		{
			// A body that is not JSON is not facts: the envelope still supplies
			// the status, and the wording arms classify from the text.
			name:       "non-JSON body yields no body facts",
			stdout:     `{"type":"error","error":{"message":"Rate limit","status":429,"response":{"body":"<html>429</html>"}}}`,
			wantStatus: 429,
		},
		{
			// A recovered error event is not the stream's ending, so it carries
			// no facts at all (CLA-700).
			name:   "recovered error event carries no facts",
			stdout: `{"type":"error","error":{"response":{"body":"{\"code\":\"RATE_LIMITED\"}"}}}` + "\n" + `{"type":"step_start","part":{"type":"step-start"}}`,
		},
		{
			// Review 1.review-1.5: the body's own status is a restatement, so a
			// provider envelope carrying status:200 must not mask the wrapper's
			// 429. Code and window still come from the body.
			name:       "wrapper status outranks a body status",
			stdout:     `{"type":"error","error":{"message":"Rate limit","status":429,"response":{"body":"{\"status\":200,\"code\":\"RATE_LIMITED\",\"rateLimit\":{\"window\":\"weekly\"}}"}}}`,
			wantStatus: 429, wantCode: "RATE_LIMITED", wantWindow: "weekly",
		},
		{
			// A body status outside the HTTP range is not a status at all (review
			// 1.review-1.5).
			name:   "body status outside the HTTP range is ignored",
			stdout: `{"type":"error","error":{"message":"Rate limit","response":{"body":"{\"status\":7}"}}}`,
		},
		{name: "clean stream", stdout: opencodeStream},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := opencodeErrorFactsOf(Result{Stdout: tc.stdout})
			if got.Status != tc.wantStatus {
				t.Errorf("Status = %d, want %d", got.Status, tc.wantStatus)
			}
			if got.Code != tc.wantCode {
				t.Errorf("Code = %q, want %q", got.Code, tc.wantCode)
			}
			if got.Window != tc.wantWindow {
				t.Errorf("Window = %q, want %q", got.Window, tc.wantWindow)
			}
		})
	}
}

// Review 1.review-2.2: a provider that states its window by DURATION states the
// same thing as an absolute instant — when the limit lifts — so it classifies as
// a wait, not as the generic arm's hard stop.
func TestOpencodeDetectLimitRelativeReset(t *testing.T) {
	got := (opencode{}).DetectLimit(Result{Stdout: `{"type":"error","error":{"message":"Usage limit reached. Resets in 4 hours.","status":429}}`})
	if !got.Limited {
		t.Fatal("Limited = false, want the rolling window to be a limit")
	}
	if got.Stop {
		t.Error("Stop = true — a message that says when it lifts is a wait, not a top-up")
	}
	if d := time.Until(got.ResetAt); d < 4*time.Hour-time.Minute || d > 4*time.Hour {
		t.Errorf("ResetAt = %v (%v away), want ~4h from now", got.ResetAt, d)
	}
}

// parseOpencodeResetAt resolves both forms a provider states its window in: an
// absolute RFC3339 instant, and a duration relative to the drain's now
// ("resets in 4 hours"). The relative form was the gap review 1.review-2.2
// found: the wording says when it lifts, but only the absolute form parsed, so
// the generic arm turned the wait into a hard budget stop.
func TestParseOpencodeResetAt(t *testing.T) {
	now := time.Date(2026, 10, 21, 10, 0, 0, 0, time.UTC)
	tests := []struct {
		name string
		msg  string
		want time.Time
	}{
		{"absolute RFC3339 instant", "Your limit resets at 2026-10-21T15:56:48.251Z", time.Date(2026, 10, 21, 15, 56, 48, 251000000, time.UTC)},
		{"relative hours", "Usage limit reached. Resets in 4 hours.", now.Add(4 * time.Hour)},
		{"relative singular hour", "reset in 1 hour", now.Add(time.Hour)},
		{"relative short hours", "resets in 5h", now.Add(5 * time.Hour)},
		{"relative minutes", "Your limit reset in 45m", now.Add(45 * time.Minute)},
		{"relative minutes spelled out", "resets in 30 minutes", now.Add(30 * time.Minute)},
		// Fireworks states a calendar instant in prose beside its structured fields.
		{"calendar prose instant", "Your Nexus plan's rolling 5-hour usage cap has been reached. It resets on December 7, 2026 at 3:06 AM UTC.", time.Date(2026, 12, 7, 3, 6, 0, 0, time.UTC)},
		{"calendar prose with an unknown zone is not a reset", "It resets on December 7, 2026 at 3:06 AM PST.", time.Time{}},
		{"nothing stated", "Usage limit reached.", time.Time{}},
		{"a zero window is not a reset", "resets in 0 minutes", time.Time{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseOpencodeResetAt(tc.msg, now); !got.Equal(tc.want) {
				t.Errorf("parseOpencodeResetAt(%q) = %v, want %v", tc.msg, got, tc.want)
			}
		})
	}
}

// TestOpencodeNamedWindow pins the wording arm's label — and its SCOPE (review
// 1.review-1.6): the window word only counts inside the limit statement, so the
// rest of the diagnostic text (the error envelope, the provider's raw body, a
// session id) cannot relabel the cap.
func TestOpencodeNamedWindow(t *testing.T) {
	tests := []struct {
		name string
		text string
		want string
	}{
		{"weekly before the limit word", "You've reached your weekly usage limit", "weekly"},
		{"daily after the limit word", "Your usage limit has been reached (daily window)", "daily"},
		{"5-hour before the limit word", "You've reached your 5-hour limit", "5-hour"},
		{"5 hour spelled out", "Your 5 hour usage limit has been reached", "5-hour"},
		{"5-hour usage cap (Fireworks wording)", "Your Nexus plan's rolling 5-hour usage cap has been reached", "5-hour"},
		{"a duration that is not a plan window", "You have reached your 30-minute usage limit", ""},
		{"session is not a plan window", "You have reached your session usage limit", ""},
		{"a stray window word outside the limit statement", `{"type":"error","error":{"message":"Rate limit reached.","session":"weekly-report"}}`, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := opencodeNamedWindow(tc.text); got != tc.want {
				t.Errorf("opencodeNamedWindow(%q) = %q, want %q", tc.text, got, tc.want)
			}
		})
	}
}
