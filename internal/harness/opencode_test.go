package harness

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// opencodeParsed runs a stdout stream through exactly the machinery Invoke uses —
// the lineSink that splits it into whole lines, and the incremental parser that
// sums usage as the steps arrive. Production parses live rather than walking a
// saved copy of stdout, because the retained copy is now capped (CLA-262).
func opencodeParsed(stdout string) Result {
	return opencodeParsedFrom(Invocation{}, io.Discard, stdout)
}

// opencodeParsedFrom is the same, for the cases that need the Invocation the
// session started from (a resumed phase's seeded claim) or the console a claim
// diagnostic is written to. It builds the parser through the SAME constructor
// Invoke uses, so deleting the seed there turns these red rather than leaving the
// suite green.
func opencodeParsedFrom(in Invocation, console io.Writer, stdout string) Result {
	p := newOpencodeParse(in, console)
	sink := newLineSink(p.line)
	_, _ = io.WriteString(sink, stdout)
	sink.Flush()

	var res Result
	p.finish(&res)
	return res
}

// A representative single-turn `opencode run --format json` stream, captured from
// opencode 1.18.2. One step: a step-start, the final text part, and a step-finish
// carrying that step's tokens/cost. The parser is defensive, so a non-JSON line is
// interleaved to prove it is skipped.
const opencodeStream = `{"type":"step_start","sessionID":"ses_1","part":{"type":"step-start","messageID":"msg_1"}}
not json, should be skipped
{"type":"text","sessionID":"ses_1","part":{"type":"text","text":"Backlog drained.","time":{"start":1,"end":2}}}
{"type":"step_finish","sessionID":"ses_1","part":{"type":"step-finish","reason":"stop","tokens":{"total":18909,"input":3,"output":4,"reasoning":0,"cache":{"write":18902,"read":0}},"cost":0.0236505}}`

func TestOpencodeParse(t *testing.T) {
	res := opencodeParsed(opencodeStream)

	if res.FinalMessage != "Backlog drained." {
		t.Errorf("FinalMessage = %q, want %q", res.FinalMessage, "Backlog drained.")
	}
	// The single step-finish reports total=18909 (it already folds in cache).
	if want := 18909; res.Tokens != want {
		t.Errorf("Tokens = %d, want %d", res.Tokens, want)
	}
	if res.CostUSD != 0.0236505 {
		t.Errorf("CostUSD = %v, want %v", res.CostUSD, 0.0236505)
	}
}

// A multi-turn drain emits several step-finish parts (one per turn) and an
// intermediate text part before the final one. Tokens SUM across turns; the final
// message is the LAST text part.
func TestOpencodeParse_multiStep(t *testing.T) {
	const stream = `{"type":"text","part":{"type":"text","text":"Working on it..."}}
{"type":"step_finish","part":{"type":"step-finish","tokens":{"total":100,"input":40,"output":10,"reasoning":0,"cache":{"write":50,"read":0}},"cost":0.01}}
{"type":"text","part":{"type":"text","text":"Done: opened PR #7."}}
{"type":"step_finish","part":{"type":"step-finish","tokens":{"total":200,"input":80,"output":20,"reasoning":0,"cache":{"write":100,"read":0}},"cost":0.02}}`
	res := opencodeParsed(stream)

	if res.FinalMessage != "Done: opened PR #7." {
		t.Errorf("FinalMessage = %q, want the last text part", res.FinalMessage)
	}
	if want := 100 + 200; res.Tokens != want {
		t.Errorf("Tokens = %d, want %d (summed across steps)", res.Tokens, want)
	}
	if res.CostUSD != 0.03 {
		t.Errorf("CostUSD = %v, want 0.03 (summed across steps)", res.CostUSD)
	}
}

// A step-finish that carries cost but no tokens block must still contribute its
// cost to the budget total (the two fields are independent siblings).
func TestOpencodeParse_costOnlyStep(t *testing.T) {
	const stream = `{"type":"text","part":{"type":"text","text":"ok"}}
{"type":"step_finish","part":{"type":"step-finish","cost":0.05}}`
	res := opencodeParsed(stream)
	if res.CostUSD != 0.05 {
		t.Errorf("CostUSD = %v, want 0.05 (cost counted without a tokens block)", res.CostUSD)
	}
	if res.Tokens != 0 {
		t.Errorf("Tokens = %d, want 0", res.Tokens)
	}
}

func TestOpencodeParse_empty(t *testing.T) {
	res := opencodeParsed("")
	if res.FinalMessage != "" || res.Tokens != 0 {
		t.Errorf("empty stream: got msg=%q tokens=%d, want empty/0", res.FinalMessage, res.Tokens)
	}
}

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
	// With no structured field, the prose is still read.
	if got, want := opencodeStatedReset(opencodeErrorFacts{}, "It resets on December 7, 2026 at 3:06 AM UTC.", now), time.Date(2026, 12, 7, 3, 6, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("opencodeStatedReset(calendar prose) = %v, want %v", got, want)
	}
}

