package handlers

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/lib"
	"github.com/valyala/fasthttp"
)

func serveSlowStream(t *testing.T, requestType schemas.RequestType, delay time.Duration, chunks []*schemas.BifrostStreamChunk, streamErr *schemas.BifrostError) (*http.Response, string) {
	t.Helper()
	old := streamCommitWait
	streamCommitWait = 50 * time.Millisecond
	t.Cleanup(func() { streamCommitWait = old })

	handler := func(reqCtx *fasthttp.RequestCtx) {
		h := &CompletionHandler{config: &lib.Config{}}
		base, cancel := context.WithCancel(context.Background())
		bifrostCtx := schemas.NewBifrostContext(base, schemas.NoDeadline)
		getStream := func() (chan *schemas.BifrostStreamChunk, *schemas.BifrostError) {
			time.Sleep(delay)
			if streamErr != nil {
				return nil, streamErr
			}
			stream := make(chan *schemas.BifrostStreamChunk, len(chunks))
			for _, chunk := range chunks {
				stream <- chunk
			}
			close(stream)
			return stream, nil
		}
		h.handleStreamingResponse(reqCtx, bifrostCtx, requestType, getStream, cancel)
	}

	serverConn, clientConn := net.Pipe()
	t.Cleanup(func() { clientConn.Close() })
	go func() { _ = fasthttp.ServeConn(serverConn, handler) }()
	if err := clientConn.SetDeadline(time.Now().Add(30 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := clientConn.Write([]byte("POST /v1/chat/completions HTTP/1.1\r\nHost: test\r\n\r\n")); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(clientConn), nil)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, string(body)
}

func TestSlowStreamSendsHeartbeatsBeforeFirstChunk(t *testing.T) {
	resp, body := serveSlowStream(t, schemas.ChatCompletionStreamRequest, 1500*time.Millisecond, []*schemas.BifrostStreamChunk{contentChunk("hello")}, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("status %d, content type %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	heartbeat := strings.Index(body, ": heartbeat")
	content := strings.Index(body, "hello")
	if heartbeat < 0 || content < heartbeat || !strings.HasSuffix(body, "data: [DONE]\n\n") {
		t.Fatalf("want a heartbeat, then the chunk, then [DONE]; got %q", body)
	}
}

func TestSlowStreamErrorArrivesAsErrorEvent(t *testing.T) {
	streamErr := &schemas.BifrostError{StatusCode: schemas.Ptr(429), Error: &schemas.ErrorField{Message: "quota exhausted"}}
	resp, body := serveSlowStream(t, schemas.ChatCompletionStreamRequest, 200*time.Millisecond, nil, streamErr)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d, want 200 because the stream committed before the error", resp.StatusCode)
	}
	if !strings.Contains(body, "quota exhausted") || strings.Contains(body, "[DONE]") {
		t.Fatalf("want the error frame and no [DONE]; got %q", body)
	}
}

func TestFastStreamErrorKeepsHTTPStatus(t *testing.T) {
	streamErr := &schemas.BifrostError{StatusCode: schemas.Ptr(429), Error: &schemas.ErrorField{Message: "quota exhausted"}}
	resp, body := serveSlowStream(t, schemas.ChatCompletionStreamRequest, 0, nil, streamErr)
	if resp.StatusCode != http.StatusTooManyRequests || !strings.Contains(body, "quota exhausted") {
		t.Fatalf("status %d body %q, want 429 with the error", resp.StatusCode, body)
	}
}

func TestSlowResponsesStreamErrorIsNamedErrorEvent(t *testing.T) {
	streamErr := &schemas.BifrostError{StatusCode: schemas.Ptr(500), Error: &schemas.ErrorField{Message: "upstream failed"}}
	_, body := serveSlowStream(t, schemas.ResponsesStreamRequest, 200*time.Millisecond, nil, streamErr)
	if !strings.Contains(body, "event: error\n") {
		t.Fatalf("want an event: error frame on the Responses stream; got %q", body)
	}
}
