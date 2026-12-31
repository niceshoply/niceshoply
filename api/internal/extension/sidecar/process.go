package sidecar

import (
	"crypto/rand"
	"encoding/hex"
	"net"
	"net/http"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Reserved environment variables injected by the supervisor. Spec.Env may not override them.
const (
	envSidecarAddr  = "SIDECAR_ADDR"
	envPort         = "PORT"
	envSidecarToken = "SIDECAR_TOKEN"
)

var reservedEnvKeys = map[string]bool{
	envSidecarAddr:  true,
	envPort:         true,
	envSidecarToken: true,
}

// allocatePort reserves a free loopback TCP port by listening on 127.0.0.1:0 and closing
// the listener. The child is told the address through SIDECAR_ADDR/PORT. A small TOCTOU
// window exists between closing the listener and the child binding it; the supervisor
// treats a failed startup as ErrStartFailed.
func allocatePort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	addr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		_ = ln.Close()
		return 0, &net.AddrError{Err: "unexpected listener address type", Addr: ln.Addr().String()}
	}
	port := addr.Port
	_ = ln.Close()
	return port, nil
}

// generateToken returns a fresh 256-bit random token (hex) for one child process.
func generateToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// newInvocationID returns a random UUID v4 string used as InvokeHook.invocationId.
func newInvocationID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "inv-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return hex.EncodeToString(b[0:4]) + "-" + hex.EncodeToString(b[4:6]) + "-" +
		hex.EncodeToString(b[6:8]) + "-" + hex.EncodeToString(b[8:10]) + "-" + hex.EncodeToString(b[10:16])
}

// buildChildEnv merges the supervisor environment, Spec.Env (excluding reserved keys) and
// the injected address/port/token. Reserved keys always win, so Spec.Env cannot hijack the
// listening address or the sidecar token.
func buildChildEnv(extra map[string]string, addr string, port int, token string) []string {
	env := make(map[string]string)
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	for k, v := range extra {
		if k == "" || reservedEnvKeys[k] {
			continue
		}
		env[k] = v
	}
	env[envSidecarAddr] = addr
	env[envPort] = strconv.Itoa(port)
	env[envSidecarToken] = token

	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+env[k])
	}
	return out
}

// boundedBuffer keeps only the last max bytes written to it. It is used to capture child
// stdout/stderr for diagnostics without unbounded memory growth.
type boundedBuffer struct {
	mu  sync.Mutex
	buf []byte
	max int
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := len(p)
	if n == 0 {
		return 0, nil
	}
	if b.max <= 0 {
		return n, nil
	}
	if n >= b.max {
		b.buf = append(b.buf[:0], p[n-b.max:]...)
		return n, nil
	}
	if overflow := len(b.buf) + n - b.max; overflow > 0 {
		b.buf = append(b.buf[:0], b.buf[overflow:]...)
	}
	b.buf = append(b.buf, p...)
	return n, nil
}

func (b *boundedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(append([]byte(nil), b.buf...))
}

// procSession represents one spawned child process generation.
type procSession struct {
	cmd      *exec.Cmd
	addr     string
	port     int
	token    string
	client   *rpcClient
	logs     *boundedBuffer
	done     chan struct{}
	waitErr  error
	killOnce sync.Once
}

func newProcSession(cmd *exec.Cmd, addr string, port int, token string, logs *boundedBuffer) *procSession {
	transport := &http.Transport{
		Proxy:                 nil, // sidecars are loopback-only; never route via env proxy
		DialContext:           (&net.Dialer{Timeout: 2 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		MaxIdleConns:          8,
		MaxIdleConnsPerHost:   8,
		IdleConnTimeout:       30 * time.Second,
		DisableCompression:    true,
		ExpectContinueTimeout: time.Second,
	}
	client := &rpcClient{
		baseURL:   "http://" + addr,
		token:     token,
		transport: transport,
		http: &http.Client{
			Transport: transport,
			// Never follow redirects: a sidecar must answer the RPC endpoint directly.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
	return &procSession{
		cmd:    cmd,
		addr:   addr,
		port:   port,
		token:  token,
		client: client,
		logs:   logs,
		done:   make(chan struct{}),
	}
}

func (s *procSession) pid() int {
	if s == nil || s.cmd == nil || s.cmd.Process == nil {
		return 0
	}
	return s.cmd.Process.Pid
}

func (s *procSession) exited() bool {
	select {
	case <-s.done:
		return true
	default:
		return false
	}
}

// waitError returns cmd.Wait's error. Callers must only read it after <-done is closed,
// which establishes the happens-before edge with the wait goroutine.
func (s *procSession) waitError() error {
	select {
	case <-s.done:
		return s.waitErr
	default:
		return nil
	}
}

// terminate kills the child process (process group on Unix). Safe to call repeatedly and
// concurrently; reaping is always done by the dedicated cmd.Wait goroutine.
func (s *procSession) terminate() {
	if s == nil {
		return
	}
	s.killOnce.Do(func() { terminateProcess(s.cmd) })
}