func TestOpencodeDetectLimit(t *testing.T) {
	// DetectLimit recognizes two shapes, and Stop is what separates them: a HARD
	// budget/credit exhaustion (Stop — no reset to wait for) and a ROLLING
	// subscription quota that states a window (wait-and-poll). Both scan only the
	// harness's own diagnostics (an error event, or stderr) — never the agent's
	// narration.
	quotaEvent := opencodeQuotaEventFixture(t)
	cases := []struct {
		name       string
		res        Result
		want       bool
		wantStop   bool
		wantReset  string // RFC3339; empty means the zero time
		wantWindow string // the labelled usage window, empty when none was named
	}{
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
		// monthly cap is not a window to wait out (settled 2).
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
	}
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

// IsTransient must scan only the harness-level diagnostic text (opencodeErrorText:
// stderr + {"type":"error"} events), NOT the agent's own {"type":"text"} narration.
// So real provider/transport/stream errors — whether they arrive as an error event
// or on stderr — trip it, but a session that merely *discusses* a rate limit before
// exiting non-zero does not. Since CLA-381 there is ALSO a usage-gated heuristic:
// an unknown exit 1 AFTER reported usage is retryable, because a session that
// already reported usage evidently authenticated and started doing paid work,
// while one that reported nothing is the config/auth signature and stays a stop.
// A NAMED stop (opencodeBudgetRe, opencodeRollingQuotaRe, opencodeFatalRe) beats
// both scans, so the heuristic cannot launder an exhausted account, a rolling
// quota window, or a revoked key into a retry.
// Cases mark where the signal lives (stdout error event vs. stderr) to match how
// opencode actually emits it.
func TestOpencodeIsTransient(t *testing.T) {
	cases := []struct {
		name string
		res  Result
		want bool
	}{
		{"429 error event", Result{Stdout: `{"type":"error","error":{"data":{"statusCode":429}}}`}, true},
		{"503 error event", Result{Stdout: `{"type":"error","error":{"data":{"statusCode":503}}}`}, true},
		{"isRetryable flag", Result{Stdout: `{"type":"error","error":{"data":{"statusCode":529,"isRetryable":true}}}`}, true},
		{"too many requests on stderr", Result{Stderr: "Error: 429 Too Many Requests"}, true},
		{"connection blip on stderr", Result{Stderr: "fetch failed"}, true},
		{"overloaded on stderr", Result{Stderr: "provider overloaded"}, true},
		// CLA-381: a stream drop arrives as a bare, untyped error event
		// ({"type":"error","error":{"type":"unknown","message":"Transport"}}). The
		// `transport` arm catches it by pattern, so it is retryable even with no
		// usage to lean on; both the event and stderr shapes are pinned.
		{"transport stream drop (error event)", Result{ExitCode: 1, Stdout: `{"type":"error","error":{"type":"unknown","message":"Transport"}}`}, true},
		{"transport blip on stderr", Result{ExitCode: 1, Stderr: "opencode: transport error: connection to provider lost"}, true},
		{"stream closed on stderr", Result{ExitCode: 1, Stderr: "opencode: stream closed: provider ended the response early"}, true},
		// CLA-381 fallback: an unknown exit 1 AFTER reported usage is retryable —
		// the session evidently authenticated and started doing paid work, so an
		// unrecognised failure is a version-shaped blip no pattern has seen, not a
		// config/auth refusal (those fail before any usage is reported).
		{"unknown exit-1 after reported usage leans retryable", Result{ExitCode: 1, UsageReported: true, Stderr: "opencode: some failure text no pattern recognises"}, true},
		// The non-retryable side of the same coin: the same unknown exit 1 with NO
		// usage is the config/auth signature (nothing reported means the session
		// never got going), and a typed auth failure stays a stop.
		{"unknown exit-1 with NO usage stays non-retryable", Result{ExitCode: 1, Stdout: `{"type":"error","error":{"type":"config","message":"bad token"}}`}, false},
		{"auth failure is NOT transient", Result{ExitCode: 1, Stderr: "Error: authentication failed - invalid api key"}, false},
		// The named stops, in the shape they REALLY arrive in. Each of these used
		// to pass only because ExitCode was 0 and UsageReported false, so the
		// heuristic's guard was unmet — the classifier was never asked the
		// question the case name claims it answers. A 402 or a revoked key
		// typically lands mid-session, AFTER paid steps, so that is how they are
		// pinned now, and opencodeFatalRe/opencodeBudgetRe are what make them hold.
		{"402 after usage is still NOT transient", Result{ExitCode: 1, UsageReported: true, Stdout: `{"type":"error","error":{"data":{"statusCode":402,"isRetryable":false}}}`}, false},
		{"budget exhaustion after usage is still NOT transient", Result{ExitCode: 1, UsageReported: true, Stderr: "Your account is out of credits"}, false},
		{"auth failure after usage is still NOT transient", Result{ExitCode: 1, UsageReported: true, Stderr: "Error: authentication failed - invalid api key"}, false},
		// Review 1.review-2.2: a rolling window named AFTER the limit word is
		// still a limit the loop WAITS out, never a blip it retries — the same
		// opencodeRollingQuotaRe arm that makes DetectLimit waitable also has to
		// keep this off the backoff ladder.
		{"a rolling window after the limit word is NOT transient", Result{ExitCode: 1, UsageReported: true, Stdout: `{"type":"error","error":{"message":"Your usage limit has been reached (5-hour window)","status":429}}`}, false},
		{"a key revoked mid-session is NOT transient", Result{ExitCode: 1, UsageReported: true, Stdout: `{"type":"error","error":{"data":{"statusCode":401}}}`}, false},
		// The bare-word `transport` regression. stderr carries text this adapter
		// did not author, and the MCP SDK's class names all end in `Transport` —
		// so a dead or misconfigured MCP server (a CONFIG fault that must stop the
		// run) produces a Node stack trace full of the word. An unanchored arm
		// read that as a provider blip and retried it; these pin that it does not.
		{"MCP transport class in a stack trace is NOT transient", Result{ExitCode: 1, Stderr: "Error: MCP server \"clankerbar\" failed to start\n    at StdioClientTransport.start (/x/node_modules/@modelcontextprotocol/sdk/dist/client/stdio.js:88:19)"}, false},
		{"gRPC transport auth handshake is NOT transient", Result{ExitCode: 1, UsageReported: true, Stderr: "rpc error: code = Unavailable desc = transport: authentication handshake failed: x509: certificate signed by unknown authority"}, false},
		// This one is non-transient by falling through BOTH scans rather than by
		// matching the fatal one - there is no `error:` prefix and no JSON status
		// field for it to anchor on. That is the honest outcome and it is pinned
		// here deliberately: the property under test is that the word `Transport`
		// alone no longer buys a retry, not that every 401-shaped string is named.
		// With usage reported this becomes a BOUNDED guess, which is the designed
		// answer for text nothing recognises.
		{"an http2 transport GOAWAY carrying a 401 is NOT transient", Result{ExitCode: 1, Stderr: "http2: Transport received Server's graceful shutdown GOAWAY; 401 Unauthorized"}, false},
		// The fatal scan runs FIRST and therefore vetoes even a recognised blip, so
		// it is anchored for the mirror-image reason the transport arm is: stderr
		// carries text this adapter did not author in the STOP direction too. An
		// unanchored fatal word turned a plain rate limit into a night-long outage
		// because something unrelated upstream had logged a 403.
		{"a WARN mentioning 403 does not veto a real 429", Result{ExitCode: 1, UsageReported: true, Stderr: "WARN mcp: github server replied 403 Forbidden (rate limited); continuing without it\nError: 429 Too Many Requests"}, true},
		{"an INFO mentioning 401 does not veto a real stream drop", Result{ExitCode: 1, UsageReported: true, Stderr: "INFO auth: refreshing token after 401 Unauthorized\nError: stream closed unexpectedly"}, true},
		// gRPC's commonest transient phrasing, and a stream drop shape the anchored
		// arms would otherwise have to guess at.
		{"transport is closing", Result{ExitCode: 1, Stderr: "rpc error: code = Unavailable desc = transport is closing"}, true},
		// CLA-877: the adapter pins a provider chunkTimeout, so a hung stream now
		// ends as a provider.transport event rather than silence. A provider that
		// stops sending mid-answer is a blip to ride out, not a config stop.
		{"provider chunk timeout is transient", Result{ExitCode: 1, Stdout: `{"type":"error","error":{"type":"provider.transport","message":"timed out waiting for response data","status":200}}`}, true},
		{"SSE read timeout on stderr is transient", Result{ExitCode: 1, Stderr: "Error: SSE read timed out"}, true},
		{"stream disconnected", Result{ExitCode: 1, Stderr: "opencode: stream disconnected before the final event"}, true},
		// The driver's OWN permission policy fails closed, so opencode refuses tools
		// on every run by design - and if those refusals read as a fatal stop, our
		// policy would be manufacturing the text that ends our own runs. Two things
		// prevent it, and this pins the one that is a property of the words: opencode
		// phrases its refusal "The user rejected permission to use this specific tool
		// call" (verified against the shipped 1.18.18 binary), which matches no arm
		// here. The other is structural - a refusal is delivered to the MODEL as a
		// tool result, and opencodeErrorText reads only stderr and typed error
		// events, so it never reaches this scan at all.
		{"opencode's own permission refusal is not read as a fatal stop", Result{ExitCode: 1, UsageReported: true, Stderr: "The user rejected permission to use this specific tool call."}, true},
		// Regression for finding #2: an assistant text part mentioning a rate limit
		// must NOT be read as a transient error — only opencodeErrorText is scanned.
		{"assistant narration mentioning a rate limit does NOT trip", Result{Stdout: `{"type":"text","text":"Earlier I hit a rate limit and connection error, so I paused before retrying."}`}, false},
		// CLA-736: a rolling 5-hour quota is NOT a blip to retry at 30s/1m/2m. It
		// carries a 429, so the status arm below would call it transient; the
		// rolling-quota arm vetoes that, and the loop's DetectLimit branch is what
		// actually waits the window out.
		{"rolling 5-hour quota is NOT transient", Result{ExitCode: 1, UsageReported: true, Stdout: opencodeQuotaEventFixture(t)}, false},
		// CLA-1070: Fireworks' Nexus cap arrives typed provider.rate-limit — the
		// status arm alone would call it a retryable burst. The provider body's
		// usage_limit_reached and the 5-hour usage cap wording must both veto it.
		{"Fireworks Nexus 5-hour usage cap is NOT transient", Result{ExitCode: 1, UsageReported: true, Stdout: fireworksNexus429Event}, false},
		{"structured usage_limit_reached body is NOT transient", Result{ExitCode: 1, UsageReported: true, Stdout: `{"type":"error","error":{"type":"provider.rate-limit","message":"Rate limited","status":429,"response":{"body":"{\"error\":{\"code\":\"usage_limit_reached\"}}"}}}`}, false},
		// Review 1.review-1.2: a plan cap whose only signal is the STRUCTURED
		// window in the provider's body is a limit the loop WAITS out. DetectLimit
		// says so from the same window arm; this classifier must agree, or a
		// caller that asks IsTransient alone retries a weekly cap as a burst.
		{"structured weekly body is NOT transient", Result{ExitCode: 1, UsageReported: true, Stdout: `{"type":"error","error":{"message":"Rate limit reached.","status":429,"response":{"body":"{\"code\":\"RATE_LIMITED\",\"rateLimit\":{\"window\":\"weekly\"}}"}}}`}, false},
		{"clean run", Result{Stdout: opencodeStream}, false},
		// CLA-700, the 2026-10-19 incidents: an error event the session RECOVERED
		// from classifies nothing. 2.x emits provider.invalid-output, retries the
		// request itself and finishes the turn, but still exits 1 — so before this
		// the whole delivered session read as a transient failure and its phase was
		// abandoned mid-sequence. The rule is positional: only a stream that ENDS on
		// the error event is a failure.
		{"recovered error event followed by a step is NOT transient", recoveredFixture(t, opencodeRecoveredErrorStream(t)), false},
		{"recovered error event followed by a final answer is NOT transient", recoveredFixture(t, opencodeRecoveredAnswerStream(t)), false},
		{"a recovered error does not hide a TERMINAL one", Result{ExitCode: 1, UsageReported: true, Stdout: opencodeRecoveredErrorStream(t) + "\n" + `{"type":"error","error":{"data":{"statusCode":503}}}`}, true},
		// The mirror: the same error text the incident hit, as the LAST event, is
		// still a transient failure — recovery is what changed, not the wording.
		{"a terminal invalid-output event is still transient", Result{ExitCode: 1, UsageReported: true, Stdout: `{"type":"step_start"}
{"type":"error","error":{"type":"provider.invalid-output","message":"OpenAI Chat stream ended without finish_reason","status":200}}`}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := (opencode{}).IsTransient(tc.res); got != tc.want {
				t.Errorf("IsTransient = %v, want %v", got, tc.want)
			}
			// The heuristic reporter must never disagree with the verdict it is
			// reporting on: it says HOW IsTransient said yes, so it cannot say yes
			// where IsTransient said no. Checked on every case rather than in its
			// own table, because the pairing is what the loop's bound relies on -
			// a heuristic retry that reports itself as a pattern match is an
			// unbounded ladder again.
			if !tc.want && (opencode{}).IsUnclassifiedTransient(tc.res) {
				t.Errorf("IsUnclassifiedTransient = true on a result IsTransient rejected")
			}
		})
	}
}

