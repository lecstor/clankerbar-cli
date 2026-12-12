package harness

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// CLA-782: model route fallback. A usage limit on one route resumes the SAME
// opencode session on the next, so the transcript survives; a transient blip is
// not a switch; and a limit on the last route is left for the driver unchanged.

const (
	routeFree = "opencode/deepseek-flash-free"
	routePaid = "opencode-go/deepseek-flash"
)

// routeStubScript writes its argument list to <dir>/log, then answers per call:
// the first (no `-s`) is denied by the fixture's error event, the continuation
// (with `-s`) is clean. The caller supplies the first run's error line so one
// script shape covers a waitable limit, a hard stop and a transient blip.
func routeStubScript(t *testing.T, firstError string) (script, logPath string) {
	t.Helper()
	dir := t.TempDir()
	logPath = filepath.Join(dir, "log")
	script = `#!/bin/sh
echo "$*" >> "` + logPath + `"
case "$*" in
  *"-s ses_live"*)
    echo '{"type":"text","sessionID":"ses_live","part":{"type":"text","text":"continuing on the paid route"}}'
    echo '{"type":"step_finish","sessionID":"ses_live","part":{"type":"step-finish","reason":"stop","tokens":{"total":80,"input":60,"output":20,"reasoning":0,"cache":{"write":0,"read":0}},"cost":0.002}}'
    ;;
  *)
    echo '{"type":"text","sessionID":"ses_live","part":{"type":"text","text":"working on the free route"}}'
    echo '{"type":"step_finish","sessionID":"ses_live","part":{"type":"step-finish","reason":"stop","tokens":{"total":120,"input":100,"output":20,"reasoning":0,"cache":{"write":0,"read":0}},"cost":0.001}}'
    echo '` + firstError + `'
    exit 1
    ;;
esac
`
	return script, logPath
}

// stubCalls returns the argument list of every run the stub served, one per line.
func stubCalls(t *testing.T, logPath string) []string {
	t.Helper()
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("stub log: %v", err)
	}
	var calls []string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if strings.TrimSpace(line) != "" {
			calls = append(calls, line)
		}
	}
	return calls
}

// A waitable quota on route 1 is followed by a resumed run on route 2: same
// session id, the next `--model`, a clean result, and both runs' spend summed.
func TestOpencodeInvokeSwitchesRouteOnAUsageLimit(t *testing.T) {
	script, logPath := routeStubScript(t,
		`{"type":"error","sessionID":"ses_live","error":{"type":"provider.quota","message":"Usage limit reached. Resets at 2026-10-23T00:00:00Z"}}`)
	opencodeStub(t, script)

	console := &bytes.Buffer{}
	res, err := (opencode{}).Invoke(context.Background(), Invocation{
		Prompt:  "Work.",
		Model:   routeFree,
		Routes:  []string{routeFree, routePaid},
		Console: console,
	})
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}

	calls := stubCalls(t, logPath)
	if len(calls) != 2 {
		t.Fatalf("the stub ran %d times, want 2 (free route + one paid continuation):\n%s", len(calls), strings.Join(calls, "\n"))
	}
	if strings.Contains(calls[0], "-s ") {
		t.Errorf("the first run was a resume: %s", calls[0])
	}
	if !strings.Contains(calls[0], "--model "+routeFree) {
		t.Errorf("the first run did not start on the free route: %s", calls[0])
	}
	// The switch: same session, next route, the short continuation prompt.
	if !strings.Contains(calls[1], "-s ses_live") {
		t.Errorf("the switch did not resume the same session: %s", calls[1])
	}
	if !strings.Contains(calls[1], "--model "+routePaid) {
		t.Errorf("the switch did not move to the paid route: %s", calls[1])
	}
	if !strings.Contains(calls[1], "previous model route hit a usage limit") {
		t.Errorf("the continuation did not tell the session what happened: %s", calls[1])
	}

	// The merged Result is the continuation's own: clean, not limited, and the
	// free route's stream did not leak its limit into the classification.
	if lim := (opencode{}).DetectLimit(res); lim.Limited {
		t.Errorf("the merged Result still reads as limited (%+v) — the abandoned route's diagnostics survived the merge", lim)
	}
	if (opencode{}).IsTransient(res) {
		t.Error("a clean continuation was classified transient")
	}
	if res.ExitCode != 0 {
		t.Errorf("ExitCode = %d, want the continuation's 0", res.ExitCode)
	}
	// Spend sums: 120 on the free route + 80 on the paid one.
	if res.Tokens != 200 {
		t.Errorf("Tokens = %d, want 200 summed across both routes", res.Tokens)
	}
	if res.CostUSD != 0.003 {
		t.Errorf("CostUSD = %v, want 0.003 summed across both routes", res.CostUSD)
	}

	started, finished, fallbacks := RouteFallbacks(res)
	if started != routeFree || finished != routePaid {
		t.Errorf("route report = %q -> %q, want %q -> %q", started, finished, routeFree, routePaid)
	}
	if len(fallbacks) != 1 {
		t.Fatalf("fallbacks = %+v, want exactly the free route", fallbacks)
	}
	if fallbacks[0].Route != routeFree || fallbacks[0].Next != routePaid || fallbacks[0].Reason != "usage_limit" {
		t.Errorf("fallback = %+v, want free -> paid (usage_limit)", fallbacks[0])
	}
	if fallbacks[0].ResetAt.IsZero() {
		t.Error("the provider's stated reset was dropped from the fallback report")
	}
	if !strings.Contains(console.String(), "resuming the session on "+routePaid) {
		t.Errorf("console missing the switch line; got:\n%s", console.String())
	}
}

