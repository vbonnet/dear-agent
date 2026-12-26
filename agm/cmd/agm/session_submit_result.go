package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"
	"github.com/vbonnet/dear-agent/agm/internal/ops"
)

var submitResultFile string

var sessionSubmitResultCmd = &cobra.Command{
	Use:   "submit-result",
	Short: "Hand in the typed result of this session's task",
	Long: `Hand in the result of the task this session was given, as JSON.

Run it once from inside the session, when the task is finished. Whoever started
the session then reads fields instead of terminal text. Running it again
replaces the earlier result. MCP clients have the same operation as
agm_submit_result.

The session is the one whose tmux pane this runs in, or else the one named by
AGM_SESSION_NAME. Set session_id only when AGM cannot tell; a session_id that
names a different session is refused.

Fields:
  status         done, done_with_concerns or failed (required)
  summary        what changed, in a few sentences (required)
  pull_requests  full https URLs
  evidence       checks you ran: check, command, outcome (passed, failed, skipped)
  concerns       required for done_with_concerns
  blocker        required for failed

Examples:
  agm session submit-result <<'JSON'
  {
    "status": "done",
    "summary": "Bounded the retry loop and added a regression test.",
    "pull_requests": ["https://github.com/owner/repo/pull/12"],
    "evidence": [{"check": "unit tests", "command": "go test ./...", "outcome": "passed"}]
  }
  JSON

  agm session submit-result --file result.json`,
	Args: cobra.NoArgs,
	RunE: runSessionSubmitResult,
}

func init() {
	sessionCmd.AddCommand(sessionSubmitResultCmd)
	sessionSubmitResultCmd.Flags().StringVar(&submitResultFile, "file", "",
		"Read the result from this file instead of standard input")
}

func runSessionSubmitResult(cmd *cobra.Command, _ []string) error {
	input := cmd.InOrStdin()
	if submitResultFile != "" {
		f, err := os.Open(submitResultFile)
		if err != nil {
			return fmt.Errorf("open result file: %w", err)
		}
		defer func() { _ = f.Close() }()
		input = f
	}
	caller, err := ops.CallerSession()
	if err != nil {
		return handleError(err)
	}
	req, err := decodeSubmitResult(input, caller)
	if err != nil {
		return handleError(err)
	}

	opCtx, cleanup, err := newOpContextWithStorage()
	if err != nil {
		return fmt.Errorf("failed to connect to Dolt storage: %w", err)
	}
	defer cleanup()
	opCtx.Context = cmd.Context()

	result, opErr := ops.SubmitWorkerResult(opCtx, req)
	if opErr != nil {
		return handleError(opErr)
	}
	return printResult(result, func() {
		fmt.Printf("Recorded result %q for session %s.\n", result.Status, result.Name)
	})
}

// decodeSubmitResult refuses unknown fields, so a misspelled one is corrected
// by the caller rather than silently dropped.
func decodeSubmitResult(r io.Reader, callerSession string) (*ops.SubmitWorkerResultRequest, error) {
	decoder := json.NewDecoder(r)
	decoder.DisallowUnknownFields()
	var req ops.SubmitWorkerResultRequest
	if err := decoder.Decode(&req); err != nil {
		return nil, ops.ErrInvalidInput("result", fmt.Sprintf("the result is not valid JSON for this command: %v. See agm session submit-result --help for the fields.", err))
	}
	req.CallerSession = callerSession
	return &req, nil
}
