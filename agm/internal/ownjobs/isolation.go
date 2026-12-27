package ownjobs

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// access is what an isolated command may do below a path. The deepest rule
// that covers a path decides.
type access int

const (
	hidden access = iota
	readable
	writable
)

// isolation runs a command that can reach neither the internet nor the files
// that hold a job's answer. It uses the operating system's own sandbox, so the
// limits are the same whichever coding tool and model run inside: bubblewrap
// on Linux and sandbox-exec on macOS. There is no unisolated fallback.
type isolation struct {
	// rules covers paths; anything else on disk is readable and not writable.
	rules map[string]access
	// hosts are the only names the command can reach, on port 443 through a
	// proxy. Empty means no network at all. Loopback always works, since tests
	// open servers on it; on macOS that includes the host's own servers.
	hosts []string
	// bridge is the command line that runs RunBridge. Only Linux uses it: the
	// sandbox there has a loopback of its own, which the proxy is not on.
	bridge []string
}

// bridgePort is where RunBridge listens inside the Linux sandbox. The sandbox
// has its own network namespace, so the number cannot collide.
const bridgePort = 3128

// bridgeStop is the pipe that tells RunBridge to interrupt its command, by
// being closed.
const bridgeStop = 3

// output runs argv in dir and returns what it printed. refused lists the hosts
// the command asked the proxy for and did not get.
func (iso isolation) output(ctx context.Context, dir string, env []string, stdin string, argv ...string) (stdout, stderr []byte, refused []string, err error) {
	rules, err := resolvedRules(iso.rules)
	if err != nil {
		return nil, nil, nil, err
	}
	var proxy *allowlistProxy
	if len(iso.hosts) > 0 {
		proxy, err = startAllowlistProxy(ctx, iso.hosts, runtime.GOOS == "linux")
		if err != nil {
			return nil, nil, nil, err
		}
		defer proxy.close()
		address := proxy.address
		if proxy.socket != "" {
			address = net.JoinHostPort("127.0.0.1", strconv.Itoa(bridgePort))
			argv = slices.Concat(iso.bridge, []string{proxy.socket}, argv)
			rules = append(rules, pathRule{proxy.socket, writable})
		}
		env = append(slices.Clone(env), proxyEnv(address)...)
	}
	var wrapped []string
	switch runtime.GOOS {
	case "linux":
		wrapped = append(bwrapArgs(rules, dir), argv...)
	case "darwin":
		wrapped = append([]string{"/usr/bin/sandbox-exec", "-p", seatbeltProfile(rules)}, argv...)
	default:
		return nil, nil, nil, fmt.Errorf("no isolation for %s", runtime.GOOS)
	}
	var out, errOut strings.Builder
	cmd := exec.CommandContext(ctx, wrapped[0], wrapped[1:]...)
	cmd.Dir, cmd.Env, cmd.Stdin, cmd.Stdout, cmd.Stderr = dir, env, strings.NewReader(stdin), &out, &errOut
	// The command starts servers and test binaries of its own; they have to end
	// with it.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 10 * time.Second
	if proxy != nil {
		// A coding tool that is interrupted still tells what it used.
		interrupt, release, err := interruptible(cmd, proxy.socket != "")
		if err != nil {
			return nil, nil, nil, err
		}
		defer release()
		cmd.Cancel, cmd.WaitDelay = interrupt, 30*time.Second
	}
	err = cmd.Run()
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) // an error only means that nothing is left
	}
	if proxy != nil {
		refused = proxy.refusedHosts()
	}
	return []byte(out.String()), []byte(errOut.String()), refused, err
}

// interruptible returns a function that interrupts the command in the sandbox.
// Behind a bridge a signal from here can't reach it, so the bridge gets a pipe
// that is closed instead.
func interruptible(cmd *exec.Cmd, bridged bool) (interrupt func() error, release func(), err error) {
	if !bridged {
		return func() error { return cmd.Process.Signal(os.Interrupt) }, func() {}, nil
	}
	read, write, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	cmd.ExtraFiles = []*os.File{read} // file bridgeStop in the command
	return write.Close, func() { read.Close(); write.Close() }, nil
}

type pathRule struct {
	path   string
	access access
}

// resolvedRules orders rules from the shallowest path to the deepest, which is
// the order both sandboxes need for the deepest to win. Both match the real
// path, so symbolic links are resolved; a path that does not exist is dropped.
func resolvedRules(rules map[string]access) ([]pathRule, error) {
	byPath := make(map[string]access, len(rules))
	for path, allowed := range rules {
		resolved, err := filepath.EvalSymlinks(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if resolved, err = filepath.Abs(resolved); err != nil {
			return nil, err
		}
		byPath[resolved] = max(allowed, byPath[resolved])
	}
	ordered := make([]pathRule, 0, len(byPath))
	for _, path := range slices.SortedFunc(maps.Keys(byPath), func(a, b string) int { return len(a) - len(b) }) {
		ordered = append(ordered, pathRule{path, byPath[path]})
	}
	return ordered, nil
}

func bwrapArgs(rules []pathRule, dir string) []string {
	args := []string{
		"bwrap", "--die-with-parent", "--new-session", "--unshare-pid", "--unshare-ipc", "--unshare-net",
		"--ro-bind", "/", "/", "--dev", "/dev", "--proc", "/proc",
	}
	for _, rule := range rules {
		switch rule.access {
		case hidden:
			args = append(args, "--tmpfs", rule.path)
		case readable:
			args = append(args, "--ro-bind", rule.path, rule.path)
		case writable:
			args = append(args, "--bind", rule.path, rule.path)
		}
	}
	return append(args, "--chdir", dir, "--")
}

// seatbeltProfile renders the rules for sandbox-exec, where the last match
// wins among rules on the same operation. A rule on file-read* does not undo
// one on file-read-data, so both sides name the latter. Hidden paths keep
// their metadata, because opening a file below one starts with looking up its
// parents.
func seatbeltProfile(rules []pathRule) string {
	var profile strings.Builder
	profile.WriteString(`(version 1)
(allow default)
(deny network*)
(allow network-bind (local ip "localhost:*"))
(allow network-inbound (local ip "localhost:*"))
(allow network-outbound (remote ip "localhost:*"))
(deny file-write*)
(allow file-write* (subpath "/dev"))
`)
	for _, rule := range rules {
		path := strconv.Quote(rule.path)
		switch rule.access {
		case hidden:
			fmt.Fprintf(&profile, "(deny file-read-data (subpath %s))\n(deny file-write* (subpath %s))\n", path, path)
		case readable:
			fmt.Fprintf(&profile, "(allow file-read-data (subpath %s))\n(deny file-write* (subpath %s))\n", path, path)
		case writable:
			fmt.Fprintf(&profile, "(allow file-read-data (subpath %s))\n(allow file-write* (subpath %s))\n", path, path)
		}
	}
	return profile.String()
}