// opencodeRecoveredErrorStream and opencodeRecoveredAnswerStream are the same
// 2026-10-19 stream (CLA-700), captured verbatim in
// testdata/opencode-recovered-provider-error.jsonl: a session whose first turn
// ends with `provider.invalid-output` / "OpenAI Chat stream ended without
// finish_reason" (status 200, anomalyco/opencode#43622), which 2.x then RETRIES
// itself and completes — a second step_start and a final text part follow the
// error. Read from disk rather than inlined so the fixture stays the captured
// bytes.
func opencodeRecoveredErrorStream(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "opencode-recovered-provider-error.jsonl"))
	if err != nil {
		t.Fatalf("reading the 2026-10-19 recovered-provider-error fixture: %v", err)
	}
	return strings.TrimRight(string(b), "\n")
}

// opencodeRecoveredAnswerStream is the same capture with everything before the
// recovered turn dropped: the error, then the retry's step and its final answer.
func opencodeRecoveredAnswerStream(t *testing.T) string {
	t.Helper()
	lines := strings.Split(opencodeRecoveredErrorStream(t), "\n")
	if len(lines) != 5 {
		t.Fatalf("fixture carries %d events, want 5 (2 before the error, the error, 2 after)", len(lines))
	}
	return strings.Join(lines[2:], "\n")
}

// recoveredFixture is a 2026-10-19 (CLA-700) stream shaped the way the ADAPTER
// hands it to a classifier: parsed, non-zero exit, usage reported — the arm of
// IsTransient's heuristic that would otherwise fire on the raw exit status.
func recoveredFixture(t *testing.T, stdout string) Result {
	t.Helper()
	res := opencodeParsedFrom(Invocation{}, io.Discard, stdout)
	res.ExitCode = 1
	res.UsageReported = true
	return res
}

// TestOpencodeRecoveredProviderErrorDoesNotClassifyTheSession is the CLA-700 rule
// at the adapter: the 2026-10-19 stream's error event is followed by the retry's
// own steps and final answer, so the session RECOVERED and none of the
// classifiers may read it as a failure. IsTransient is the one that actually
// stranded two delivered phases (opencodeTransientRe's `stream ... ended` arm
// matched the recovered event, and once the event is out of the scan the
// usage-gated heuristic had to be closed too — exit 1 plus reported usage is
// exactly the shape it retries).
func TestOpencodeRecoveredProviderErrorDoesNotClassifyTheSession(t *testing.T) {
	// Through the PARSER, not hand-built: the marker the classifiers read is the
	// parser's own output, and a Result assembled by hand would not prove it is
	// written.
	res := opencodeParsedFrom(Invocation{}, io.Discard, opencodeRecoveredErrorStream(t))
	res.ExitCode = 1 // the status opencode 2.0.32 really exits with (probe + conformance suite)
	// The session export reports the turn's usage on any real run of this shape,
	// which is what arms the CLA-381 heuristic the classifiers below must not take.
	res.UsageReported = true

	if got := RecoveredErrors(res); got != 1 {
		t.Fatalf("RecoveredErrors = %d, want 1 — the parser did not record the recovered error event (Raw: %v)", got, res.Raw)
	}
	if res.FinalMessage != "OK" {
		t.Errorf("FinalMessage = %q, want OK — the recovered turn's answer is the session's final message", res.FinalMessage)
	}
	if (opencode{}).IsTransient(res) {
		t.Errorf("IsTransient = true for a session that recovered from its error event; diagnostic = %q", (opencode{}).Diagnostic(res))
	}
	if (opencode{}).IsUnclassifiedTransient(res) {
		t.Error("IsUnclassifiedTransient = true: the heuristic retried an exit status the harness's own recovery explains")
	}
	if (opencode{}).DetectLimit(res).Limited {
		t.Error("DetectLimit fired on a recovered invalid-output event")
	}
	// The diagnosis is NOT the classification: opencodeErrorText (what IsTransient
	// and Diagnostic share) carries no text for a recovered event, and the Raw
	// diagnostic key still records what the stream saw. The two are deliberately
	// different questions — "what did the session take?" vs "how did it end?".
	if got := (opencode{}).Diagnostic(res); strings.Contains(got, "invalid-output") {
		t.Errorf("Diagnostic quotes a recovered error event as if it were the failure: %q", got)
	}
	if got := res.Raw[OpencodeErrorTypeKey]; got != "provider.invalid-output" {
		t.Errorf("opencode_error_type = %v, want the stream's error event recorded for diagnostics", got)
	}
	// And the terminal-error side is unchanged: a stream that ENDS on the same
	// event is still a transient failure nothing about this fix softens.
	terminal := opencodeParsedFrom(Invocation{}, io.Discard, strings.Split(opencodeRecoveredErrorStream(t), "\n")[2])
	if (opencode{}).IsTransient(terminal) {
		t.Errorf("a stream that ends ON the invalid-output event must stay transient; diagnostic = %q", (opencode{}).Diagnostic(terminal))
	}
	if RecoveredErrors(terminal) != 0 {
		t.Errorf("RecoveredErrors = %d for a stream that ended on its error, want 0", RecoveredErrors(terminal))
	}
}

// opencode 2.2.7 reports the #43622 recovery as a `retry` event (captured from
// the conformance suite, 2026-11-13) and exits 0. A later non-zero exit must
// still read as recovered, and a stream that stops on the retry must not.
func TestOpencodeRetryEventCountsAsRecovered(t *testing.T) {
	stream := strings.Join([]string{
		`{"type":"step_start","timestamp":1,"sessionID":"ses_x","part":{"id":"p1","sessionID":"ses_x","messageID":"m1","type":"step-start"}}`,
		`{"type":"text","timestamp":2,"sessionID":"ses_x","part":{"id":"p2","sessionID":"ses_x","messageID":"m1","type":"text","text":"OK","time":{"start":1,"end":2}}}`,
		`{"type":"retry","timestamp":3,"sessionID":"ses_x","messageID":"m1","attempt":2,"nextRetryAt":4,"error":{"type":"provider.invalid-output","message":"OpenAI Chat stream ended without finish_reason","status":200}}`,
		`{"type":"step_start","timestamp":5,"sessionID":"ses_x","part":{"id":"p3","sessionID":"ses_x","messageID":"m2","type":"step-start"}}`,
		`{"type":"text","timestamp":6,"sessionID":"ses_x","part":{"id":"p4","sessionID":"ses_x","messageID":"m2","type":"text","text":"OK","time":{"start":5,"end":6}}}`,
		`{"type":"step_finish","timestamp":7,"sessionID":"ses_x","part":{"id":"p5","sessionID":"ses_x","messageID":"m2","type":"step-finish","reason":"stop","cost":0.01,"tokens":{"input":10,"output":2,"reasoning":0,"cache":{"read":0,"write":0}}}}`,
	}, "\n")
	res := recoveredFixture(t, stream)
	if got := RecoveredErrors(res); got != 1 {
		t.Fatalf("RecoveredErrors = %d, want 1 for a retry event followed by the retried turn (Raw: %v)", got, res.Raw)
	}
	if (opencode{}).IsTransient(res) || (opencode{}).IsUnclassifiedTransient(res) {
		t.Errorf("a recovered retry stream with exit 1 classified transient; diagnostic = %q", (opencode{}).Diagnostic(res))
	}
	stopped := recoveredFixture(t, strings.Join(strings.Split(stream, "\n")[:3], "\n"))
	if got := RecoveredErrors(stopped); got != 0 {
		t.Errorf("RecoveredErrors = %d for a stream that stopped on its retry event, want 0", got)
	}
}

// opencodeToolSchemaRejection returns the REAL 2026-08-19 rejection fixture:
// three `{"type":"error"}` APIError events, one per iteration log (16:42 /
// 16:52 / 16:54 local), captured verbatim — the source of anomalyco/opencode
// #43374. Built from the logs rather than hand-written, per the task.
func opencodeToolSchemaRejection(t *testing.T) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "opencode-tool-schema-rejection.jsonl"))
	if err != nil {
		t.Fatalf("reading the 2026-08-19 tool-schema rejection fixture: %v", err)
	}
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("fixture carries %d events, want 3 (one per 2026-08-19 log)", len(lines))
	}
	return lines
}

