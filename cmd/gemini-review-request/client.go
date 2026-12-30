package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// maxAnswerBytes bounds how much of an answer is read. A review is a few KB.
const maxAnswerBytes = 8 << 20

var modelName = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

type client struct {
	base     string
	key      string
	model    string
	http     *http.Client
	attempts int
	wait     time.Duration
	log      io.Writer
}

// review returns the text of Gemini's review, or an error that says why there
// is none.
//
// It retries only after Google explicitly answers 429 or 5xx. A timeout leaves
// open whether Google did the work, so sending the request again could pay for
// it twice.
func (c client) review(ctx context.Context, request []byte) (string, error) {
	if c.key == "" {
		return "", errors.New("GEMINI_API_KEY is empty")
	}
	if !modelName.MatchString(c.model) {
		return "", errors.New("GEMINI_MODEL is empty or invalid")
	}
	for attempt := 1; ; attempt++ {
		status, answer, err := c.send(ctx, request)
		if err != nil {
			return "", fmt.Errorf("the request ended without an answer and is not repeated: %w", err)
		}
		if status == http.StatusOK {
			return reviewText(answer)
		}
		refusal := parseRefusal(answer)
		fmt.Fprintf(c.log, "Google answered HTTP %d: %s\n", status, refusal.message)
		for _, q := range refusal.quotas {
			fmt.Fprintf(c.log, "Quota %s allows %s, region %s.\n", q.limit, q.value, q.region)
		}
		if status != http.StatusTooManyRequests && status < http.StatusInternalServerError {
			return "", fmt.Errorf("request refused by Google with HTTP %d: %s", status, refusal.message)
		}
		// Waiting cannot lift a quota of zero. The owner of the project has to.
		if q, ok := refusal.zeroQuota(); ok {
			return "", fmt.Errorf("the project behind GEMINI_API_KEY may send 0 requests (%s, region %s); "+
				"check that project and its limits in Google AI Studio", q.limit, q.region)
		}
		if attempt >= c.attempts {
			return "", fmt.Errorf("still HTTP %d from Google after %d tries: %s", status, attempt, refusal.message)
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(c.wait):
		}
	}
}

func (c client) send(ctx context.Context, request []byte) (int, []byte, error) {
	url := c.base + "/v1beta/models/" + c.model + ":generateContent"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(request))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-goog-api-key", c.key)
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswerBytes))
	if err != nil {
		return 0, nil, err
	}
	return resp.StatusCode, answer, nil
}

// reviewText accepts only an answer that Gemini finished. A review that was
// cut off could miss the finding that matters.
func reviewText(answer []byte) (string, error) {
	var parsed struct {
		Candidates []struct {
			FinishReason string `json:"finishReason"`
			Content      struct {
				Parts []struct {
					Text string `json:"text"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal(answer, &parsed); err != nil {
		return "", fmt.Errorf("read Gemini's answer: %w", err)
	}
	if len(parsed.Candidates) == 0 {
		return "", errors.New("no review in the answer from Gemini")
	}
	first := parsed.Candidates[0]
	if first.FinishReason != "STOP" {
		return "", fmt.Errorf("the review from Gemini is incomplete (%q)", first.FinishReason)
	}
	texts := make([]string, 0, len(first.Content.Parts))
	for _, part := range first.Content.Parts {
		texts = append(texts, part.Text)
	}
	text := strings.Join(texts, "\n")
	if strings.TrimSpace(text) == "" {
		return "", errors.New("the review from Gemini is empty")
	}
	return text, nil
}