// synthetic429Event is Synthetic's spent-subscription refusal verbatim, as
// opencode emits it: typed like a burst limit, no window, no reset.
const synthetic429Event = `{"type":"error","sessionID":"ses_live","error":{"type":"provider.rate-limit","message":"You've exceeded your subscription rate limits. Upgrade, or try again later. You can view your usage at https://synthetic.new/billing","status":429,"response":{"body":"{\"error\":\"You've exceeded your subscription rate limits. Upgrade, or try again later. You can view your usage at https://synthetic.new/billing\"}"}}}`

// A spent subscription that opencode types provider.rate-limit still switches:
// retrying it on the same route only repeats the refusal, and with no next route
// tried the session ended empty and the route was never marked.
func TestOpencodeInvokeSwitchesRouteOnASubscriptionRateLimit(t *testing.T) {
	// The stub echoes the line single-quoted, so the message's apostrophe is escaped.
	script, logPath := routeStubScript(t, strings.ReplaceAll(synthetic429Event, "'", `'\''`))
	opencodeStub(t, script)

	res, err := (opencode{}).Invoke(context.Background(), Invocation{
		Prompt: "Work.",
		Model:  routeFree,
		Routes: []string{routeFree, routePaid},
	})
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	calls := stubCalls(t, logPath)
	if len(calls) != 2 || !strings.Contains(calls[1], "-s ses_live") || !strings.Contains(calls[1], "--model "+routePaid) {
		t.Fatalf("want the session resumed on the next route; the stub ran:\n%s", strings.Join(calls, "\n"))
	}
	_, finished, fallbacks := RouteFallbacks(res)
	if finished != routePaid || len(fallbacks) != 1 || fallbacks[0].Route != routeFree || fallbacks[0].Reason != "usage_limit" {
		t.Fatalf("route report finished=%q fallbacks=%+v, want the denied route reported as usage_limit", finished, fallbacks)
	}
	if !fallbacks[0].ResetAt.IsZero() {
		t.Errorf("ResetAt = %v, want zero: the provider stated none, so the mark takes the default interval", fallbacks[0].ResetAt)
	}
}

// CLA-1070: the verbatim Fireworks Nexus 429 is typed provider.rate-limit, but its
// provider body names usage_limit_reached and carries the reset epoch. It must
// switch routes with the exact reset on the fallback report, so the driver cools
// the route until then instead of marking it a short provider_error cooldown.
func TestOpencodeInvokeSwitchesRouteOnFireworksNexusCap(t *testing.T) {
	// The incident event carries no session id; the route walk needs one to resume.
	event := strings.Replace(fireworksNexus429Event, `{"type":"error",`, `{"type":"error","sessionID":"ses_live",`, 1)
	script, logPath := routeStubScript(t, strings.ReplaceAll(event, "'", `'\''`))
	opencodeStub(t, script)

	res, err := (opencode{}).Invoke(context.Background(), Invocation{
		Prompt: "Work.",
		Model:  routeFree,
		Routes: []string{routeFree, routePaid},
	})
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	calls := stubCalls(t, logPath)
	if len(calls) != 2 {
		t.Fatalf("the stub ran %d times, want 2 (the capped route + one continuation):\n%s", len(calls), strings.Join(calls, "\n"))
	}
	if !strings.Contains(calls[1], "-s ses_live") || !strings.Contains(calls[1], "--model "+routePaid) {
		t.Errorf("the cap did not resume the same session on the next route: %s", calls[1])
	}
	_, finished, fallbacks := RouteFallbacks(res)
	if finished != routePaid || len(fallbacks) != 1 {
		t.Fatalf("route report finished=%q fallbacks=%+v, want the paid route with one fallback", finished, fallbacks)
	}
	fb := fallbacks[0]
	if fb.Route != routeFree || fb.Next != routePaid || fb.Reason != "usage_limit" {
		t.Errorf("fallback = %+v, want free -> paid (usage_limit)", fb)
	}
	if want := time.Unix(1796612812, 0).UTC(); !fb.ResetAt.Equal(want) {
		t.Errorf("ResetAt = %v, want the body's exact resets_at %v", fb.ResetAt, want)
	}
}