// The Console Go tool-schema rejection family (`unsupported_tool_schema` /
// `tool_count_limit`, anomalyco/opencode#43374 and #43378) is classified as
// TRANSIENT — the deliberate choice made for CLA-398, not a default: the
// gateway's enforcement is inconsistent (the same catalog accepted and refused
// seconds apart in #43374), so the identical retry often succeeds, which is
// exactly what the transient path does. The three stdout cases are the REAL
// 2026-08-19 events from the iteration logs; the stderr case is the same
// provider message arriving as plain text; and the assistant-text case pins the
// scoping rule IsTransient already documents — only opencodeErrorText (stderr +
// typed error events) is scanned, so a session that merely QUOTES the family in
// its narration is not classified as dead.
func TestOpencodeToolSchemaRejectionFamilyIsTransient(t *testing.T) {
	real := opencodeToolSchemaRejection(t)
	cases := []struct {
		name string
		res  Result
		want bool
	}{
		{"real 2026-08-19 event, 16:42 log", Result{Stdout: real[0]}, true},
		{"real 2026-08-19 event, 16:52 log", Result{Stdout: real[1]}, true},
		{"real 2026-08-19 event, 16:54 log", Result{Stdout: real[2]}, true},
		// The same provider message as plain stderr text.
		{"rejection on stderr", Result{Stderr: "Error from provider (Console Go): Upstream request failed: [unsupported_tool_schema] The tool schema is not supported (tool_count_limit)."}, true},
		// The scoping rule: assistant text merely quoting the family must NOT be
		// classified. The 2026-08-20 logs carried exactly this shape — agents
		// reading CLA-390's task body, which quotes the strings.
		{"assistant text quoting the family is NOT classified", Result{Stdout: `{"type":"text","text":"Earlier I hit an unsupported_tool_schema (tool_count_limit) rejection, so I retried."}`}, false},
		{"clean run", Result{Stdout: opencodeStream}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := (opencode{}).IsTransient(tc.res); got != tc.want {
				t.Errorf("IsTransient = %v, want %v", got, tc.want)
			}
			if !tc.want && (opencode{}).IsUnclassifiedTransient(tc.res) {
				t.Errorf("IsUnclassifiedTransient = true on a result IsTransient rejected")
			}
		})
	}
}

// The CLA-398 quiet-death marker: a FINAL step_finish with reason "unknown"
// whose OWN usage was all-zero sets a distinct terminal_reason, so the driver
// can log the end by name instead of reporting a cheap clean run. The exact
// 2026-08-20 signature is a final step_finish carrying reason "unknown" with
// tokens and cost all zero — no error event, no stderr, nothing produced.
func TestOpencodeZeroUsageUnknownMarker(t *testing.T) {
	// The 2026-08-20 dead-phase signature, byte-for-byte the shape in the task:
	// reason "unknown", tokens all zero, cost 0. Note there is NO `total` field —
	// only the per-part counts, all zero — exactly what the real dead sessions
	// emitted.
	const quietDeath = `{"type":"step_finish","part":{"type":"step-finish","reason":"unknown","tokens":{"input":0,"output":0,"reasoning":0,"cache":{"write":0,"read":0}},"cost":0}}`

	res := opencodeParsed(quietDeath)
	if !(opencode{}).ZeroUsageUnknown(res) {
		t.Errorf("ZeroUsageUnknown = false on the quiet-death signature; want true")
	}
	if got := res.Raw[TerminalReasonKey]; got != ZeroUsageReason {
		t.Errorf("terminal_reason = %v, want %q", got, ZeroUsageReason)
	}
	if got := res.Raw[FinishReasonKey]; got != FinishReasonUnknown {
		t.Errorf("finish_reason = %v, want %q (the marker rides on the unknown reason)", got, FinishReasonUnknown)
	}

	// The incident shape (illustrative, not a captured fixture — the task's
	// doneWhen only requires a real fixture for the rejection-family test
	// above): the 2026-08-20 dead sessions did hours of paid work across
	// earlier steps (per the task detail, peak contexts 22k-33k tokens) and
	// THEN died on a final "unknown" step that reported nothing. The marker
	// must fire on that shape — the session total is NOT the discriminator,
	// the final step's own block is.
	const paidThenQuiet = `{"type":"step_finish","part":{"type":"step-finish","reason":"tool-calls","tokens":{"total":22588,"input":22259,"output":130,"reasoning":199,"cache":{"write":0,"read":0}},"cost":0.4}}
{"type":"step_finish","part":{"type":"step-finish","reason":"tool-calls","tokens":{"total":31119,"input":8498,"output":41,"reasoning":52,"cache":{"write":0,"read":22528}},"cost":0.5}}
{"type":"step_finish","part":{"type":"step-finish","reason":"unknown","tokens":{"input":0,"output":0,"reasoning":0,"cache":{"write":0,"read":0}},"cost":0}}`
	real := opencodeParsed(paidThenQuiet)
	if !(opencode{}).ZeroUsageUnknown(real) {
		t.Error("ZeroUsageUnknown = false on the paid-then-quiet shape (paid steps then a zero-usage unknown final step); want true")
	}
	// And the session total is genuinely non-zero, proving the marker reads the
	// FINAL step's own block, not the budget sums.
	if real.Tokens == 0 {
		t.Error("the paid-then-quiet fixture reported zero session tokens; the fixture is wrong, not the marker")
	}

	// A session that ended "unknown" whose FINAL step still reported usage is a
	// different death — the final step did work, so it is not the quiet shape.
	paid := opencodeParsed(`{"type":"step_finish","part":{"type":"step-finish","reason":"unknown","tokens":{"total":1000,"input":500,"output":500,"reasoning":0,"cache":{"write":0,"read":0}},"cost":0.02}}`)
	if (opencode{}).ZeroUsageUnknown(paid) {
		t.Error("ZeroUsageUnknown = true on an unknown-finish session whose final step reported usage; the marker is for the ALL-ZERO final step")
	}

	// A healthy completion reports reason "stop" with real usage — not the marker.
	ok := opencodeParsed(opencodeStream)
	if (opencode{}).ZeroUsageUnknown(ok) {
		t.Error("ZeroUsageUnknown = true on a healthy stop session")
	}

	// A session that ended cleanly with reason "stop" and ZERO usage is not the
	// marker either: the reason is not "unknown", so nothing died.
	cleanZero := opencodeParsed(`{"type":"step_finish","part":{"type":"step-finish","reason":"stop","tokens":{"input":0,"output":0,"reasoning":0,"cache":{"write":0,"read":0}},"cost":0}}`)
	if (opencode{}).ZeroUsageUnknown(cleanZero) {
		t.Error("ZeroUsageUnknown = true on a reason:stop session with zero usage; the marker requires the unknown reason")
	}

	// An empty stream never saw a step_finish at all — no reason, no marker.
	if (opencode{}).ZeroUsageUnknown(opencodeParsed("")) {
		t.Error("ZeroUsageUnknown = true on an empty stream")
	}
}

// The marker cannot be forged by stream text: the parser sets terminal_reason
// only from a parsed FINAL step_finish whose reason is "unknown", so an agent
// that merely QUOTES the marker value in its narration never writes it — the
// same scoping rule IsTransient documents for its scans.
func TestZeroUsageUnknownNotForgedByNarration(t *testing.T) {
	// Assistant text quoting the exact marker value: the parser must not treat
	// it as a terminal_reason, because a task body that discussed the CLA-398
	// incident would otherwise read as a dead phase.
	stream := `{"type":"text","text":"The session ended with zero_usage_unknown last time, so I retried."}`
	res := opencodeParsed(stream)
	if (opencode{}).ZeroUsageUnknown(res) {
		t.Error("ZeroUsageUnknown = true after assistant text merely quoted the marker value")
	}
	if got := res.Raw[TerminalReasonKey]; got != nil {
		t.Errorf("terminal_reason = %v, want unset — the marker is written only from a parsed final step_finish", got)
	}
}

