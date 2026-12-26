package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// loopCadence and eventCadence tell a booting supervisor what will make it tick.
const (
	loopCadence = `Your session stays alive across ticks. After this setup, a /loop command
will be sent that runs your tick behavior at a fixed interval. Each iteration
of the loop should execute your role's tick steps as defined below.`

	eventCadence = `Your session stays alive across ticks. vroom-dispatch prompts you for one tick
when something you act on changes, and after a long quiet period. Execute your
role's tick steps once per prompt, starting with the heartbeat, which is how
vroom-dispatch knows you received it. Never start a /loop of your own.`
)

// recreateSession creates a supervisor's session and replaces what is recorded
// about the old one. agm refuses to create it while the old one still exists,
// which is the case when the check that called it dead was what failed. On the
// clock the old /loop then keeps ticking, but with event wakes a forgotten
// session has nobody left to wake it, so its entry is put back. An entry with a
// /loop is put back only when agm says that the session is still there.
func recreateSession(ctx context.Context, home string, sup supervisor, state *sessionState, model string) {
	old, recorded := state.Sessions[sup.Name]
	delete(state.Sessions, sup.Name)
	err := createAndBootSession(ctx, home, sup, state, model)
	if err != nil && recorded && state.waker != nil && (!old.LoopSent || strings.Contains(err.Error(), "already exists")) {
		state.Sessions[sup.Name] = old
	}
}

// sendBootPrompt sends the full SKILL + protocol content as the initial message.
// This large static payload gets cached by Claude's prompt cache, making subsequent
// tick iterations cheap (the boot context is already in the conversation).
func sendBootPrompt(home string, sup supervisor, eventWakes bool) {
	protocolData, err := os.ReadFile(filepath.Join(home, ".agm", "vroom", "skills", "protocol.md"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "    %s: read protocol: %v\n", sup.Name, err)
		return
	}
	skillData, err := os.ReadFile(filepath.Join(home, ".agm", "vroom", "skills", sup.SkillFile))
	if err != nil {
		fmt.Fprintf(os.Stderr, "    %s: read skill: %v\n", sup.Name, err)
		return
	}

	cadence, next := loopCadence, "A /loop command will start your tick cycle shortly."
	if eventWakes {
		cadence, next = eventCadence, "Your first wake follows shortly."
	}

	bootPrompt := fmt.Sprintf(`You are %s, a VROOM supervisor running as a persistent session.

%s

=== SHARED PROTOCOL ===
%s

=== YOUR ROLE ===
%s

=== INITIAL SETUP ===
1. Run: mkdir -p ~/.agm/vroom/heartbeat
2. Write your initial heartbeat: agm supervisor heartbeat --id %s --primary-for %s --tertiary-for %s
3. Confirm you are ready and summarize your role.

%s`,
		sup.ID,
		cadence,
		string(protocolData),
		string(skillData),
		sup.ID, sup.PrimaryFor, sup.TertiaryFor,
		next)

	fmt.Printf("    %s: sending boot prompt (%d bytes)...\n", sup.Name, len(bootPrompt))
	cmd := exec.Command("agm", "send", "msg", sup.Name,
		"--sender", "vroom-dispatch",
		"--autonomous",
		"--prompt", bootPrompt)
	cmd.Env = scrubAPIKey(os.Environ())
	if output, err := cmd.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "    %s: boot send failed: %v\n%s\n", sup.Name, err, string(output))
	} else {
		fmt.Printf("    %s: boot prompt sent\n", sup.Name)
	}
}