// CLA-1071: OpenCode Go's monthly cap states when it lifts (retryAfterMs), so an
// in-session fallback must report usage_limit with that reset — the driver marks
// the route until then rather than Stop-sidelining it until RELOAD, which left
// the fleet waiting after the shared cap had already reset.
func TestOpencodeInvokeSwitchesRouteOnGoMonthlyCap(t *testing.T) {
	// The incident event carries no session id; the route walk needs one to resume.
	event := strings.Replace(opencodeGoMonthlyCapEvent, `{"type":"error",`, `{"type":"error","sessionID":"ses_live",`, 1)
	script, logPath := routeStubScript(t, strings.ReplaceAll(event, "'", `'\''`))
	opencodeStub(t, script)

	before := time.Now()
	res, err := (opencode{}).Invoke(context.Background(), Invocation{
		Prompt: "Work.",
		Model:  routeFree,
		Routes: []string{routeFree, routePaid},
	})
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	calls := stubCalls(t, logPath)
	if len(calls) != 2 || !strings.Contains(calls[1], "-s ses_live") || !strings.Contains(calls[1], "--model "+routePaid) {
		t.Fatalf("want the session resumed on the next route; the stub ran:\n%s", strings.Join(calls, "\n"))
	}
	_, finished, fallbacks := RouteFallbacks(res)
	if finished != routePaid || len(fallbacks) != 1 {
		t.Fatalf("route report finished=%q fallbacks=%+v, want the paid route with one fallback", finished, fallbacks)
	}
	fb := fallbacks[0]
	if fb.Route != routeFree || fb.Next != routePaid || fb.Reason != "usage_limit" {
		t.Errorf("fallback = %+v, want free -> paid (usage_limit)", fb)
	}
	want := before.Add(235417000 * time.Millisecond)
	if fb.ResetAt.Before(want) || fb.ResetAt.After(want.Add(time.Minute)) {
		t.Errorf("ResetAt = %v, want at/after %v and within a minute of it, from retryAfterMs", fb.ResetAt, want)
	}
}

// A transient provider error is now a route failure: the next configured route resumes
// the SAME session, because a route that dies transiently would only be retried into
// the same failure on this one.
func TestOpencodeInvokeSwitchesRouteOnATransientProviderError(t *testing.T) {
	script, logPath := routeStubScript(t,
		`{"type":"error","sessionID":"ses_live","error":{"type":"provider.rate-limit","message":"429 Too Many Requests"}}`)
	opencodeStub(t, script)

	console := &bytes.Buffer{}
	res, err := (opencode{}).Invoke(context.Background(), Invocation{
		Prompt:  "Work.",
		Model:   routeFree,
		Routes:  []string{routeFree, routePaid},
		Console: console,
	})
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	calls := stubCalls(t, logPath)
	if len(calls) != 2 {
		t.Fatalf("the stub ran %d times, want 2 (the failed route + one continuation on the next):\n%s", len(calls), strings.Join(calls, "\n"))
	}
	if !strings.Contains(calls[1], "-s ses_live") || !strings.Contains(calls[1], "--model "+routePaid) {
		t.Errorf("the failover did not resume the same session on the next route: %s", calls[1])
	}
	if !strings.Contains(calls[1], "failed with a provider error") {
		t.Errorf("the continuation did not tell the session what happened: %s", calls[1])
	}
	if (opencode{}).IsTransient(res) {
		t.Error("a clean continuation was classified transient")
	}
	if res.ExitCode != 0 {
		t.Errorf("ExitCode = %d, want the continuation's 0", res.ExitCode)
	}
	if res.Tokens != 200 || res.CostUSD != 0.003 {
		t.Errorf("spend = %d tokens / %v, want 200 / 0.003 summed across both routes", res.Tokens, res.CostUSD)
	}
	started, finished, fallbacks := RouteFallbacks(res)
	if started != routeFree || finished != routePaid {
		t.Errorf("route report = %q -> %q, want %q -> %q", started, finished, routeFree, routePaid)
	}
	if len(fallbacks) != 1 || fallbacks[0].Route != routeFree || fallbacks[0].Next != routePaid || fallbacks[0].Reason != routeFailReasonProvider {
		t.Fatalf("fallbacks = %+v, want free -> paid (provider_error)", fallbacks)
	}
	if !fallbacks[0].ResetAt.IsZero() {
		t.Errorf("ResetAt = %v, want zero: the driver owns the error cooldown", fallbacks[0].ResetAt)
	}
	if !strings.Contains(console.String(), "resuming the session on "+routePaid) {
		t.Errorf("console missing the failover line; got:\n%s", console.String())
	}
}

