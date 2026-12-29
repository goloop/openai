package openai

import (
	"context"
	"errors"
)

// ErrNoModeration is returned by Moderate when the reply carries no result.
// The text was not judged, which is not the same as judged clean.
var ErrNoModeration = errors.New("openai: moderation returned no result")

// DefaultModerationModel is used by Moderate when no model is given.
const DefaultModerationModel = "omni-moderation-latest"

// ModerationResult is the classification of one input.
type ModerationResult struct {
	Flagged        bool               `json:"flagged"`
	Categories     map[string]bool    `json:"categories"`
	CategoryScores map[string]float64 `json:"category_scores"`
}

// ModerationResponse is a moderations response.
type ModerationResponse struct {
	ID      string             `json:"id"`
	Model   string             `json:"model"`
	Results []ModerationResult `json:"results"`
}

// Moderate classifies input text and returns its moderation result.
func (c *Client) Moderate(ctx context.Context, input string) (*ModerationResult, error) {
	req := map[string]any{"model": DefaultModerationModel, "input": input}
	// The verdict is read through a pointer: a result that is null or has no
	// flagged field is a missing verdict, and must not pass for a clean one.
	var out struct {
		Results []*struct {
			Flagged        *bool              `json:"flagged"`
			Categories     map[string]bool    `json:"categories"`
			CategoryScores map[string]float64 `json:"category_scores"`
		} `json:"results"`
	}
	if err := c.postJSON(ctx, "/moderations", req, &out); err != nil {
		return nil, err
	}
	if len(out.Results) == 0 || out.Results[0] == nil || out.Results[0].Flagged == nil {
		return nil, ErrNoModeration
	}
	first := out.Results[0]
	return &ModerationResult{
		Flagged:        *first.Flagged,
		Categories:     first.Categories,
		CategoryScores: first.CategoryScores,
	}, nil
}
