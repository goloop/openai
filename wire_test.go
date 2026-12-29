package openai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/goloop/ai"
)

func webRequest() *ai.Request {
	return &ai.Request{
		Model:    "m",
		Messages: []ai.Message{ai.UserText("hi")},
		Hosted:   []ai.Hosted{{Kind: ai.HostedWebSearch}},
	}
}

// A response that failed after it was accepted is an error, not an empty
// reply.
func TestHostedFailedResponseIsAnError(t *testing.T) {
	c, done := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"id":"r1","status":"failed","output":[],`+
			`"error":{"code":"server_error","message":"model crashed"}}`)
	})
	defer done()

	_, err := c.Generate(context.Background(), webRequest())
	var apiErr *ai.APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("err = %v, want an API error", err)
	}
	if apiErr.Code != "server_error" || apiErr.Message != "model crashed" {
		t.Errorf("error = %+v", apiErr)
	}
}

// A failed response in a stream carries its reason inside the response.
func TestHostedStreamFailureKeepsItsReason(t *testing.T) {
	c, done := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `data: {"type":"response.failed","response":{"status":"failed",`+
			`"error":{"code":"server_error","message":"model crashed"}}}`+"\n\n")
	})
	defer done()

	var got error
	for _, err := range c.Stream(context.Background(), webRequest()) {
		if err != nil {
			got = err
		}
	}
	var apiErr *ai.APIError
	if !errors.As(got, &apiErr) {
		t.Fatalf("err = %v, want an API error", got)
	}
	if apiErr.Code != "server_error" || apiErr.Message != "model crashed" {
		t.Errorf("error = %+v", apiErr)
	}
}

// An error event in a chat stream is returned as it is, not as a cut-off
// stream.
func TestChatStreamErrorEvent(t *testing.T) {
	c, done := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `data: {"choices":[{"delta":{"content":"par"}}]}`+"\n\n"+
			`data: {"error":{"message":"overloaded","type":"server_error","code":"busy"}}`+"\n\n")
	})
	defer done()

	check := func(t *testing.T, got error) {
		t.Helper()
		var apiErr *ai.APIError
		if !errors.As(got, &apiErr) {
			t.Fatalf("err = %v, want an API error", got)
		}
		if apiErr.Message != "overloaded" || apiErr.Type != "server_error" || apiErr.Code != "busy" {
			t.Errorf("error = %+v", apiErr)
		}
	}

	t.Run("shared", func(t *testing.T) {
		var got error
		for _, err := range c.Stream(context.Background(), &ai.Request{
			Model: "m", Messages: []ai.Message{ai.UserText("hi")},
		}) {
			if err != nil {
				got = err
			}
		}
		check(t, got)
	})
	t.Run("native", func(t *testing.T) {
		var got error
		for _, err := range c.ChatCompletionStream(context.Background(), &ChatRequest{Model: "m"}) {
			if err != nil {
				got = err
			}
		}
		check(t, got)
	})
}

// Two calls that share an index and differ by id stay two calls.
func TestStreamToolCallsSharingAnIndex(t *testing.T) {
	c, done := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		for _, line := range []string{
			`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","function":{"name":"one","arguments":"{\"x\":"}}]}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"1}"}}]}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"b","function":{"name":"two","arguments":"{\"y\":2}"}}]}}]}`,
			`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
			`[DONE]`,
		} {
			fmt.Fprintf(w, "data: %s\n\n", line)
		}
	})
	defer done()

	var calls []string
	for ch, err := range c.Stream(context.Background(), &ai.Request{
		Model: "m", Messages: []ai.Message{ai.UserText("hi")},
	}) {
		if err != nil {
			t.Fatal(err)
		}
		if ch.ToolCall != nil {
			calls = append(calls, ch.ToolCall.ID+" "+ch.ToolCall.Name+" "+string(ch.ToolCall.Input))
		}
	}
	want := []string{`a one {"x":1}`, `b two {"y":2}`}
	if strings.Join(calls, "|") != strings.Join(want, "|") {
		t.Errorf("calls = %q, want %q", calls, want)
	}
}