// The loop bounds heuristic retries and lets pattern-matched ones run under the
// operator's own dials (CLA-381), so which of the two answered has to be a fact
// the adapter reports rather than one the caller infers. This pins the split:
// the SAME exit-1-with-usage is unclassified when nothing recognises its text and
// classified when something does.
func TestOpencodeIsUnclassifiedTransient(t *testing.T) {
	cases := []struct {
		name string
		res  Result
		want bool
	}{
		{"unrecognised text with usage is the heuristic's own case", Result{ExitCode: 1, UsageReported: true, Stderr: "opencode: some failure text no pattern recognises"}, true},
		{"no text at all with usage is too", Result{ExitCode: 1, UsageReported: true}, true},
		// Recognised: IsTransient still says yes, but by pattern, so this must NOT
		// count against the bound - a provider genuinely flapping 503s is what
		// max_retries and the budget are for.
		{"a recognised 503 is classified, not a guess", Result{ExitCode: 1, UsageReported: true, Stdout: `{"type":"error","error":{"data":{"statusCode":503}}}`}, false},
		{"a recognised stream drop is classified", Result{ExitCode: 1, UsageReported: true, Stdout: `{"type":"error","error":{"type":"unknown","message":"Transport"}}`}, false},
		// The guard conditions. Without reported usage there is no evidence the
		// session ever got going, and an exit code other than 1 is not the shape
		// the heuristic was written for.
		{"no usage reported", Result{ExitCode: 1, Stderr: "opencode: some failure text no pattern recognises"}, false},
		{"exit 2 is out of scope", Result{ExitCode: 2, UsageReported: true, Stderr: "opencode: some failure text no pattern recognises"}, false},
		{"a clean exit is never a retry", Result{ExitCode: 0, UsageReported: true}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := (opencode{}).IsUnclassifiedTransient(tc.res); got != tc.want {
				t.Errorf("IsUnclassifiedTransient = %v, want %v", got, tc.want)
			}
		})
	}
}

// The contract every adapter owes, across all of them at once: a heuristic retry
// is a SUBSET of a retry. An adapter reporting "I guessed" on a result it also
// calls non-retryable would have the loop counting against a ceiling on a retry
// that never happens, and one that guesses WITHOUT reporting it gets an unbounded
// paid ladder - the CLA-381 defect itself. Membership on the interface is
// compiler-checked; this is the part the compiler cannot ask about.
func TestUnclassifiedTransientImpliesTransient(t *testing.T) {
	// The shapes that separate the two: recognised vs unrecognised text, with and
	// without the reported usage the one heuristic in the codebase turns on.
	texts := []string{
		"",
		"opencode: some failure text no pattern recognises",
		"Error: 429 Too Many Requests",
		"Error: authentication failed - invalid api key",
		"Your account is out of credits",
		`{"type":"error","error":{"type":"unknown","message":"Transport"}}`,
		"Error: MCP server failed to start\n    at StdioClientTransport.start (...)",
	}
	for _, name := range Names() {
		a, err := Get(name)
		if err != nil {
			t.Fatalf("harness.Get(%s): %v", name, err)
		}
		for _, text := range texts {
			for _, usage := range []bool{false, true} {
				for _, exit := range []int{0, 1, 2} {
					res := Result{ExitCode: exit, UsageReported: usage, Stderr: text}
					if a.IsUnclassifiedTransient(res) && !a.IsTransient(res) {
						t.Errorf("%s: IsUnclassifiedTransient reports a guess on a result IsTransient rejects (exit=%d usage=%v text=%q)", name, exit, usage, text)
					}
				}
			}
		}
	}
}

// opencode is the only adapter that guesses, and the others say so by returning
// false rather than by not being asked. Pinned because the day
// a third one grows a heuristic, it has to be a deliberate edit here too - the
// loop's bound is per-adapter and silently applies to whoever opts in.
func TestOnlyOpencodeGuesses(t *testing.T) {
	// The heuristic's own shape: exit 1, usage reported, text nothing recognises.
	res := Result{ExitCode: 1, UsageReported: true, Stderr: "some failure text no pattern recognises"}
	if !(opencode{}).IsUnclassifiedTransient(res) {
		t.Error("opencode stopped reporting its heuristic - the loop can no longer bound it")
	}
	if (claude{}).IsUnclassifiedTransient(res) || (codex{}).IsUnclassifiedTransient(res) || (copilot{}).IsUnclassifiedTransient(res) {
		t.Error("a pattern-driven adapter reported a guess")
	}
}

