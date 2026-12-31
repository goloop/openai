package openai

import (
	"context"
	"encoding/json"
	"io"
	"iter"
	"net/http"
	"strings"

	"github.com/goloop/ai"
)

// ResponsesRequest is a request to the responses API, OpenAI's newer stateful
// generation endpoint. Input is a plain string or a structured input array.
type ResponsesRequest struct {
	Model           string   `json:"model"`
	Input           any      `json:"input"`
	Instructions    string   `json:"instructions,omitempty"`
	MaxOutputTokens int      `json:"max_output_tokens,omitempty"`
	Temperature     *float64 `json:"temperature,omitempty"`
	TopP            *float64 `json:"top_p,omitempty"`
	Store           *bool    `json:"store,omitempty"`
	Stream          bool     `json:"stream,omitempty"`

	// Tools carries both the caller's functions and the provider's own tools,
	// such as web search. Without it this endpoint cannot be asked to search,
	// which is the reason the shared path uses it at all.
	Tools      []ResponseTool `json:"tools,omitempty"`
	ToolChoice any            `json:"tool_choice,omitempty"`

	// Text is where this endpoint takes the response format, unlike chat
	// completions which takes a response_format of its own.
	Text *ResponseText `json:"text,omitempty"`
}

// ResponseTool is one entry of the tools list. Type selects which of the
// remaining fields apply: "function" uses Name, Description and Parameters,
// while a provider-run tool such as "web_search" uses the fields below them.
type ResponseTool struct {
	Type string `json:"type"`

	Name        string          `json:"name,omitempty"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`

	// Filters narrows a search, and UserLocation biases it.
	Filters      *WebSearchFilters     `json:"filters,omitempty"`
	UserLocation *ResponseUserLocation `json:"user_location,omitempty"`
}

// WebSearchFilters narrows a hosted search. This provider offers a list of
// domains to keep and none to exclude.
type WebSearchFilters struct {
	AllowedDomains []string `json:"allowed_domains,omitempty"`
}

// ResponseUserLocation biases search results towards a place. Type is
// "approximate".
type ResponseUserLocation struct {
	Type     string `json:"type"`
	City     string `json:"city,omitempty"`
	Region   string `json:"region,omitempty"`
	Country  string `json:"country,omitempty"`
	Timezone string `json:"timezone,omitempty"`
}

// ResponseText carries the response format for this endpoint.
type ResponseText struct {
	Format json.RawMessage `json:"format,omitempty"`
}

// ResponsesResponse is a responses API result.
type ResponsesResponse struct {
	ID     string           `json:"id"`
	Model  string           `json:"model"`
	Status string           `json:"status"`
	Output []ResponseOutput `json:"output"`
	Usage  struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`

	// IncompleteDetails says why a response stopped short, when it did.
	IncompleteDetails *IncompleteDetails `json:"incomplete_details,omitempty"`

	// Error says why the response failed, when Status is "failed".
	Error *ResponseError `json:"error,omitempty"`
}

// ResponseError is the reason a response failed after it was accepted.
type ResponseError struct {
	Code    string `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
}

// failure turns a failed response into the error the shared interface
// returns. The HTTP status was 200, so the error has none of its own.
func (r *ResponsesResponse) failure(raw []byte) error {
	e := &ai.APIError{
		Message: "response failed",
		Raw:     append(json.RawMessage(nil), raw...),
	}
	if r.Error != nil {
		e.Type, e.Code = r.Error.Code, r.Error.Code
		if r.Error.Message != "" {
			e.Message = r.Error.Message
		}
	}
	return e
}

// IncompleteDetails says why a response stopped before it was finished.
type IncompleteDetails struct {
	Reason string `json:"reason,omitempty"`
}

// ResponseOutput is one output item from the responses API. Type selects which
// fields apply: "message" carries Content, "function_call" carries CallID,
// Name and Arguments, and a provider-run item such as "web_search_call"
// records work this endpoint did on its own.
type ResponseOutput struct {
	Type      string            `json:"type"`
	ID        string            `json:"id,omitempty"`
	Status    string            `json:"status,omitempty"`
	Role      string            `json:"role,omitempty"`
	Content   []ResponseContent `json:"content,omitempty"`
	CallID    string            `json:"call_id,omitempty"`
	Name      string            `json:"name,omitempty"`
	Arguments string            `json:"arguments,omitempty"`
}

// ResponseContent is one content part of a message output item.
type ResponseContent struct {
	Type        string               `json:"type"`
	Text        string               `json:"text,omitempty"`
	Annotations []ResponseAnnotation `json:"annotations,omitempty"`
}

// ResponseAnnotation marks a stretch of output text. A "url_citation" names a
// source a hosted search used.
type ResponseAnnotation struct {
	Type       string `json:"type"`
	URL        string `json:"url,omitempty"`
	Title      string `json:"title,omitempty"`
	StartIndex int    `json:"start_index,omitempty"`
	EndIndex   int    `json:"end_index,omitempty"`
}

