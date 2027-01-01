package ownjobs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"syscall"
	"time"
)

// allowlistProxy is an HTTP CONNECT proxy that reaches only the hosts it was
// given, on port 443. It never sees inside the encrypted connection.
type allowlistProxy struct {
	hosts   []string
	dial    func(ctx context.Context, network, address string) (net.Conn, error)
	server  *http.Server
	address string // host:port on loopback; empty when listening on socket
	socket  string // Unix socket path; empty when listening on address

	mu      sync.Mutex
	refused map[string]bool
}

func startAllowlistProxy(ctx context.Context, hosts []string, onSocket bool) (*allowlistProxy, error) {
	p := &allowlistProxy{hosts: hosts, dial: (&net.Dialer{Timeout: 30 * time.Second}).DialContext, refused: map[string]bool{}}
	p.server = &http.Server{Handler: p, ReadHeaderTimeout: 30 * time.Second}
	network, address := "tcp", "127.0.0.1:0"
	if onSocket {
		dir, err := os.MkdirTemp("", "own-jobs-")
		if err != nil {
			return nil, err
		}
		// The sandbox gets the socket at its real path.
		if dir, err = realPath(dir); err != nil {
			return nil, errors.Join(err, os.RemoveAll(dir))
		}
		p.socket = filepath.Join(dir, "proxy")
		network, address = "unix", p.socket
	}
	listener, err := (&net.ListenConfig{}).Listen(ctx, network, address)
	if err != nil {
		p.close()
		return nil, err
	}
	if !onSocket {
		p.address = listener.Addr().String()
	}
	go p.serve(listener)
	return p, nil
}

func (p *allowlistProxy) serve(listener net.Listener) {
	_ = p.server.Serve(listener) // always ends in an error, here http.ErrServerClosed
}

func (p *allowlistProxy) close() {
	_ = p.server.Close()
	if p.socket != "" {
		_ = os.RemoveAll(filepath.Dir(p.socket))
	}
}

func (p *allowlistProxy) refusedHosts() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Sorted(maps.Keys(p.refused))
}

func (p *allowlistProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	host, port, err := net.SplitHostPort(r.Host)
	if err != nil {
		host, port = r.Host, "80"
	}
	if r.Method != http.MethodConnect || port != "443" || !slices.Contains(p.hosts, host) {
		p.mu.Lock()
		p.refused[host] = true
		p.mu.Unlock()
		http.Error(w, "this benchmark run has no network access", http.StatusForbidden)
		return
	}
	upstream, err := p.dial(r.Context(), "tcp", r.Host)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer upstream.Close()
	client, buffered, err := http.NewResponseController(w).Hijack()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer client.Close()
	if _, err := io.WriteString(client, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return
	}
	join(client, buffered, upstream)
}

// join copies both ways until either side is done.
func join(a io.Writer, fromA io.Reader, b io.ReadWriter) {
	done := make(chan struct{}, 2)
	go copyUntilClosed(b, fromA, done)
	go copyUntilClosed(a, b, done)
	<-done
}

func copyUntilClosed(to io.Writer, from io.Reader, done chan<- struct{}) {
	_, _ = io.Copy(to, from) // an error only means the connection ended
	done <- struct{}{}
}

func proxyEnv(address string) []string {
	url := "http://" + address
	return []string{
		"HTTPS_PROXY=" + url, "https_proxy=" + url, "HTTP_PROXY=" + url, "http_proxy=" + url,
		"NO_PROXY=localhost,127.0.0.1,::1", "no_proxy=localhost,127.0.0.1,::1",
	}
}

// RunBridge runs inside the Linux sandbox. It forwards a loopback port to the
// proxy's Unix socket, args[0], runs the command in the rest of args, and
// returns its exit code.
func RunBridge(ctx context.Context, args []string) (int, error) {
	if len(args) < 2 {
		return 0, errors.New("bridge needs a socket and a command")
	}
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(bridgePort)))
	if err != nil {
		return 0, fmt.Errorf("listen in the sandbox: %w", err)
	}
	defer listener.Close()
	go forwardAll(ctx, listener, args[0])
	cmd := exec.CommandContext(ctx, args[1], args[2:]...) //nolint:gosec // G204: running the given command is this function's purpose
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	syscall.CloseOnExec(bridgeStop) // the command has no use for it
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	go interruptOnClose(os.NewFile(bridgeStop, "stop"), cmd.Process)
	err = cmd.Wait()
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		return exit.ExitCode(), nil
	}
	return 0, err
}

func interruptOnClose(stop io.Reader, command *os.Process) {
	if _, err := io.Copy(io.Discard, stop); err == nil {
		_ = command.Signal(os.Interrupt) // an error only means that it has ended
	}
}

func forwardAll(ctx context.Context, listener net.Listener, socket string) {
	for {
		client, err := listener.Accept()
		if err != nil {
			return
		}
		go forward(ctx, client, socket)
	}
}

func forward(ctx context.Context, client net.Conn, socket string) {
	defer client.Close()
	proxy, err := (&net.Dialer{}).DialContext(ctx, "unix", socket)
	if err != nil {
		return
	}
	defer proxy.Close()
	join(client, client, proxy)
}
