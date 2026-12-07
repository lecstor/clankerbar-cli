package harness

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
		// usage_limit_reached and the rolling usage cap wording must each veto it
		// independently.
		{"Fireworks Nexus 5-hour usage cap is NOT transient", Result{ExitCode: 1, UsageReported: true, Stdout: fireworksNexus429Event}, false},
		{"structured usage_limit_reached body is NOT transient", Result{ExitCode: 1, UsageReported: true, Stdout: `{"type":"error","error":{"type":"provider.rate-limit","message":"Rate limited","status":429,"response":{"body":"{\"error\":{\"code\":\"usage_limit_reached\"}}"}}}`}, false},
		{"wording-only 5-hour usage cap is NOT transient", Result{ExitCode: 1, UsageReported: true, Stdout: `{"type":"error","error":{"type":"provider.rate-limit","message":"Your Nexus plan's rolling 5-hour usage cap has been reached.","status":429}}`}, false},
		{"wording-only weekly usage cap is NOT transient", Result{ExitCode: 1, UsageReported: true, Stdout: `{"type":"error","error":{"type":"provider.rate-limit","message":"Your plan's weekly usage cap has been reached.","status":429}}`}, false},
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
