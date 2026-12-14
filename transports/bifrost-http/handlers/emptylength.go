package handlers

import (
	"github.com/maximhq/bifrost/core/schemas"
)

// EmptyLengthErrorCode is the code of the error frame sent instead of a chat stream's final chunk when the
// stream ends on finish_reason "length" with no visible output. It is deliberately not server_error: resending
// the same request reproduces the same result, so clients must not retry it unchanged.
const EmptyLengthErrorCode = "output_budget_exhausted"

// EmptyLengthErrorMessage is the message of that error frame.
const EmptyLengthErrorMessage = "The model used its whole output budget on thinking and returned nothing. Try again with less context or lower reasoning effort."

// emptyLengthGuard watches a chat completion stream for visible output (content, refusal, tool calls, audio or
// images; reasoning does not count). The zero value is ready to use.
type emptyLengthGuard struct {
	sawVisibleOutput bool
}

// check returns the error to send in place of chunk when chunk ends the stream on finish_reason "length"
// and no earlier chunk, nor this one, carried visible output. It returns nil for every other chunk.
func (g *emptyLengthGuard) check(chunk *schemas.BifrostStreamChunk) *schemas.BifrostError {
	if chunk == nil || chunk.BifrostChatResponse == nil {
		return nil
	}
	endsOnLength := false
	for i := range chunk.BifrostChatResponse.Choices {
		choice := &chunk.BifrostChatResponse.Choices[i]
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
			Provider:    chunk.BifrostChatResponse.ExtraFields.Provider,
		},
	}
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
