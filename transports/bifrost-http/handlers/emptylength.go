package handlers

import (
	"errors"
	"strings"

	providerUtils "github.com/maximhq/bifrost/core/providers/utils"
	"github.com/maximhq/bifrost/core/schemas"
)

// EmptyLengthErrorCode is the code of the error frame sent instead of a chat stream's final chunk when the
// stream ends on finish_reason "length" with no visible output. It is deliberately not server_error: resending
// the same request reproduces the same result, so clients must not retry it unchanged.
const EmptyLengthErrorCode = "output_budget_exhausted"

// EmptyLengthErrorMessage is the message of that error frame.
const EmptyLengthErrorMessage = "The model used its whole output budget on thinking and returned nothing. Try again with less context or lower reasoning effort."

// streamIdleTimeoutOutcome names an upstream stream idle timeout in the stall log line.
const streamIdleTimeoutOutcome = "stream_idle_timeout"

// chatStreamInfoCtxKey carries a chatStreamInfo from the chat handler to the stream producer.
type chatStreamInfoCtxKey struct{}

// chatStreamInfo is what the stream producer needs from a chat request: its prompt_cache_key for the
// stall log line, and whether it asked for more than one choice, which turns the empty-length guard off.
type chatStreamInfo struct {
	sessionKey  string
	multiChoice bool
}

// emptyLengthGuard watches a chat completion stream for visible output (content, refusal, tool calls, audio or
// images; reasoning does not count) and keeps the model and the latest usage for the stall log line.
// The zero value is ready to use.
type emptyLengthGuard struct {
	disabled         bool // set for n>1 streams, where one choice's length finish does not end the stream
	sawVisibleOutput bool
	model            string
	usage            *schemas.BifrostLLMUsage
}

// check returns the error to send in place of chunk when chunk ends the stream on finish_reason "length"
// and no earlier chunk, nor this one, carried visible output. It returns nil for every other chunk.
func (g *emptyLengthGuard) check(chunk *schemas.BifrostStreamChunk) *schemas.BifrostError {
	if g.disabled || chunk == nil || chunk.BifrostChatResponse == nil {
		return nil
	}
	resp := chunk.BifrostChatResponse
	if resp.Model != "" {
		g.model = resp.Model
	}
	if resp.Usage != nil {
		g.usage = resp.Usage
	}
	endsOnLength := false
	for i := range resp.Choices {
		choice := &resp.Choices[i]
		if choice.Index != 0 {
			// More than one choice is streaming; a sibling may still answer.
			g.disabled = true
			return nil
		}
		if choice.ChatStreamResponseChoice != nil && hasVisibleDelta(choice.ChatStreamResponseChoice.Delta) {
			g.sawVisibleOutput = true
		}
		if choice.FinishReason != nil && *choice.FinishReason == string(schemas.BifrostFinishReasonLength) {
			endsOnLength = true
		}
	}
	if !endsOnLength || g.sawVisibleOutput {
		return nil
	}
	return &schemas.BifrostError{
		IsBifrostError: true,
		StatusCode:     schemas.Ptr(400),
		Error: &schemas.ErrorField{
			Type:    schemas.Ptr("invalid_request_error"),
			Code:    schemas.Ptr(EmptyLengthErrorCode),
			Message: EmptyLengthErrorMessage,
		},
		ExtraFields: schemas.BifrostErrorExtraFields{
			RequestType: schemas.ChatCompletionStreamRequest,
			Provider:    resp.ExtraFields.Provider,
			RawRequest:  resp.ExtraFields.RawRequest,
			RawResponse: resp.ExtraFields.RawResponse,
		},
	}
}

// stallOutcome names how a chat stream ended without an answer, for the stall log line: the empty-length
// code, an upstream idle timeout, or the error's code or type. It returns "" for a chunk that is not an error.
func stallOutcome(err *schemas.BifrostError) string {
	if err == nil || err.Error == nil {
		return ""
	}
	if err.Error.Code != nil && *err.Error.Code == EmptyLengthErrorCode {
		return EmptyLengthErrorCode
	}
	if errors.Is(err.Error.Error, providerUtils.ErrStreamIdleTimeout) || strings.Contains(err.Error.Message, providerUtils.ErrStreamIdleTimeout.Error()) {
		return streamIdleTimeoutOutcome
	}
	if err.Error.Code != nil && *err.Error.Code != "" {
		return *err.Error.Code
	}
	if err.Error.Type != nil && *err.Error.Type != "" {
		return *err.Error.Type
	}
	return "error"
}

// logChatStreamStall logs one line for a chat stream that ended on an error frame (an empty length ending,
// an idle timeout, any other stream error): request id, model, session key and token counts. It never logs
// prompt, completion or error message text.
func logChatStreamStall(bifrostCtx *schemas.BifrostContext, g *emptyLengthGuard, err *schemas.BifrostError, outcome string) {
	if logger == nil {
		return
	}
	requestID, _ := bifrostCtx.Value(schemas.BifrostContextKeyRequestID).(string)
	info, _ := bifrostCtx.Value(chatStreamInfoCtxKey{}).(chatStreamInfo)
	model := g.model
	if model == "" {
		model = err.ExtraFields.OriginalModelRequested
	}
	usage := g.usage
	if err.ExtraFields.BilledUsage != nil {
		usage = err.ExtraFields.BilledUsage
	}
	var prompt, completion, reasoning int
	if usage != nil {
		prompt, completion = usage.PromptTokens, usage.CompletionTokens
		reasoning = usage.ReasoningTokens
		if usage.CompletionTokensDetails != nil && usage.CompletionTokensDetails.ReasoningTokens > 0 {
			reasoning = usage.CompletionTokensDetails.ReasoningTokens
		}
	}
	logger.Warn("chat stream ended without an answer: outcome=%s request_id=%s provider=%s model=%s prompt_cache_key=%s prompt_tokens=%d completion_tokens=%d reasoning_tokens=%d visible_output=%t",
		outcome, requestID, err.ExtraFields.Provider, model, info.sessionKey, prompt, completion, reasoning, g.sawVisibleOutput)
}

func hasVisibleDelta(d *schemas.ChatStreamResponseChoiceDelta) bool {
	if d == nil {
		return false
	}
	return (d.Content != nil && *d.Content != "") ||
		(d.Refusal != nil && *d.Refusal != "") ||
		len(d.ToolCalls) > 0 ||
		d.Audio != nil ||
		len(d.Images) > 0
}
