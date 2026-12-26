package commands

import (
	"strings"
	"testing"
)

func TestCoordStatusAndStopFailUntilImplemented(t *testing.T) {
	for name, run := range map[string]func() error{
		"status": func() error { return coordStatusCmd.RunE(coordStatusCmd, nil) },
		"stop":   func() error { return coordStopCmd.RunE(coordStopCmd, nil) },
	} {
		err := run()
		if err == nil {
			t.Errorf("coord %s returned nil; scripts would read an unimplemented command as success", name)
			continue
		}
		if !strings.Contains(err.Error(), "coord "+name+" is not implemented") {
			t.Errorf("coord %s error = %q, want it to say the command is not implemented", name, err)
		}
	}
}
