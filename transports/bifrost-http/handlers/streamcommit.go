package handlers

import (
	"fmt"
	"time"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/lib"
)

// streamCommitWait is how long a streaming handler waits for the upstream's first chunk
// before it commits the SSE response. A proxy in front of Bifrost can close a response that
// sends no bytes for a fixed time (Cloudflare: 100-125 s), and a model with a large prompt
// can take longer than that to produce its first token. After this wait the client gets
// heartbeats while the upstream works, and an upstream error arrives as an SSE error event.
var streamCommitWait = 10 * time.Second

type streamResult struct {
	stream chan *schemas.BifrostStreamChunk
	err    *schemas.BifrostError
}

// awaitStream calls getStream and waits up to wait for it to return. When it returns in
// time, awaitStream returns its result and late is false. Otherwise awaitStream returns a
// relay channel at once and late is true: the relay carries the stream's chunks when
// getStream returns, or one error chunk when getStream fails.
func awaitStream(getStream func() (chan *schemas.BifrostStreamChunk, *schemas.BifrostError), wait time.Duration) (stream chan *schemas.BifrostStreamChunk, bifrostErr *schemas.BifrostError, late bool) {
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
			relay <- &schemas.BifrostStreamChunk{BifrostError: lib.SanitizeBifrostErrorForClient(r.err)}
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