// A session offered ONE route has no failover to take, however it died: a transient end runs once,
// reports no fallback, and leaves the driver's own retry to own it.
func TestOpencodeInvokeOneRouteTransientDoesNotSwitch(t *testing.T) {
	script, logPath := routeStubScript(t,
		`{"type":"error","sessionID":"ses_live","error":{"data":{"statusCode":503},"message":"Service Unavailable"}}`)
	opencodeStub(t, script)

	res, err := (opencode{}).Invoke(context.Background(), Invocation{
		Prompt: "Work.",
		Model:  routeFree,
		Routes: []string{routeFree},
	})
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	if calls := stubCalls(t, logPath); len(calls) != 1 {
		t.Fatalf("the stub ran %d times, want 1 (a one-route list has no failover):\n%s", len(calls), strings.Join(calls, "\n"))
	}
	if !(opencode{}).IsTransient(res) {
		t.Error("the one-route transient end was not classified transient; the test no longer exercises the guard")
	}
	if started, finished, fallbacks := RouteFallbacks(res); started != "" || finished != "" || len(fallbacks) != 0 {
		t.Errorf("a one-route transient reported a route fallback: %q -> %q %+v", started, finished, fallbacks)
	}
}

// A usage limit that ends the session on a route the PROVIDER walk reached is reported exactly as
// the limit walk reports one: otherwise only the route the session moved off would be marked, and
// the next phase would walk straight back into the limited one.
func TestOpencodeInvokeReportsALimitOnAProviderFailoverRoute(t *testing.T) {
	const reset = "2030-02-03T04:05:06Z"
	dir := t.TempDir()
	logPath := filepath.Join(dir, "log")
	opencodeStub(t, `#!/bin/sh
echo "$*" >> "`+logPath+`"
case "$*" in
  *"-s ses_live"*)
    echo '{"type":"error","sessionID":"ses_live","error":{"type":"provider.quota","message":"Usage limit reached. Resets at `+reset+`"}}'
    exit 1
    ;;
  *)
    echo '{"type":"step_finish","sessionID":"ses_live","part":{"type":"step-finish","reason":"stop","tokens":{"total":120,"input":100,"output":20,"reasoning":0,"cache":{"write":0,"read":0}},"cost":0.001}}'
    echo '{"type":"error","sessionID":"ses_live","error":{"data":{"statusCode":503},"message":"Service Unavailable"}}'
    exit 1
    ;;
esac
`)

	res, err := (opencode{}).Invoke(context.Background(), Invocation{
		Prompt: "Work.",
		Model:  routeFree,
		Routes: []string{routeFree, routePaid},
	})
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	if calls := stubCalls(t, logPath); len(calls) != 2 || !strings.Contains(calls[1], "--model "+routePaid) {
		t.Fatalf("want the session resumed on the next route; the stub ran:\n%s", strings.Join(calls, "\n"))
	}
	_, finished, fallbacks := RouteFallbacks(res)
	if finished != routePaid {
		t.Errorf("finished = %q, want %q (the route that ended the session)", finished, routePaid)
	}
	if len(fallbacks) != 2 {
		t.Fatalf("fallbacks = %+v, want the provider failover and the ending route's limit", fallbacks)
	}
	if fb := fallbacks[0]; fb.Route != routeFree || fb.Next != routePaid || fb.Reason != routeFailReasonProvider {
		t.Errorf("fallbacks[0] = %+v, want free -> paid (provider_error)", fb)
	}
	fb := fallbacks[1]
	if fb.Route != routePaid || fb.Next != "" || fb.Reason != "usage_limit" {
		t.Fatalf("fallbacks[1] = %+v, want the ending paid route's usage_limit", fb)
	}
	if got := fb.ResetAt.UTC().Format("2006-01-02T15:04:05Z"); got != reset {
		t.Errorf("ResetAt = %s, want the last route's stated reset %s", got, reset)
	}
}

