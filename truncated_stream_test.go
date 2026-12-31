package openai

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/goloop/ai"
)

// streamOf serves the given SSE lines and runs Stream over them, returning
// the tool calls handed out, whether Done was reported and the final error.
func streamOf(t *testing.T, events []string) (calls []*ai.ToolUse, doneSeen bool, err error) {
	t.Helper()
	c, done := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		for _, line := range events {
			io.WriteString(w, line+"\n")
		}
	})
	defer done()

	for chunk, e := range c.Stream(context.Background(), &ai.Request{
		Model: "m", Messages: []ai.Message{ai.UserText("hi")},
	}) {
		if e != nil {
			return calls, doneSeen, e
		}
		if chunk.ToolCall != nil {
			calls = append(calls, chunk.ToolCall)
		}
		if chunk.Done {
			doneSeen = true
		}
	}
	return calls, doneSeen, nil
}

// A stream cut off in the middle of a tool call must not hand out the
// half-built call, and must not report Done: the consumer gets an error
// before anything it could act on.
func TestStreamCutOffKeepsOpenToolCall(t *testing.T) {
	calls, doneSeen, err := streamOf(t, []string{
		`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call1",` +
			`"function":{"name":"action","arguments":"{\"x\":"}}]}}]}`, ``,
		// connection ends here - no finish_reason, no [DONE]
	})
	if len(calls) != 0 {
		t.Errorf("got %d tool calls from a cut-off stream, want none", len(calls))
	}
	if doneSeen {
		t.Error("a cut-off stream reported Done")
	}
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("err = %v, want ErrUnexpectedEOF", err)
	}
}

// A stream cut off after only a text delta is an error too, not a success
// with a shorter answer.
func TestStreamCutOffAfterText(t *testing.T) {
	_, doneSeen, err := streamOf(t, []string{
		`data: {"choices":[{"index":0,"delta":{"content":"Hel"}}]}`, ``,
	})
	if doneSeen {
		t.Error("a cut-off stream reported Done")
	}
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("err = %v, want ErrUnexpectedEOF", err)
	}
}

// A finish_reason marks the answer complete even when the [DONE] sentinel
// that should follow it never arrives.
func TestStreamFinishReasonWithoutDoneIsComplete(t *testing.T) {
	_, doneSeen, err := streamOf(t, []string{
		`data: {"choices":[{"index":0,"delta":{"content":"Hello"},"finish_reason":"stop"}]}`, ``,
	})
	if err != nil {
		t.Fatalf("err = %v, want none", err)
	}
	if !doneSeen {
		t.Error("a stream with a finish_reason did not report Done")
	}
}

// Tool arguments that are not valid JSON are an error before any call is
// handed out, even when the stream ends properly.
func TestStreamInvalidToolArgumentsAreAnError(t *testing.T) {
	calls, _, err := streamOf(t, []string{
		`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call1",` +
			`"function":{"name":"action","arguments":"{\"x\":"}}]},"finish_reason":"tool_calls"}]}`, ``,
		`data: [DONE]`, ``,
	})
	if len(calls) != 0 {
		t.Errorf("got %d tool calls with invalid arguments, want none", len(calls))
	}
	if err == nil {
		t.Error("invalid tool arguments were not reported")
	}
}

// Calls that share an index and take turns are told apart by their ids.
func TestStreamInterleavedToolCalls(t *testing.T) {
	part := func(id, args string) string {
		return `data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"` + id +
			`","function":{"name":"f_` + id + `","arguments":` + args + `}}]}}]}`
	}
	calls, _, err := streamOf(t, []string{
		part("a", `"{\"x\":"`), ``,
		part("b", `"{}"`), ``,
		part("a", `"1}"`), ``,
		`data: {"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`, ``,
		`data: [DONE]`, ``,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 || calls[0].ID != "a" || string(calls[0].Input) != `{"x":1}` ||
		calls[1].ID != "b" || string(calls[1].Input) != `{}` {
		t.Fatalf("calls = %+v", calls)
	}
}

// The responses stream ends with its terminal event, not with the connection:
// a server that keeps it open must not hold the caller.
func TestResponsesStreamEndsAtTerminalEvent(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\"}\n\n")
		w.(http.Flusher).Flush()
		<-release
	}))
	defer srv.Close()
	defer close(release)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var last ai.Chunk
	for chunk, err := range New("k", WithBaseURL(srv.URL)).Stream(ctx, &ai.Request{
		Model: "m", Messages: []ai.Message{ai.UserText("hi")},
		Hosted: []ai.Hosted{{Kind: ai.HostedWebSearch}},
	}) {
		if err != nil {
			t.Fatal(err)
		}
		last = chunk
	}
	if !last.Done || last.Usage == nil {
		t.Errorf("last chunk = %+v, want Done with usage", last)
	}
}
