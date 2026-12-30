// Command gemini-review-request sends one prepared review request to the
// Gemini API and writes the review text to a file.
//
// The workflow that calls it posts that file, so the command writes it only
// for a complete answer. A refusal is never mistaken for a review: it fails
// with an error titled "Not reviewed by Gemini" that says what Google refused.
//
//	gemini-review-request --request .gemini/request.json --out .gemini/review.md
//
// The key and the model come from GEMINI_API_KEY and GEMINI_MODEL.
package main

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"time"
)

// geminiAPI is the only host that ever receives the key.
const geminiAPI = "https://generativelanguage.googleapis.com"

func main() {
	requestPath := flag.String("request", "", "file with the generateContent request body")
	outPath := flag.String("out", "", "file to write the review text to")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	c := client{
		base:     geminiAPI,
		key:      os.Getenv("GEMINI_API_KEY"),
		model:    os.Getenv("GEMINI_MODEL"),
		http:     newHTTPClient(180 * time.Second),
		attempts: 4,
		wait:     time.Minute,
		log:      os.Stdout,
	}
	if err := run(ctx, c, *requestPath, *outPath); err != nil {
		// One line, so that nothing in it can start a workflow command.
		fmt.Printf("::error title=Not reviewed by Gemini::%s\n", oneLine(err.Error()))
		stop()
		os.Exit(1) //nolint:gocritic // stop has run
	}
}

func run(ctx context.Context, c client, requestPath, outPath string) error {
	if requestPath == "" || outPath == "" {
		return fmt.Errorf("--request and --out are required")
	}
	body, err := os.ReadFile(requestPath)
	if err != nil {
		return fmt.Errorf("read the request: %w", err)
	}
	review, err := c.review(ctx, body)
	if err != nil {
		return err
	}
	if err := os.WriteFile(outPath, []byte(review+"\n"), 0o600); err != nil { //nolint:gosec // G703: the workflow names the file
		return fmt.Errorf("write the review: %w", err)
	}
	return nil
}

// newHTTPClient does not follow redirects, because Go would send the key along.
func newHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout:       timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
