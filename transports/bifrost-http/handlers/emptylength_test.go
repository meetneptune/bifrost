package handlers

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	providerUtils "github.com/maximhq/bifrost/core/providers/utils"
	"github.com/maximhq/bifrost/core/schemas"
)

type warnCaptureLogger struct {
	mockLogger
	mu    sync.Mutex
	warns []string
}

func (l *warnCaptureLogger) Warn(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.warns = append(l.warns, fmt.Sprintf(format, args...))
}

func (l *warnCaptureLogger) all() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.warns, "\n")
}

func captureWarnings(t *testing.T) *warnCaptureLogger {
	t.Helper()
	l := &warnCaptureLogger{}
	old := logger
	SetLogger(l)
	t.Cleanup(func() { SetLogger(old) })
	return l
}

func reasoningChunk(text string) *schemas.BifrostStreamChunk {
	chunk := contentChunk("")
	chunk.BifrostChatResponse.Choices[0].Delta = &schemas.ChatStreamResponseChoiceDelta{Reasoning: schemas.Ptr(text)}
	return chunk
}

func lengthFinishChunk() *schemas.BifrostStreamChunk {
	chunk := contentChunk("")
	chunk.BifrostChatResponse.Choices[0].Delta = &schemas.ChatStreamResponseChoiceDelta{}
	chunk.BifrostChatResponse.Choices[0].FinishReason = schemas.Ptr(string(schemas.BifrostFinishReasonLength))
	return chunk
}