// Text returns the concatenation of the output's text segments.
func (r *ResponsesResponse) Text() string {
	var single string
	count, size := 0, 0
	for _, o := range r.Output {
		for _, ct := range o.Content {
			if ct.Type == "output_text" && ct.Text != "" {
				single = ct.Text
				count++
				size += len(ct.Text)
			}
		}
	}
	if count <= 1 {
		return single
	}
	var b strings.Builder
	b.Grow(size)
	for _, o := range r.Output {
		for _, ct := range o.Content {
			if ct.Type == "output_text" {
				b.WriteString(ct.Text)
			}
		}
	}
	return b.String()
}

// CreateResponse sends a request to the responses API.
func (c *Client) CreateResponse(ctx context.Context, req *ResponsesRequest) (*ResponsesResponse, error) {
	if req == nil {
		return nil, ai.ErrNoRequest
	}
	var out ResponsesResponse
	if err := c.postJSON(ctx, "/responses", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ResponseStreamEvent is one server-sent event of a streaming responses
// request. Type names the event and selects which fields apply:
//
//   - text: "response.output_text.delta" (Delta);
//   - tool call: "response.output_item.added" announces the call (Item, with
//     its name and call_id), "response.function_call_arguments.delta" streams
//     the JSON arguments (Delta, keyed by ItemID), and
//     "response.function_call_arguments.done" carries the full Arguments;
//   - result: "response.completed"/"response.incomplete" (Response);
//   - failure: "response.failed"/"error" (Message, Code).
type ResponseStreamEvent struct {
	Type        string             `json:"type"`
	Delta       string             `json:"delta"`
	Arguments   string             `json:"arguments"`
	ItemID      string             `json:"item_id"`
	OutputIndex int                `json:"output_index"`
	Item        *ResponseItem      `json:"item"`
	Response    *ResponsesResponse `json:"response"`
	Message     string             `json:"message"`
	Code        string             `json:"code"`

	// Annotation carries one source, on a
	// "response.output_text.annotation.added" event.
	Annotation *ResponseAnnotation `json:"annotation,omitempty"`
}

// ResponseItem is an output item announced by a "response.output_item.added"
// event. For a function call it carries the call's ID, name and the arguments
// accumulated so far.
type ResponseItem struct {
	Type      string `json:"type"`
	ID        string `json:"id"`
	CallID    string `json:"call_id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// openResponsesStream opens the streaming /responses connection for a request.
// The caller owns the returned response body.
func (c *Client) openResponsesStream(ctx context.Context, req *ResponsesRequest) (*http.Response, error) {
	if req == nil {
		return nil, ai.ErrNoRequest
	}
	r := *req // do not mutate the caller's request
	r.Stream = true
	body, err := json.Marshal(&r)
	if err != nil {
		return nil, err
	}
	h := c.headers()
	h.Set("accept", "text/event-stream")
	resp, err := c.opts.DoStream(ctx, http.MethodPost, c.opts.BaseURL+"/responses", body, h)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		data, _ := readLimited(resp.Body, maxJSONBytes)
		resp.Body.Close()
		return nil, parseError(resp.StatusCode, data)
	}
	return resp, nil
}

// ResponsesStream sends a streaming responses request and yields each raw event
// as it arrives. Text deltas come as "response.output_text.delta" events; the
// final "response.completed" event carries the full result and token usage.
func (c *Client) ResponsesStream(ctx context.Context, req *ResponsesRequest) iter.Seq2[ResponseStreamEvent, error] {
	return func(yield func(ResponseStreamEvent, error) bool) {
		resp, err := c.openResponsesStream(ctx, req)
		if err != nil {
			yield(ResponseStreamEvent{}, err)
			return
		}
		defer resp.Body.Close()

		for data, err := range ai.SSEEvents(resp.Body) {
			if err != nil {
				yield(ResponseStreamEvent{}, err)
				return
			}
			// The responses API has no [DONE] sentinel; some gateways still
			// emit one, so tolerate it.
			if data == "[DONE]" {
				return
			}
			var ev ResponseStreamEvent
			if e := json.Unmarshal([]byte(data), &ev); e != nil {
				yield(ResponseStreamEvent{}, e)
				return
			}
			if !yield(ev, nil) {
				return
			}
			// Nothing follows a terminal event, so the stream does not wait
			// for the server to close the connection.
			if isTerminalResponseEvent(ev.Type) {
				return
			}
		}

		// A stream that ended without a terminal event (response.completed,
		// response.incomplete, response.failed or error) was truncated.
		yield(ResponseStreamEvent{}, io.ErrUnexpectedEOF)
	}
}

// isTerminalResponseEvent reports whether a responses stream event type ends
// the stream, so a stream that stops without one can be flagged as truncated.
func isTerminalResponseEvent(typ string) bool {
	switch typ {
	case "response.completed", "response.incomplete",
		"response.failed", "error":
		return true
	default:
		return false
	}
}
