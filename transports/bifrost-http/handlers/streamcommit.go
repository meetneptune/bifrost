package handlers

import (
	"fmt"
	"time"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/lib"
)

// streamCommitWait bounds how long a streaming handler waits for the stream before it commits the SSE response.
var streamCommitWait = 10 * time.Second

type streamResult struct {
	stream chan *schemas.BifrostStreamChunk
	err    *schemas.BifrostError
}

// awaitStream returns getStream's result when it comes within wait; otherwise it returns late with a relay of the stream, or of one error chunk.
func awaitStream(getStream func() (chan *schemas.BifrostStreamChunk, *schemas.BifrostError), requestType schemas.RequestType, wait time.Duration) (stream chan *schemas.BifrostStreamChunk, bifrostErr *schemas.BifrostError, late bool) {
	done := make(chan streamResult, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				if logger != nil {
					logger.Error(fmt.Sprintf("recovered from panic while opening a stream: %s", lib.PanicSummary(r)))
				}
				done <- streamResult{err: lib.StreamProducerPanicError()}
			}
		}()
		s, err := getStream()
		done <- streamResult{stream: s, err: err}
	}()

	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case r := <-done:
		return r.stream, r.err, false
	case <-timer.C:
	}

	relay := make(chan *schemas.BifrostStreamChunk, schemas.DefaultStreamBufferSize)
	go func() {
		defer close(relay)
		r := <-done
		if r.err != nil {
			streamErr := lib.SanitizeBifrostErrorForClient(r.err)
			if streamErr.ExtraFields.RequestType == "" {
				streamErr.ExtraFields.RequestType = requestType
			}
			relay <- &schemas.BifrostStreamChunk{BifrostError: streamErr}
			return
		}
		if r.stream == nil {
			return
		}
		for chunk := range r.stream {
			relay <- chunk
		}
	}()
	return relay, nil, true
}