// A quiet death the resurrection loop could not recover is a dead provider route, not a dead
// session: the next route resumes the same session with the provider-error continuation.
func TestOpencodeInvokeFailsOverAfterAFailedResurrection(t *testing.T) {
	old := opencodeResumeBackoff
	opencodeResumeBackoff = time.Millisecond
	defer func() { opencodeResumeBackoff = old }()

	dir := t.TempDir()
	logPath := filepath.Join(dir, "log")
	opencodeStub(t, `#!/bin/sh
echo "$*" >> "`+logPath+`"
case "$*" in
  *"Confirm you are intact"*)
    echo '{"type":"text","sessionID":"ses_dead","part":{"type":"text","text":"I am fine."}}'
    echo '{"type":"step_finish","sessionID":"ses_dead","part":{"type":"step-finish","reason":"stop","tokens":{"total":900,"input":800,"output":100,"reasoning":0,"cache":{"write":0,"read":0}},"cost":0.001}}'
    ;;
  *"failed with a provider error"*)
    echo '{"type":"tool_use","sessionID":"ses_dead","part":{"type":"tool","tool":"clankerbar_record_progress","id":"c9","state":{"status":"completed","input":{"taskId":"uuid-1","branch":"clanker/x"},"output":"{\"ok\":true}"}}}'
    echo '{"type":"step_finish","sessionID":"ses_dead","part":{"type":"step-finish","reason":"stop","tokens":{"total":80,"input":60,"output":20,"reasoning":0,"cache":{"write":0,"read":0}},"cost":0.002}}'
    ;;
  *)
    echo '{"type":"tool_use","sessionID":"ses_dead","part":{"type":"tool","tool":"clankerbar_claim_task","id":"c0","state":{"status":"completed","input":{"taskId":"uuid-1"},"output":"{\"task\":{\"id\":\"uuid-1\",\"ref\":\"EZY-196\"},\"run\":{\"id\":\"run-1\"}}"}}}'
    echo '{"type":"step_finish","sessionID":"ses_dead","part":{"type":"step-finish","reason":"unknown","tokens":{"input":0,"output":0,"reasoning":0,"cache":{"write":0,"read":0}},"cost":0}}'
    ;;
esac
`)

	res, err := (opencode{}).Invoke(context.Background(), Invocation{
		Prompt: "Work.",
		Model:  routeFree,
		Routes: []string{routeFree, routePaid},
	})
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	calls := stubCalls(t, logPath)
	if len(calls) != 3 {
		t.Fatalf("the stub ran %d times, want 3 (dead run, failed probe, provider failover):\n%s", len(calls), strings.Join(calls, "\n"))
	}
	if !strings.Contains(calls[1], "Confirm you are intact") {
		t.Errorf("the second call was not the resurrection probe: %s", calls[1])
	}
	if !strings.Contains(calls[2], "-s ses_dead") || !strings.Contains(calls[2], "--model "+routePaid) {
		t.Errorf("the quiet death did not resume the session on the next route: %s", calls[2])
	}
	if (opencode{}).ZeroUsageUnknown(res) {
		t.Error("the recovered session still carries the quiet-death marker")
	}
	if res.ExitCode != 0 {
		t.Errorf("ExitCode = %d, want the failover's clean 0", res.ExitCode)
	}
	// Spend sums across the dead run (zero), the probe (900) and the continuation (80).
	if res.Tokens != 980 || res.CostUSD != 0.003 {
		t.Errorf("spend = %d tokens / %v, want 980 / 0.003 across dead run, probe and continuation", res.Tokens, res.CostUSD)
	}
	_, finished, fallbacks := RouteFallbacks(res)
	if finished != routePaid {
		t.Errorf("finished = %q, want %q", finished, routePaid)
	}
	if len(fallbacks) != 1 || fallbacks[0].Reason != routeFailReasonQuiet {
		t.Fatalf("fallbacks = %+v, want one quiet_death failover", fallbacks)
	}
}