// Probe must build a TOOL-FREE invocation: an explicit no-tool prompt and a
// permission policy that denies every tool — filesystem, shell, network, and
// MCP — so a usage-limit or coherence probe can never touch the repo or backlog.
func TestOpencodeProbeIsReadOnly(t *testing.T) {
	args := opencodeArgs(Invocation{Probe: true, Prompt: "Work the backlog.", Model: "opencode/claude-haiku-4-5"})
	joined := strings.Join(args, " ")
	// The prompt sits last, behind a `--` terminator (see args_test.go).
	if !strings.HasPrefix(joined, "run --standalone --format json") || len(args) < 2 || args[len(args)-2] != "--" || args[len(args)-1] != probePrompt {
		t.Errorf("probe args = %q, want a `run --standalone --format json ... -- %q` request", joined, probePrompt)
	}
	for _, a := range args {
		if strings.Contains(a, "Work the backlog.") {
			t.Error("probe leaked the real drain prompt into its invocation")
		}
	}

	perm := opencodePermission(true, "/Users/jason/dev", nil) // probe
	p := parsePolicy(t, perm)
	for _, tool := range []string{"*", "edit", "shell", "execute"} {
		if p[tool] != "deny" {
			t.Errorf("probe policy: %s = %q, want deny", tool, p[tool])
		}
	}
	assertNetworkDenied(t, p)
	for _, tc := range []struct{ permission, pattern string }{
		{"read", "AGENTS.md"},
		{"read", "mcp:clankerbar:*"},
		{"edit", "a.go"},
		{"shell", "git status"},
		{"grep", "foo"},
		{"glob", "**/*"},
		{"list", "."},
		{"external_directory", "/Users/jason/dev/*"},
		{"clankerbar_next_task", "*"},
		{"clankerbar_claim_task", "*"},
		{"clankerbar_ask_question", "*"},
		{"opencode_list_mcp_resources", "*"},
		{"opencode_read_mcp_resource", "*"},
	} {
		if got := opencodeEvaluate(t, perm, tc.permission, tc.pattern); got != "deny" {
			t.Errorf("probe policy ask(permission=%s, pattern=%q) = %s, want deny", tc.permission, tc.pattern, got)
		}
	}

	// A probe built with NoBacklogMCP (as Probe and probeInvocation both set)
	// also switches off every clankerbar MCP server in OPENCODE_CONFIG_CONTENT.
	dir := t.TempDir()
	mcpPath := filepath.Join(dir, "opencode.json")
	if err := os.WriteFile(mcpPath, []byte(`{"mcp":{"clankerbar":{"type":"remote","url":"https://clankerbar.com/mcp/proj"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	env, err := (opencode{}).env(Invocation{
		WorkDir:       dir,
		ConfigDir:     t.TempDir(),
		MCPConfigPath: mcpPath,
		Probe:         true,
		NoBacklogMCP:  true,
	})
	if err != nil {
		t.Fatalf("env(probe): %v", err)
	}
	content := lastValue(env, "OPENCODE_CONFIG_CONTENT")
	if !strings.Contains(content, `"disabled":true`) {
		t.Errorf("probe OPENCODE_CONFIG_CONTENT did not disable clankerbar MCP: %s", content)
	}
}

// A real drain fails closed on exfil but must still allow edits and shell to do
// the work; the prompt is carried through unchanged. The raw argv still says
// --standalone because that is the dialect's shape for a probe; a working run
// has it swapped for `--server` once the adapter's own server has waited for
// MCP (CLA-703), and the warm-up note it used to carry is gone with the race.
func TestOpencodeDrainInvocation(t *testing.T) {
	args := opencodeArgs(Invocation{Prompt: "Work the backlog.", Model: "opencode/claude-sonnet-4-5"})
	joined := strings.Join(args, " ")
	if !strings.HasPrefix(joined, "run --standalone --format json") || args[len(args)-2] != "--" ||
		args[len(args)-1] != "Work the backlog." {
		t.Errorf("drain args = %q, want the prompt carried into `opencode run --standalone` behind a `--` terminator", joined)
	}
	if strings.Contains(joined, "connect in the background") {
		t.Errorf("drain args still carry the removed MCP warm-up note: %q", joined)
	}
	if !strings.Contains(joined, "--model opencode/claude-sonnet-4-5") {
		t.Errorf("drain args = %q, want the model passed through", joined)
	}

	perm := opencodePermission(false, "/Users/jason/dev", nil) // drain
	p := parsePolicy(t, perm)
	if p["edit"] != "**:allow ../**:deny" || p["shell"] != "allow" {
		t.Errorf("drain policy must allow edit (path-scoped) + shell (tool-level), got edit=%q shell=%q", p["edit"], p["shell"])
	}
	if p["execute"] != "deny" {
		t.Errorf("execute = %q, want deny - Code Mode stays closed", p["execute"])
	}
	assertNetworkDenied(t, p)
}

// The drain policy is a path-scoped PermissionConfig: read/edit carry
// instance-relative pattern->action objects, external_directory scopes the
// workdir subtree absolutely, `*` is the catch-all that denies everything else,
// and `*_*` keeps the session's MCP access alive under that catch-all. Key
// order is load-bearing (opencode evaluates rules last-match-wins), so the
// catch-all must sort first.
func TestOpencodePermissionPathScoping(t *testing.T) {
	perm := opencodePermission(false, "/Users/jason/dev", nil)
	p := parsePolicy(t, perm)

	want := map[string]string{
		"read":               "**:allow ../**:deny mcp:*:allow",
		"edit":               "**:allow ../**:deny",
		"external_directory": "*:deny /Users/jason/dev/**:allow",
		// The read-only search tools carry a flat `**` pattern allow: their
		// asks hold the search pattern (regex/glob/directory), never a
		// workdir-relative path, so path rules cannot scope them — the
		// filesystem boundary lives in external_directory instead (see
		// opencodePermission's doc, CLA-390).
		"grep": "**:allow",
		"glob": "**:allow",
		"list": "**:allow",
	}
	for tool, folded := range want {
		if got := p[tool]; got != folded {
			t.Errorf("%s = %q, want %q", tool, got, folded)
		}
	}
	if p["shell"] != "allow" {
		t.Errorf("shell must stay a tool-level allow (command patterns, not path-based), got %q", p["shell"])
	}
	if p["*_*"] != "allow" {
		t.Errorf("*_* = %q, want allow — MCP tool asks use the full tool name (<server>_<tool>, e.g. clankerbar_get_backlog_summary), which the `*` catch-all would otherwise deny", p["*_*"])
	}
	if p["*"] != "deny" {
		t.Errorf("* = %q, want deny (the catch-all that fails everything else closed)", p["*"])
	}

	// Last-match-wins: the catch-all must sort before every specific rule.
	star := strings.Index(perm, `"*"`)
	for _, key := range []string{"*_*", "edit", "execute", "external_directory", "glob", "grep", "list", "opencode_*", "opencode_list_mcp_resources", "opencode_read_mcp_resource", "read", "shell", "webfetch", "websearch"} {
		if i := strings.Index(perm, `"`+key+`"`); i == -1 {
			t.Errorf("policy JSON missing key %q", key)
		} else if i < star {
			t.Errorf("key %q sorts BEFORE the `*` catch-all (JSON key order is load-bearing: opencode's evaluator is last-match-wins)", key)
		}
	}
}

// The path patterns derive from the run's workdir: external_directory uses the
// absolute form (and rootRel, the 1.x read/edit form, is still derived), and a
// trailing slash / empty workdir resolve sensibly.
func TestOpencodeWorkdirPatterns(t *testing.T) {
	rel, abs := opencodeWorkdirPatterns("/Users/jason/dev")
	if rel != "Users/jason/dev/**" || abs != "/Users/jason/dev/**" {
		t.Errorf("patterns for /Users/jason/dev = (%q, %q), want (Users/jason/dev/**, /Users/jason/dev/**)", rel, abs)
	}
	rel, abs = opencodeWorkdirPatterns("/Users/jason/dev/")
	if rel != "Users/jason/dev/**" || abs != "/Users/jason/dev/**" {
		t.Errorf("trailing slash must clean: patterns = (%q, %q)", rel, abs)
	}
	// Empty workdir = the config default (run in the driver's cwd); the policy
	// must still scope to somewhere real.
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}
	rel, abs = opencodeWorkdirPatterns("")
	wantRel := strings.TrimLeft(cwd, "/") + "/**"
	wantAbs := filepath.Clean(cwd) + "/**"
	if rel != wantRel || abs != wantAbs {
		t.Errorf("empty workdir must fall back to the cwd: patterns = (%q, %q), want (%q, %q)", rel, abs, wantRel, wantAbs)
	}
}

// The EFFECTIVE decisions of the emitted policy, evaluated the way opencode
// evaluates them (see opencodeEvaluate): the working set works, everything else
// is denied, MCP survives the catch-all, and the out-of-workdir
// external_directory gate stays closed even though the `*_*` MCP rule's
// permission wildcard also matches that name.
func TestOpencodePermissionEffective(t *testing.T) {
	perm := opencodePermission(false, "/Users/jason/dev", nil)
	cases := []struct {
		permission, pattern, want string
	}{
		// The working set: files and worktrees under the workdir, asked
		// relative to it (2.x), and the workdir root's own listing.
		{"read", "clankerbar-cli-wt/643a681b/internal/harness/harness.go", "allow"},
		{"read", ".", "allow"},
		{"edit", "clankerbar-cli-wt/643a681b/scratch.txt", "allow"},
		{"external_directory", "/Users/jason/dev/clankerbar-cli-wt/643a681b/*", "allow"},
		// Everything outside the workdir fails closed.
		{"read", "../.config/clankerbar/opencode.json", "deny"},
		{"read", "../../../etc/hosts", "deny"},
		{"edit", "../../../etc/passwd", "deny"},
		{"external_directory", "/etc/*", "deny"},
		{"external_directory", "/Users/jason/.config/clankerbar/*", "deny"},
		// shell stays tool-level: commands are allowed, whatever they touch.
		// 2.x does not path-gate them (an accepted gap, see the policy doc).
		{"shell", "git status --short", "allow"},
		{"shell", "sed -i s/x/y/ internal/harness/opencode.go", "allow"},
		// MCP tools (named <server>_<tool>) survive the catch-all.
		{"clankerbar_get_backlog_summary", "*", "allow"},
		{"context7_query-docs", "*", "allow"},
		{"chrome-devtools_navigate_page", "*", "allow"},
		// MCP RESOURCE reads ask under `read`, not under their tool name.
		{"read", "mcp:clankerbar:https://clankerbar.com/skills/clankerbar.md", "allow"},
		{"read", "mcp:clankerbar:*", "allow"},
		// The exfil, Code Mode and hidden tools stay denied.
		{"webfetch", "*", "deny"},
		{"websearch", "*", "deny"},
		{"execute", "*", "deny"},
		// opencode 2.2 built-ins named like MCP tools; `*_*` would allow them.
		// Names from the 2.2.7 conformance probe, plus a future one.
		{"opencode_worktree_create", "*", "deny"},
		{"opencode_worktree_remove", "*", "deny"},
		{"opencode_session_move", "*", "deny"},
		{"opencode_models", "*", "deny"},
		{"opencode_some_future_tool", "*", "deny"},
		{"opencode_list_mcp_resources", "*", "allow"},
		{"opencode_read_mcp_resource", "*", "allow"},
		// grep/glob/list are read-only search tools and their asks carry the
		// SEARCH PATTERN, not a path, so the pattern ask is allowed flat and the
		// workdir boundary lives in the external_directory gate (CLA-390).
		{"grep", "TODO", "allow"},
		{"grep", "func main", "allow"},
		{"glob", "**/*.go", "allow"},
		{"glob", "{src,test}/**", "allow"},
		{"list", "clankerbar-cli-wt/643a681b", "allow"},
		// lsp/subagent/skill/question stay denied by the catch-all.
		{"lsp", "*", "deny"},
		{"subagent", "*", "deny"},
		{"task", "*", "deny"},
		{"skill", "*", "deny"},
		{"question", "*", "deny"},
	}
	for _, tc := range cases {
		if got := opencodeEvaluate(t, perm, tc.permission, tc.pattern); got != tc.want {
			t.Errorf("ask(permission=%s, pattern=%q) = %s, want %s", tc.permission, tc.pattern, got, tc.want)
		}
	}
}

// The `mcp:*` carve-out on `read` (CLA-382) is kept, and it loosens nothing
// else. On 1.x the MCP resource tools asked under `read` with
// `mcp:<server>:<uri>` patterns; on 2.0.32 those tools are registered in Code
// Mode only, so with `execute` denied a session has none of them and the
// carve-out is inert until a build exposes them top-level again. It is pinned in
// both run shapes so that day does not need a policy change.
func TestOpencodePermissionAllowsMCPResourceReads(t *testing.T) {
	t.Run("drain", func(t *testing.T) {
		perm := opencodePermission(false, "/Users/jason/dev", nil)
		for _, pattern := range []string{
			"mcp:clankerbar:https://clankerbar.com/skills/clankerbar.md",
			"mcp:clankerbar:*",
			"mcp:context7:*",
		} {
			if got := opencodeEvaluate(t, perm, "read", pattern); got != "allow" {
				t.Errorf("ask(permission=read, pattern=%q) = %s, want allow", pattern, got)
			}
		}
		denied := []struct{ permission, pattern string }{
			{"read", "../../../etc/hosts"},
			{"read", "../.ssh/id_ed25519"},
			{"external_directory", "/etc/*"},
			{"webfetch", "*"},
			{"websearch", "*"},
		}
		for _, tc := range denied {
			if got := opencodeEvaluate(t, perm, tc.permission, tc.pattern); got != "deny" {
				t.Errorf("ask(permission=%s, pattern=%q) = %s, want deny — the MCP carve-out must not loosen anything else", tc.permission, tc.pattern, got)
			}
		}
	})
	t.Run("probe", func(t *testing.T) {
		perm := opencodePermission(true, "/Users/jason/dev", nil)
		for _, pattern := range []string{
			"mcp:clankerbar:https://clankerbar.com/skills/clankerbar.md",
			"mcp:clankerbar:*",
			"mcp:context7:*",
		} {
			if got := opencodeEvaluate(t, perm, "read", pattern); got != "deny" {
				t.Errorf("probe ask(permission=read, pattern=%q) = %s, want deny", pattern, got)
			}
		}
	})
}

// opencodeEvaluate replicates opencode's Permission.evaluate
// (permission/index.ts): flatten the policy document in JSON key order — Go
// marshals map keys sorted, so sorting the keys reproduces the document order —
// then take the LAST rule whose permission name AND pattern both wildcard-match
// the ask; when nothing matches, opencode defaults to "ask". The replica is
// what pins the effective semantics above, which the JSON-shape assertions
// cannot see.
func opencodeEvaluate(t *testing.T, perm, permission, pattern string) string {
	t.Helper()
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(perm), &raw); err != nil {
		t.Fatalf("policy is not valid JSON: %v", err)
	}
	keys := make([]string, 0, len(raw))
	for k := range raw {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	type rule struct{ permission, pattern, action string }
	var rules []rule
	for _, k := range keys {
		var s string
		if err := json.Unmarshal(raw[k], &s); err == nil {
			rules = append(rules, rule{k, "*", s})
			continue
		}
		var m map[string]string
		if err := json.Unmarshal(raw[k], &m); err != nil {
			t.Fatalf("permission %s is neither an action string nor a pattern map: %s", k, raw[k])
		}
		patterns := make([]string, 0, len(m))
		for p := range m {
			patterns = append(patterns, p)
		}
		sort.Strings(patterns)
		for _, p := range patterns {
			rules = append(rules, rule{k, p, m[p]})
		}
	}
	action := "ask" // opencode's default when no rule matches
	for _, r := range rules {
		if wildcardMatch(permission, r.permission) && wildcardMatch(pattern, r.pattern) {
			action = r.action
		}
	}
	return action
}

// wildcardMatch mirrors opencode's pattern matching (util/wildcard.ts): `*`
// matches any run of characters (including "/" and ":"), `?` matches exactly one,
// everything else is literal, anchored at both ends, backslashes normalized. The
// one special case: a pattern ending in " *" also matches the input without the
// trailing argument at all ("git status *" matches "git status"), which opencode
// gets by rewriting that suffix to "( .*)?". No pattern this file emits ends that
// way today, but a `bash` command pattern would, and the replica is only worth
// having while it is faithful.
func wildcardMatch(input, pattern string) bool {
	input = strings.ReplaceAll(input, `\`, `/`)
	pattern = strings.ReplaceAll(pattern, `\`, `/`)
	if strings.HasSuffix(pattern, " *") && wildcardMatch(input, strings.TrimSuffix(pattern, " *")) {
		return true
	}
	i, j := 0, 0
	star, mark := -1, 0
	for i < len(input) {
		switch {
		case j < len(pattern) && pattern[j] != '*' && (pattern[j] == '?' || pattern[j] == input[i]):
			i++
			j++
		case j < len(pattern) && pattern[j] == '*':
			star = j
			mark = i
			j++
		case star != -1:
			j = star + 1
			mark++
			i = mark
		default:
			return false
		}
	}
	for j < len(pattern) && pattern[j] == '*' {
		j++
	}
	return j == len(pattern)
}

// parsePolicy folds the emitted policy into a flat map: a tool-level action
// string stays as-is; a pattern->action object folds each rule to
// "pattern:action" (sorted, so the fold is deterministic) and joins them, so
// the whole entry can be compared with ==.
func parsePolicy(t *testing.T, perm string) map[string]string {
	t.Helper()
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(perm), &raw); err != nil {
		t.Fatalf("permission policy is not valid JSON: %v", err)
	}
	out := map[string]string{}
	for key, val := range raw {
		var s string
		if err := json.Unmarshal(val, &s); err == nil {
			out[key] = s
			continue
		}
		var rules map[string]string
		if err := json.Unmarshal(val, &rules); err != nil {
			t.Fatalf("permission %s is neither an action string nor a pattern map: %s", key, val)
		}
		folded := make([]string, 0, len(rules))
		for pattern, action := range rules {
			folded = append(folded, pattern+":"+action)
		}
		sort.Strings(folded)
		out[key] = strings.Join(folded, " ")
	}
	return out
}

func assertNetworkDenied(t *testing.T, p map[string]string) {
	t.Helper()
	for _, tool := range []string{"webfetch", "websearch"} {
		if p[tool] != "deny" {
			t.Errorf("policy must deny exfil tool %s, got %q", tool, p[tool])
		}
	}
}

func TestOpencodeReadUsageUnsupported(t *testing.T) {
	if _, err := (opencode{}).ReadUsage(nil, Invocation{}); err != ErrUsageUnsupported {
		t.Errorf("ReadUsage err = %v, want ErrUsageUnsupported", err)
	}
}

func TestOpencodeRegistered(t *testing.T) {
	a, err := Get("opencode")
	if err != nil {
		t.Fatalf("opencode not registered: %v", err)
	}
	if a.Name() != "opencode" {
		t.Errorf("Get(opencode).Name() = %q", a.Name())
	}
}

// --- Claim observation (CLA-365) -------------------------------------------
//
// The fixture is a RECORDING, not a hand-built stream: two real `opencode run
// --format json` sessions against opencode 1.18.16 and the live clankerbar MCP,
// concatenated (nothing here is session-scoped, and the pair reads as one
// session's traffic). Recording it was step 1 of the task — the question "does
// this stream even carry tool-call arguments and results?" is answered by the
// file, and if a future opencode stops carrying them these tests are where it
// shows. The sessions claimed a throwaway task (CLA-371), tried to claim it a
// second time to capture a REFUSAL verbatim, then parked it with a branch.
//
// Redactions, so a public repo does not carry a backlog dump: the claim result's
// `task.detail`, its `decisions` array and its `decisionsNote` are replaced. The
// envelope — event type, part, state, status, input, output, error — is byte-for-
// byte what opencode emitted, and it is the envelope every assertion here is
// about.
const (
	opencodeFixtureTask   = "e1d01dae-ba13-42ef-9ccc-580a9c6cdc70"
	opencodeFixtureRef    = "CLA-371"
	opencodeFixtureRun    = "6190e2fa-9d24-49e5-a6aa-e402e46a1289"
	opencodeFixtureBranch = "clanker/e1d01dae-temp-fixture-recording"
)

// opencodeRecording returns the recorded session, or the first n of its lines.
// n <= 0 means all of it.
func opencodeRecording(t *testing.T, n int) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "opencode-claim-session.jsonl"))
	if err != nil {
		t.Fatalf("reading the recorded opencode session: %v", err)
	}
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if n > 0 && n < len(lines) {
		lines = lines[:n]
	}
	return strings.Join(lines, "\n") + "\n"
}

