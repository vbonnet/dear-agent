package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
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