// TestEmptyLengthStreamEndsWithNonRetryableError serves, over a real connection, a chat stream that
// thinks and then stops on finish_reason "length" with nothing visible, as gemini-4-neon did six times
// in a row on 2026-12-14. The client must get one output_budget_exhausted error frame and no [DONE],
// not an empty final chunk it would resend unchanged.
func TestEmptyLengthStreamEndsWithNonRetryableError(t *testing.T) {
	warnings := captureWarnings(t)
	chunks := []*schemas.BifrostStreamChunk{reasoningChunk("planning the file"), lengthFinishChunk()}
	resp, body := serveSlowStream(t, schemas.ChatCompletionStreamRequest, 0, chunks, nil)
	if got := warnings.all(); !strings.Contains(got, "outcome="+EmptyLengthErrorCode) || strings.Contains(got, "planning the file") {
		t.Fatalf("want one stall log line without content; got %q", got)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(body, `"code":"`+EmptyLengthErrorCode+`"`) || !strings.Contains(body, EmptyLengthErrorMessage) {
		t.Fatalf("want an %s error frame; got %q", EmptyLengthErrorCode, body)
	}
	if strings.Contains(body, `"code":"server_error"`) || strings.Contains(body, `"finish_reason":"length"`) || strings.Contains(body, "[DONE]") {
		t.Fatalf("want no retryable code, no empty length chunk and no [DONE]; got %q", body)
	}
}

// TestLengthStreamWithContentPassesThrough pins that a stream cut on "length" after visible text is
// left alone: the client keeps the partial answer and the marker.
func TestLengthStreamWithContentPassesThrough(t *testing.T) {
	chunks := []*schemas.BifrostStreamChunk{reasoningChunk("thinking"), contentChunk("partial answer"), lengthFinishChunk()}
	_, body := serveSlowStream(t, schemas.ChatCompletionStreamRequest, 0, chunks, nil)
	if strings.Contains(body, EmptyLengthErrorCode) || !strings.Contains(body, `"finish_reason":"length"`) || !strings.HasSuffix(body, "data: [DONE]\n\n") {
		t.Fatalf("want the length chunk and [DONE] untouched; got %q", body)
	}
}

func TestEmptyLengthGuardCountsToolCallsAsVisible(t *testing.T) {
	var g emptyLengthGuard
	toolChunk := contentChunk("")
	toolChunk.BifrostChatResponse.Choices[0].Delta = &schemas.ChatStreamResponseChoiceDelta{ToolCalls: []schemas.ChatAssistantMessageToolCall{{}}}
	if g.check(toolChunk) != nil || g.check(lengthFinishChunk()) != nil {
		t.Fatal("a stream with a tool call must not be flagged as empty")
	}
}

// BenchmarkEmptyLengthGuardCheck measures the per-chunk cost the guard adds to every chat stream.
func BenchmarkEmptyLengthGuardCheck(b *testing.B) {
	chunk := contentChunk("hello")
	var g emptyLengthGuard
	b.ReportAllocs()
	for b.Loop() {
		_ = g.check(chunk)
	}
}

// TestStallLogLineCarriesIDsAndTokensButNoContent pins the fields of the stall log line for an idle
// timeout: request id, model, session key and token counts, and no prompt, completion or error text.
func TestStallLogLineCarriesIDsAndTokensButNoContent(t *testing.T) {
	warnings := captureWarnings(t)
	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	ctx.SetValue(schemas.BifrostContextKeyRequestID, "req_123")
	ctx.SetValue(chatStreamInfoCtxKey{}, chatStreamInfo{sessionKey: "ses_abc"})
	g := &emptyLengthGuard{}
	_ = g.check(reasoningChunk("secret plan"))
	g.model = "gemini-4-neon"
	err := &schemas.BifrostError{
		Error: &schemas.ErrorField{Code: schemas.Ptr("server_error"), Message: "Error reading stream: " + providerUtils.ErrStreamIdleTimeout.Error(), Error: providerUtils.ErrStreamIdleTimeout},
		ExtraFields: schemas.BifrostErrorExtraFields{
			Provider:    schemas.Vertex,
			BilledUsage: &schemas.BifrostLLMUsage{PromptTokens: 201794, CompletionTokens: 1193, CompletionTokensDetails: &schemas.ChatCompletionTokensDetails{ReasoningTokens: 1130}},
		},
	}
	logChatStreamStall(ctx, g, err, stallOutcome(err))
	got := warnings.all()
	for _, want := range []string{"outcome=stream_idle_timeout", "request_id=req_123", "provider=vertex", "model=gemini-4-neon", "prompt_cache_key=ses_abc", "prompt_tokens=201794", "completion_tokens=1193", "reasoning_tokens=1130", "visible_output=false"} {
		if !strings.Contains(got, want) {
			t.Errorf("log line %q lacks %q", got, want)
		}
	}
	if strings.Contains(got, "secret plan") || strings.Contains(got, "Error reading stream") {
		t.Errorf("log line %q leaks content", got)
	}
}

// TestEmptyLengthGuardLeavesMultiChoiceStreamsAlone pins that one choice's empty length finish does not end
// an n>1 stream: the guard is off when the request asks for several choices, and turns itself off when it
// sees a second choice index.
func TestEmptyLengthGuardLeavesMultiChoiceStreamsAlone(t *testing.T) {
	g := emptyLengthGuard{disabled: true}
	if g.check(lengthFinishChunk()) != nil {
		t.Fatal("an n>1 request must not get the empty-length error")
	}
	var seen emptyLengthGuard
	sibling := contentChunk("answer")
	sibling.BifrostChatResponse.Choices[0].Index = 1
	if seen.check(sibling) != nil || seen.check(lengthFinishChunk()) != nil {
		t.Fatal("a stream with a second choice must not get the empty-length error")
	}
}

func TestEmptyLengthErrorKeepsRawDiagnostics(t *testing.T) {
	var g emptyLengthGuard
	chunk := lengthFinishChunk()
	chunk.BifrostChatResponse.ExtraFields.RawRequest = "raw-req"
	chunk.BifrostChatResponse.ExtraFields.RawResponse = "raw-resp"
	err := g.check(chunk)
	if err == nil || err.ExtraFields.RawRequest != "raw-req" || err.ExtraFields.RawResponse != "raw-resp" {
		t.Fatalf("want raw request and response kept on the error; got %+v", err)
	}
}