// The whole point of the change: a real recorded session's claim reaches
// Result.Claim. Without it Claim.Held() is false for every opencode session, so a
// phase seam hands nothing to the next phase and the driver reads a task it holds
// as one it abandoned.
func TestOpencodeObservesAClaimInARecordedSession(t *testing.T) {
	var console strings.Builder
	res := opencodeParsedFrom(Invocation{}, &console, opencodeRecording(t, 3))

	want := Claim{TaskID: opencodeFixtureTask, Ref: opencodeFixtureRef, RunID: opencodeFixtureRun, Category: "chore", Branch: "clanker/e1d01dae-temp-fixture-recording-target-for-cla-36"}
	if res.Claim != want {
		t.Errorf("Claim = %+v, want %+v", res.Claim, want)
	}
	if !res.Claim.Held() {
		t.Error("Claim.Held() is false after a recorded claim_task — every gate downstream (handback, salvage, delivery check) reads this")
	}
	// A claim that silently stops being tracked is indistinguishable from a session
	// that never claimed, so the observation says so out loud.
	if !strings.Contains(console.String(), opencodeFixtureRef) {
		t.Errorf("the console never named the held task; got %q", console.String())
	}
}

// A refused claim carries no ids and must leave the tracked claim exactly as it
// was — which the recording covers, since opencode puts a refusal's payload in
// `state.error` and leaves `state.output` empty.
//
// That alone does NOT pin the status reading, and saying so is the point: with
// the output empty, even a status-blind read hands noteClaimed nothing to parse
// and gives up anyway. TestOpencodeRefusedSettleChangesNothing below is the one
// that fails when the status stops being read as the error flag.
func TestOpencodeRefusedClaimChangesNothing(t *testing.T) {
	afterFirst := opencodeParsedFrom(Invocation{}, io.Discard, opencodeRecording(t, 3)).Claim
	afterRefusal := opencodeParsedFrom(Invocation{}, io.Discard, opencodeRecording(t, 6)).Claim

	if afterRefusal != afterFirst {
		t.Errorf("the refused second claim_task changed the tracked claim: %+v, want it left at %+v", afterRefusal, afterFirst)
	}
}

