package handlers

import (
	"net/http"
	"strings"
	"testing"

	"github.com/maximhq/bifrost/core/schemas"
)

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
	chunks := []*schemas.BifrostStreamChunk{reasoningChunk("planning the file"), lengthFinishChunk()}
	resp, body := serveSlowStream(t, schemas.ChatCompletionStreamRequest, 0, chunks, nil)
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