// A replayed call without arguments carries an empty object on both paths.
func TestReplayedToolCallArguments(t *testing.T) {
	req := &ai.Request{Model: "m", Messages: []ai.Message{
		ai.UserText("hi"),
		{Role: ai.RoleAssistant, Parts: []ai.Part{ai.ToolUse{ID: "t1", Name: "now"}}},
		{Role: ai.RoleTool, Parts: []ai.Part{ai.ToolResult{ID: "t1", Content: "noon"}}},
	}}
	c := New("key")

	cr, err := c.chatRequest(req, false)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(cr)
	if !strings.Contains(string(body), `"arguments":"{}"`) {
		t.Errorf("chat request: %s", body)
	}

	req.Messages[1].Parts = []ai.Part{ai.ToolUse{ID: "t1", Name: "now", Input: json.RawMessage("null")}}
	req.Hosted = []ai.Hosted{{Kind: ai.HostedWebSearch}}
	rr, err := c.responsesRequest(req, false)
	if err != nil {
		t.Fatal(err)
	}
	body, _ = json.Marshal(rr)
	if !strings.Contains(string(body), `"arguments":"{}"`) {
		t.Errorf("responses request: %s", body)
	}

	resp, _ := responsesToResponse(&ResponsesResponse{Status: "completed",
		Output: []ResponseOutput{{Type: "function_call", CallID: "c", Name: "now"}}})
	if tu, ok := resp.Parts[0].(ai.ToolUse); !ok || string(tu.Input) != "{}" {
		t.Errorf("parsed call = %+v", resp.Parts[0])
	}
}

func TestEmbedChecksTheReply(t *testing.T) {
	for name, body := range map[string]string{
		"short":      `{"data":[{"index":0,"embedding":[1]}]}`,
		"repeated":   `{"data":[{"index":0,"embedding":[1]},{"index":0,"embedding":[2]}]}`,
		"misplaced":  `{"data":[{"index":0,"embedding":[1]},{"index":5,"embedding":[2]}]}`,
		"null twice": `{"data":[{"index":0,"embedding":null},{"index":0,"embedding":[1]},{"index":1,"embedding":[2]}]}`,
		"empty":      `{"data":[{"index":0,"embedding":[1]},{"index":1,"embedding":[]}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			c, done := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				io.WriteString(w, body)
			})
			defer done()
			if out, err := c.Embed(context.Background(), "m", "a", "b"); err == nil {
				t.Errorf("no error, got %v", out)
			}
		})
	}

	c := New("key")
	if _, err := c.Embeddings(context.Background(), nil); !errors.Is(err, ai.ErrNoRequest) {
		t.Errorf("nil request: %v", err)
	}
}

// Text that was not judged is not reported as clean.
func TestModerateWithoutResult(t *testing.T) {
	c, done := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"id":"m","results":[]}`)
	})
	defer done()

	res, err := c.Moderate(context.Background(), "text")
	if !errors.Is(err, ErrNoModeration) || res != nil {
		t.Errorf("res = %+v, err = %v", res, err)
	}
}

// A result without a verdict is not a verdict of clean.
func TestModerateNeedsVerdict(t *testing.T) {
	for body, clean := range map[string]bool{
		`{"results":[null]}`:              false,
		`{"results":[{}]}`:                false,
		`{"results":[{"flagged":null}]}`:  false,
		`{"results":[{"flagged":false}]}`: true,
	} {
		c, done := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, body)
		})
		res, err := c.Moderate(context.Background(), "text")
		done()
		if clean {
			if err != nil || res == nil || res.Flagged {
				t.Errorf("%s: res = %+v, err = %v", body, res, err)
			}
		} else if !errors.Is(err, ErrNoModeration) || res != nil {
			t.Errorf("%s: res = %+v, err = %v", body, res, err)
		}
	}
}

func TestListsWalkEveryPage(t *testing.T) {
	var asked []string
	c, done := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.RequestURI())
		switch r.URL.Query().Get("after") {
		case "":
			io.WriteString(w, `{"data":[{"id":"b1"},{"id":"b2"}],"has_more":true,"last_id":"b2"}`)
		case "b2":
			io.WriteString(w, `{"data":[{"id":"b3"}],"has_more":true}`)
		case "b3":
			io.WriteString(w, `{"data":[{"id":"b4"}],"has_more":false}`)
		default:
			t.Errorf("unexpected page %s", r.URL.RequestURI())
		}
	})
	defer done()

	batches, err := c.ListBatches(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(batches) != 4 || batches[3].ID != "b4" {
		t.Errorf("batches = %+v", batches)
	}
	if want := "/batches?limit=100&after=b2"; len(asked) != 3 || asked[1] != want {
		t.Errorf("asked = %q, want second %q", asked, want)
	}

	asked = nil
	files, err := c.Files(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 4 || asked[1] != "/files?after=b2" {
		t.Errorf("files = %+v, asked = %q", files, asked)
	}
}

// A server that keeps answering with the same position ends in an error.
func TestListStopsOnARepeatedPosition(t *testing.T) {
	c, done := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"data":[{"id":"b1"}],"has_more":true,"last_id":"b1"}`)
	})
	defer done()

	if _, err := c.ListBatches(context.Background()); err == nil {
		t.Error("no error for a list that never ends")
	}
}