// A non-zero exit before the session completed any tool call is a provider death with no work to
// protect: with no session id, the next route starts FRESH on the original prompt.
func TestOpencodeInvokeNoToolExitStartsFreshOnTheNextRoute(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "log")
	opencodeStub(t, `#!/bin/sh
if [ -f "`+logPath+`" ]; then
  echo "$*" >> "`+logPath+`"
  echo '{"type":"tool_use","sessionID":"ses_new","part":{"type":"tool","tool":"clankerbar_record_progress","id":"c1","state":{"status":"completed","input":{"taskId":"uuid-1","branch":"clanker/x"},"output":"{\"ok\":true}"}}}'
  echo '{"type":"step_finish","sessionID":"ses_new","part":{"type":"step-finish","reason":"stop","tokens":{"total":70,"input":50,"output":20,"reasoning":0,"cache":{"write":0,"read":0}},"cost":0.002}}'
else
  echo "$*" > "`+logPath+`"
  echo '{"type":"text","part":{"type":"text","text":"junk tokens then nothing"}}'
  exit 1
fi
`)

	res, err := (opencode{}).Invoke(context.Background(), Invocation{
		Prompt: "Work.",
		Model:  routeFree,
		Routes: []string{routeFree, routePaid},
	})
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	calls := stubCalls(t, logPath)
	if len(calls) != 2 {
		t.Fatalf("the stub ran %d times, want 2 (the no-tool death + a fresh start):\n%s", len(calls), strings.Join(calls, "\n"))
	}
	if strings.Contains(calls[1], "-s ") {
		t.Errorf("a route with no session id was resumed instead of started fresh: %s", calls[1])
	}
	if !strings.Contains(calls[1], "--model "+routePaid) || !strings.Contains(calls[1], "-- Work.") {
		t.Errorf("the fresh start lost the route or the original prompt: %s", calls[1])
	}
	if res.ExitCode != 0 || res.ToolCalls != 1 {
		t.Errorf("ExitCode = %d, ToolCalls = %d; want the fresh route's clean 0 with one completed call", res.ExitCode, res.ToolCalls)
	}
	_, finished, fallbacks := RouteFallbacks(res)
	if finished != routePaid {
		t.Errorf("finished = %q, want %q", finished, routePaid)
	}
	if len(fallbacks) != 1 || fallbacks[0].Reason != routeFailReasonNoTool {
		t.Fatalf("fallbacks = %+v, want one no_tool_exit failover", fallbacks)
	}
}

// A no-tool death that DID name its session resumes it: the transcript is worth keeping even
// though the turn completed no call.
func TestOpencodeInvokeNoToolExitResumesTheNamedSession(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "log")
	opencodeStub(t, `#!/bin/sh
echo "$*" >> "`+logPath+`"
case "$*" in
  *"failed with a provider error"*)
    echo '{"type":"step_finish","sessionID":"ses_live","part":{"type":"step-finish","reason":"stop","tokens":{"total":40,"input":30,"output":10,"reasoning":0,"cache":{"write":0,"read":0}},"cost":0.001}}'
    ;;
  *)
    echo '{"type":"text","sessionID":"ses_live","part":{"type":"text","text":"thinking"}}'
    exit 1
    ;;
esac
`)

	res, err := (opencode{}).Invoke(context.Background(), Invocation{
		Prompt: "Work.",
		Model:  routeFree,
		Routes: []string{routeFree, routePaid},
	})
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	calls := stubCalls(t, logPath)
	if len(calls) != 2 {
		t.Fatalf("the stub ran %d times, want 2:\n%s", len(calls), strings.Join(calls, "\n"))
	}
	if !strings.Contains(calls[1], "-s ses_live") || !strings.Contains(calls[1], "--model "+routePaid) {
		t.Errorf("the named session was not resumed on the next route: %s", calls[1])
	}
	if res.ExitCode != 0 {
		t.Errorf("ExitCode = %d, want the failover's clean 0", res.ExitCode)
	}
	if _, _, fallbacks := RouteFallbacks(res); len(fallbacks) != 1 || fallbacks[0].Reason != routeFailReasonNoTool {
		t.Fatalf("fallbacks = %+v, want one no_tool_exit failover", fallbacks)
	}
}