// opencode has no `is_error` flag: the terminal STATUS is the only thing saying
// whether the plane accepted the call. A refused `update_task` is where reading it
// wrong actually costs something — an `in_review` rejected for a missing Tests
// header leaves the task HELD, and that session is exactly the one whose claim
// needs handing back. Read blind, the driver would instead record the task as let
// go (no handback, no salvage) and keep a delivery Report for a branch the plane
// never recorded.
func TestOpencodeRefusedSettleChangesNothing(t *testing.T) {
	stream := opencodeRecording(t, 3) +
		opencodeToolLine("call-refused", "clankerbar_submit_for_review",
			`{"taskId":"`+opencodeFixtureTask+`","outcome":"**Tests** - fixture"}`,
			"error", `{"error":{"code":"evidence_required","message":"outcome needs a **Tests** section"}}`) + "\n"

	res := opencodeParsedFrom(Invocation{}, io.Discard, stream)

	if res.Claim.Settled {
		t.Error("a REFUSED submit_for_review settled the claim — the driver would read a task the session still holds as one it let go of, and hand nothing back")
	}
	if !res.Claim.Held() {
		t.Errorf("Claim.Held() = false after a refused settle; Claim = %+v", res.Claim)
	}
	if len(res.Reports) != 0 {
		t.Errorf("Reports = %+v, want none: the plane refused the call, so it recorded no branch and there is nothing to check", res.Reports)
	}
}

// A terminal event re-delivered for a callID already acted on must not rebuild a
// claim a later call has since settled — noteClaimed assigns Result.Claim
// wholesale, so a replay would clear Settled and the driver would post `ready`
// over a task in review. Insurance against a stream shape, not an observed bug.
func TestOpencodeIgnoresAReplayedTerminalEvent(t *testing.T) {
	recording := opencodeRecording(t, 0)
	claimEvent := strings.Split(strings.TrimRight(recording, "\n"), "\n")[1]

	res := opencodeParsedFrom(Invocation{}, io.Discard, recording+claimEvent+"\n")

	if !res.Claim.Settled {
		t.Error("a replayed claim_task event resurrected a settled claim; the driver would post `ready` over a task already in review")
	}
}

// The rest of the observation, over the same recording: recording a branch marks
// the claim as carrying work worth handing over, a settling status releases it,
// and the accepted call leaves a delivery Report for the driver to check against
// local git.
func TestOpencodeObservesTheSettleAndTheDeliveryReport(t *testing.T) {
	res := opencodeParsedFrom(Invocation{}, io.Discard, opencodeRecording(t, 0))

	want := Claim{
		TaskID: opencodeFixtureTask, Ref: opencodeFixtureRef, RunID: opencodeFixtureRun,
		HasWIP: true, Settled: true, Category: "chore",
		// The claim's branch was the HINT; the update_task branch is the branch
		// the session actually recorded, and that is what CURRENT_CLAIM must
		// carry (CLA-708) — it is the one a successor fetches.
		Branch: opencodeFixtureBranch,
	}
	if res.Claim != want {
		t.Errorf("Claim = %+v, want %+v", res.Claim, want)
	}
	if res.Claim.Held() {
		t.Error("Claim.Held() is still true after submit_for_review settled the task — the driver would post `ready` over a task the session had already let go of")
	}
	// The branch comes from record_progress and the settle from settle_task; the
	// split means the report carries no status of its own.
	wantReports := []Report{{
		TaskID: opencodeFixtureTask, Ref: opencodeFixtureRef, RunID: opencodeFixtureRun,
		Branch: opencodeFixtureBranch,
	}}
	if len(res.Reports) != 1 || res.Reports[0] != wantReports[0] {
		t.Errorf("Reports = %+v, want %+v", res.Reports, wantReports)
	}
	// The recording is also an ordinary session: the usage sum and final message
	// must survive the tool events being parsed alongside them.
	if res.FinalMessage != "DONE" {
		t.Errorf("FinalMessage = %q, want the last text part of the recording", res.FinalMessage)
	}
	if !res.UsageReported || res.Tokens == 0 {
		t.Errorf("the recording's step_finish usage did not reach the Result (UsageReported=%v, Tokens=%d)", res.UsageReported, res.Tokens)
	}
}

// A resumed phase never calls claim_task, so its claim can only come from the
// Invocation. The behavioural payload of the seed is that noteToolUse's
// record_progress/submit_for_review arms match — see the claude twin in resume_test.go.
func TestOpencodeSeedsAResumedPhasesClaim(t *testing.T) {
	stream := opencodeToolLine("call-1", "clankerbar_record_progress", `{"taskId":"task-abc","branch":"clanker/task-abc-work"}`, "completed", `{}`) + "\n" +
		opencodeToolLine("call-2", "clankerbar_submit_for_review", `{"taskId":"task-abc","outcome":"**Tests** - fixture"}`, "completed", `{}`) + "\n"

	res := opencodeParsedFrom(Invocation{ResumeClaim: Claim{TaskID: "task-abc", RunID: "run-xyz"}}, io.Discard, stream)

	if !res.Claim.HasWIP {
		t.Error("record_progress(branch) did not set HasWIP on the seeded claim — the driver would read the task as safe to release and post it back to the queue over pushed work")
	}
	if res.Claim.Branch != "clanker/task-abc-work" {
		t.Errorf("Claim.Branch = %q, want clanker/task-abc-work — CURRENT_CLAIM needs the NAME, not only the fact, to choose expireLease over release", res.Claim.Branch)
	}
	if !res.Claim.Settled {
		t.Error("submit_for_review did not settle the seeded claim")
	}
	// The branch record survives as the report; the hand-over carries no branch
	// and asserts nothing locally checkable.
	want := Report{TaskID: "task-abc", RunID: "run-xyz", Branch: "clanker/task-abc-work"}
	if len(res.Reports) != 1 || res.Reports[0] != want {
		t.Errorf("Reports = %+v, want exactly %+v", res.Reports, want)
	}
}

// opencodeToolLine builds one `tool_use` event in opencode's shape. Hand-built
// only for the cases the recording does not contain — the claim path itself is
// asserted against the recording, never against this.
func opencodeToolLine(callID, tool, input, status, output string) string {
	state := map[string]any{"status": status, "input": json.RawMessage(input)}
	if status == "error" {
		state["error"] = output
	} else {
		state["output"] = output
	}
	b, err := json.Marshal(map[string]any{
		"type": "tool_use",
		"part": map[string]any{"type": "tool", "tool": tool, "id": callID, "state": state},
	})
	if err != nil {
		panic(err)
	}
	return string(b)
}

// A call that has not finished carries no result, and its status is the only
// error flag there is — so acting on a non-terminal state would record a claim
// from a call that might yet be refused.
func TestOpencodeIgnoresNonTerminalAndForeignToolEvents(t *testing.T) {
	claimOutput := `{"task":{"id":"t-1","ref":"CLA-1"},"run":{"id":"r-1"}}`
	for _, tt := range []struct{ name, line string }{
		{"still running", opencodeToolLine("c1", "clankerbar_claim_task", `{"taskId":"t-1"}`, "running", claimOutput)},
		{"pending", opencodeToolLine("c1", "clankerbar_claim_task", `{"taskId":"t-1"}`, "pending", claimOutput)},
		{"a status we do not know", opencodeToolLine("c1", "clankerbar_claim_task", `{"taskId":"t-1"}`, "cancelled", claimOutput)},
		{"another server's tool", opencodeToolLine("c1", "context7_claim_task", `{"taskId":"t-1"}`, "completed", claimOutput)},
		{"a built-in of the same name", opencodeToolLine("c1", "claim_task", `{"taskId":"t-1"}`, "completed", claimOutput)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if res := opencodeParsed(tt.line + "\n"); res.Claim != (Claim{}) {
				t.Errorf("Claim = %+v, want none recorded", res.Claim)
			}
		})
	}
}

// One list of watched tools, two namespacings. Adding a tool to the constants in
// claude.go must reach opencode too, which it only does while this mapping holds.
func TestOpencodeClankerbarToolMapsOntoTheWatchedNames(t *testing.T) {
	for _, tt := range []struct{ in, want string }{
		{"clankerbar_claim_task", claimTaskTool},
		{"clankerbar_submit_for_review", submitForReviewTool},
		{"clankerbar_record_progress", recordProgressTool},
		{"clankerbar_settle_task", settleTaskTool},
		{"clankerbar_ask_question", askQuestionTool},
		{"clankerbar_escalate_question", escalateQuestionTool},
		{"clankerbar_", "mcp__clankerbar__"},
		{"context7_query-docs", ""},
		{"bash", ""},
		{"", ""},
	} {
		if got := opencodeClankerbarTool(tt.in); got != tt.want {
			t.Errorf("opencodeClankerbarTool(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}
