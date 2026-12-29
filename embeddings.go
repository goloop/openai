package openai

import (
	"context"
	"fmt"

	"github.com/goloop/ai"
)

// EmbeddingRequest is an embeddings request.
type EmbeddingRequest struct {
	Model          string   `json:"model"`
	Input          []string `json:"input"`
	Dimensions     int      `json:"dimensions,omitempty"`
	EncodingFormat string   `json:"encoding_format,omitempty"`
	User           string   `json:"user,omitempty"`
}

// EmbeddingResponse is an embeddings response.
type EmbeddingResponse struct {
	Object string      `json:"object"`
	Model  string      `json:"model"`
	Data   []Embedding `json:"data"`
	Usage  struct {
		PromptTokens int `json:"prompt_tokens"`
		TotalTokens  int `json:"total_tokens"`
	} `json:"usage"`
}

// Embedding is one embedding vector.
type Embedding struct {
	Index     int       `json:"index"`
	Embedding []float64 `json:"embedding"`
}

// Embeddings returns embedding vectors for the request's inputs.
func (c *Client) Embeddings(ctx context.Context, req *EmbeddingRequest) (*EmbeddingResponse, error) {
	if req == nil {
		return nil, ai.ErrNoRequest
	}
	var out EmbeddingResponse
	if err := c.postJSON(ctx, "/embeddings", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Embed is a convenience that returns the embedding vectors for the given
// inputs, in order.
func (c *Client) Embed(ctx context.Context, model string, input ...string) ([][]float64, error) {
	resp, err := c.Embeddings(ctx, &EmbeddingRequest{Model: model, Input: input})
	if err != nil {
		return nil, err
	}
	// One vector per input, each in its place. A short or misnumbered reply
	// would otherwise leave holes that look like vectors to the caller.
	out := make([][]float64, len(input))
	seen := make([]bool, len(input))
	for _, e := range resp.Data {
		if e.Index < 0 || e.Index >= len(out) || seen[e.Index] {
			return nil, fmt.Errorf(
				"openai: embedding index %d does not match %d inputs",
				e.Index, len(input))
		}
		if len(e.Embedding) == 0 {
			return nil, fmt.Errorf("openai: empty embedding for input %d", e.Index)
		}
		seen[e.Index] = true
		out[e.Index] = e.Embedding
	}
	for i, ok := range seen {
		if !ok {
			return nil, fmt.Errorf("openai: no embedding for input %d", i)
		}
	}
	return out, nil
}