// A hard Stop on a route that is NOT the last is just a switch: a credit
// exhaustion on the free route's account says nothing about the paid route's.
func TestOpencodeInvokeStopOnANonLastRouteSwitches(t *testing.T) {
	script, logPath := routeStubScript(t,
		`{"type":"error","sessionID":"ses_live","error":{"type":"unknown","message":"You are out of credits"}}`)
	opencodeStub(t, script)

	res, err := (opencode{}).Invoke(context.Background(), Invocation{
		Prompt: "Work.",
		Model:  routeFree,
		Routes: []string{routeFree, routePaid},
	})
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	if calls := stubCalls(t, logPath); len(calls) != 2 {
		t.Fatalf("the stub ran %d times, want 2 — a Stop on a non-last route must switch, not end the session:\n%s", len(calls), strings.Join(calls, "\n"))
	}
	if lim := (opencode{}).DetectLimit(res); lim.Limited {
		t.Errorf("the merged Result is still limited (%+v) after the paid route finished cleanly", lim)
	}
	_, finished, fallbacks := RouteFallbacks(res)
	if finished != routePaid || len(fallbacks) != 1 || fallbacks[0].Reason != "budget_exhausted" {
		t.Errorf("finished=%q fallbacks=%+v, want a paid finish after a budget_exhausted stop", finished, fallbacks)
	}
}

// All routes exhausted: the last route's limit is left on the Result unchanged,
// so the driver's existing branch waits it out or stops the run.
func TestOpencodeInvokeLastRouteLimitStands(t *testing.T) {
	const secondReset = "2026-10-24T09:30:00Z"
	dir := t.TempDir()
	logPath := filepath.Join(dir, "log")
	opencodeStub(t, `#!/bin/sh
echo "$*" >> "`+logPath+`"
case "$*" in
  *"-s ses_live"*)
    echo '{"type":"error","sessionID":"ses_live","error":{"type":"provider.quota","message":"Usage limit reached. Resets at `+secondReset+`"}}'
    exit 1
    ;;
  *)
    echo '{"type":"error","sessionID":"ses_live","error":{"type":"provider.quota","message":"Usage limit reached. Resets at 2026-10-23T00:00:00Z"}}'
    exit 1
    ;;
esac
`)

	res, err := (opencode{}).Invoke(context.Background(), Invocation{
		Prompt: "Work.",
		Model:  routeFree,
		Routes: []string{routeFree, routePaid},
	})
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	if calls := stubCalls(t, logPath); len(calls) != 2 {
		t.Fatalf("the stub ran %d times, want 2 (one switch, then the last route's limit):\n%s", len(calls), strings.Join(calls, "\n"))
	}
	lim := (opencode{}).DetectLimit(res)
	if !lim.Limited {
		t.Fatal("the last route's limit was swallowed; the driver would treat a denied session as a clean one")
	}
	if lim.Stop {
		t.Errorf("the last route's waitable limit became a Stop (%+v)", lim)
	}
	if got := lim.ResetAt.UTC().Format("2006-01-02T15:04:05Z"); got != secondReset {
		t.Errorf("ResetAt = %s, want the LAST route's stated reset %s", got, secondReset)
	}
	_, finished, fallbacks := RouteFallbacks(res)
	if finished != routePaid {
		t.Errorf("finished = %q, want the paid route (the one that ended the session)", finished)
	}
	if len(fallbacks) != 2 || fallbacks[1].Next != "" {
		t.Errorf("fallbacks = %+v, want both routes with the last one having no Next", fallbacks)
	}
}

// A session offered ONE route has no route to switch to, but its limit is still
// reported against that route, so the driver can mark it; no continuation runs.
func TestOpencodeOneRouteLimitIsReported(t *testing.T) {
	const reset = "2030-01-02T03:04:05Z"
	dir := t.TempDir()
	logPath := filepath.Join(dir, "log")
	opencodeStub(t, `#!/bin/sh
echo "$*" >> "`+logPath+`"
echo '{"type":"error","sessionID":"ses_live","error":{"type":"provider.quota","message":"Usage limit reached. Resets at `+reset+`"}}'
exit 1
`)

	res, err := (opencode{}).Invoke(context.Background(), Invocation{Prompt: "Work.", Model: routePaid, Routes: []string{routePaid}})
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	if calls := stubCalls(t, logPath); len(calls) != 1 {
		t.Fatalf("the stub ran %d times, want 1 (no route to switch to):\n%s", len(calls), strings.Join(calls, "\n"))
	}
	if !(opencode{}).DetectLimit(res).Limited {
		t.Fatal("the one route's limit was swallowed")
	}
	started, finished, fallbacks := RouteFallbacks(res)
	if started != routePaid || finished != routePaid {
		t.Errorf("route report %q -> %q, want %q on both ends", started, finished, routePaid)
	}
	if len(fallbacks) != 1 || fallbacks[0].Route != routePaid || fallbacks[0].Next != "" {
		t.Fatalf("fallbacks = %+v, want the one route with no Next", fallbacks)
	}
	if got := fallbacks[0].ResetAt.UTC().Format("2006-01-02T15:04:05Z"); got != reset {
		t.Errorf("ResetAt = %s, want the stated reset %s", got, reset)
	}

	// The same limit on an invocation with no route list reports nothing.
	res, err = (opencode{}).Invoke(context.Background(), Invocation{Prompt: "Work.", Model: routePaid})
	if err != nil {
		t.Fatalf("Invoke (no route list): %v", err)
	}
	if s, f, fb := RouteFallbacks(res); s != "" || f != "" || len(fb) != 0 {
		t.Errorf("no route list reported routes: %q -> %q %+v", s, f, fb)
	}
}

// The single-route pin: adding Routes must not move one byte of the argv a
// config that names one route (or a plain string) produced before.
func TestOpencodeSingleRouteArgvIsUnchanged(t *testing.T) {
	old := opencodeArgs(Invocation{Prompt: "Work.", Model: routeFree})
	same := opencodeArgs(Invocation{Prompt: "Work.", Model: routeFree, Routes: []string{routeFree}})
	want := []string{"run", "--standalone", "--format", "json", "--agent", "build", "--model", routeFree, "--", "Work."}
	if len(old) != len(want) {
		t.Fatalf("argv = %v, want %v", old, want)
	}
	for i := range want {
		if old[i] != want[i] {
			t.Fatalf("argv = %v, want %v", old, want)
		}
	}
	if len(same) != len(old) {
		t.Fatalf("a one-route list changed the argv: %v vs %v", same, old)
	}
	for i := range old {
		if same[i] != old[i] {
			t.Fatalf("a one-route list changed the argv: %v vs %v", same, old)
		}
	}
}

// A clean single-route session reports nothing, so its Raw keeps exactly the
// shape it had before the feature existed.
func TestOpencodeCleanSessionCarriesNoRouteReport(t *testing.T) {
	opencodeStub(t, `#!/bin/sh
echo '{"type":"text","sessionID":"ses_clean","part":{"type":"text","text":"done"}}'
echo '{"type":"step_finish","sessionID":"ses_clean","part":{"type":"step-finish","reason":"stop","tokens":{"total":10,"input":8,"output":2,"reasoning":0,"cache":{"write":0,"read":0}},"cost":0.001}}'
`)

	res, err := (opencode{}).Invoke(context.Background(), Invocation{Prompt: "Work.", Model: routeFree})
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	if started, finished, fallbacks := RouteFallbacks(res); started != "" || finished != "" || len(fallbacks) != 0 {
		t.Errorf("a single-route clean session reported routes: %q -> %q %+v", started, finished, fallbacks)
	}
}

// A discarded oversized event makes the stream untrusted, so a limit event
// parsed after it is not acted on: no continuation runs, no route is reported
// limited, and the Result stays untrusted for the driver's own path (review
// finding 1.review-2.1).
func TestOpencodeInvokeUntrustedStreamDoesNotSwitch(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "log")
	script := `#!/bin/sh
echo "$*" >> "` + logPath + `"
echo '{"type":"text","sessionID":"ses_live","part":{"type":"text","text":"working on the free route"}}'
head -c 17000000 /dev/zero | tr '\0' 'x'
echo
echo '{"type":"error","sessionID":"ses_live","error":{"type":"unknown","message":"You are out of credits"}}'
exit 1
`
	opencodeStub(t, script)

	res, err := (opencode{}).Invoke(context.Background(), Invocation{
		Prompt: "Work.",
		Model:  routeFree,
		Routes: []string{routeFree, routePaid},
	})
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	if res.Untrusted == "" {
		t.Fatal("an oversized event did not mark the Result untrusted; the test no longer exercises the guard")
	}
	if !(opencode{}).DetectLimit(res).Limited {
		t.Fatal("the limit event after the oversized one was not parsed; the test no longer exercises the guard")
	}
	if calls := stubCalls(t, logPath); len(calls) != 1 {
		t.Fatalf("the stub ran %d times, want 1 - an untrusted stream must not switch routes:\n%s", len(calls), strings.Join(calls, "\n"))
	}
	if _, _, fallbacks := RouteFallbacks(res); len(fallbacks) != 0 {
		t.Errorf("an untrusted stream reported route fallbacks: %+v", fallbacks)
	}
}
