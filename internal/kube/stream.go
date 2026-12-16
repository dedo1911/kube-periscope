package kube

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/portforward"
	"k8s.io/client-go/tools/remotecommand"
	"k8s.io/client-go/transport/spdy"
	utilexec "k8s.io/client-go/util/exec"
	"k8s.io/streaming/pkg/httpstream"
)

// shellScript becomes bash when the image has it, else ash or sh. With exec
// there is one shell only: in "bash || sh" leaving bash after a command that
// failed would start another one.
const shellScript = "clear 2>/dev/null; for s in bash ash; do command -v $s >/dev/null 2>&1 && exec $s; done; exec sh"

// ShellCommand opens the best shell of a container.
var ShellCommand = []string{"sh", "-c", shellScript}

// ShellExit tells whether err is only the exit status of the last command
// of a shell the user left, not a failure to run it (126 and 127).
func ShellExit(err error) bool {
	var ee utilexec.ExitError
	return errors.As(err, &ee) && ee.Exited() && ee.ExitStatus() != 126 && ee.ExitStatus() != 127
}

// SizeQueue delivers terminal sizes to a running exec.
type SizeQueue struct {
	ch   chan remotecommand.TerminalSize
	once sync.Once
}

// NewSizeQueue returns a queue that starts with the given size.
func NewSizeQueue(cols, rows int) *SizeQueue {
	q := &SizeQueue{ch: make(chan remotecommand.TerminalSize, 1)}
	q.Push(cols, rows)
	return q
}

// Push sets a new size, dropping a pending one not yet delivered.
func (q *SizeQueue) Push(cols, rows int) {
	s := remotecommand.TerminalSize{Width: uint16(cols), Height: uint16(rows)}
	select {
	case <-q.ch:
	default:
	}
	select {
	case q.ch <- s:
	default:
	}
}

// Next implements remotecommand.TerminalSizeQueue.
func (q *SizeQueue) Next() *remotecommand.TerminalSize {
	s, ok := <-q.ch
	if !ok {
		return nil
	}
	return &s
}

// Close stops the queue.
func (q *SizeQueue) Close() { q.once.Do(func() { close(q.ch) }) }

// Exec runs command in a container with a TTY, wiring stdin/stdout. It
// blocks until the command exits or ctx is cancelled.
func (c *Client) Exec(ctx context.Context, ns, pod, container string, command []string,
	stdin io.Reader, stdout io.Writer, sizes *SizeQueue) error {
	if err := c.checkWrite(); err != nil {
		return err
	}
	exec, err := c.executor(ns, pod, &corev1.PodExecOptions{
		Container: container, Command: command,
		Stdin: true, Stdout: true, Stderr: false, TTY: true,
	})
	if err != nil {
		return err
	}
	return exec.StreamWithContext(ctx, remotecommand.StreamOptions{
		Stdin: stdin, Stdout: stdout, Tty: true, TerminalSizeQueue: sizes,
	})
}

// execute runs a command without a terminal. It does not check the
// read-only mode: the callers that change something do.
func (c *Client) execute(ctx context.Context, ns, pod, container string, command []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if c.exec != nil {
		return c.exec(ctx, command, stdin, stdout, stderr)
	}
	exec, err := c.executor(ns, pod, &corev1.PodExecOptions{
		Container: container, Command: command,
		Stdin: stdin != nil, Stdout: true, Stderr: true,
	})
	if err != nil {
		return err
	}
	return exec.StreamWithContext(ctx, remotecommand.StreamOptions{Stdin: stdin, Stdout: stdout, Stderr: stderr})
}

// executor prepares an exec: WebSockets first, SPDY with old API servers.
func (c *Client) executor(ns, pod string, o *corev1.PodExecOptions) (remotecommand.Executor, error) {
	req := c.Core.CoreV1().RESTClient().Post().
		Resource("pods").Namespace(ns).Name(pod).SubResource("exec").
		VersionedParams(o, scheme.ParameterCodec)
	spdyExec, err := remotecommand.NewSPDYExecutor(c.Config, "POST", req.URL())
	if err != nil {
		return nil, err
	}
	wsExec, err := remotecommand.NewWebSocketExecutor(c.Config, "GET", req.URL().String())
	if err != nil {
		return nil, err
	}
	return remotecommand.NewFallbackExecutor(wsExec, spdyExec, func(err error) bool {
		return httpstream.IsUpgradeFailure(err) || httpstream.IsHTTPSProxyError(err)
	})
}

// Forward is an active port-forward.
type Forward struct {
	ID         int
	Namespace  string
	Target     string // "pod/x" or "service/y" as chosen by the user
	Pod        string
	LocalPort  int
	RemotePort int

	stop chan struct{}
	once sync.Once
	mu   sync.Mutex
	err  error
	done bool
}

// Stop ends the forward.
func (f *Forward) Stop() { f.once.Do(func() { close(f.stop) }) }

// State reports whether the forward has ended and why.
func (f *Forward) State() (done bool, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.done, f.err
}

func (f *Forward) String() string {
	return fmt.Sprintf("localhost:%d → %s:%d", f.LocalPort, f.Target, f.RemotePort)
}

// ResolvePort maps a service port to the target port of a pod: numeric
// target ports are returned as they are, named ones are looked up in the
// pod's containers.
func (c *Client) ResolvePort(ctx context.Context, ns, service, pod string, port int) (int, error) {
	svc, err := c.Core.CoreV1().Services(ns).Get(ctx, service, metav1.GetOptions{})
	if err != nil {
		return 0, err
	}
	for _, sp := range svc.Spec.Ports {
		if int(sp.Port) != port {
			continue
		}
		tp := sp.TargetPort
		if tp.Type == intstr.Int {
			if tp.IntVal == 0 {
				return port, nil
			}
			return int(tp.IntVal), nil
		}
		p, err := c.Core.CoreV1().Pods(ns).Get(ctx, pod, metav1.GetOptions{})
		if err != nil {
			return 0, err
		}
		for _, ct := range p.Spec.Containers {
			for _, cp := range ct.Ports {
				if cp.Name == tp.StrVal {
					return int(cp.ContainerPort), nil
				}
			}
		}
		return 0, fmt.Errorf("named port %q not found in pod %s", tp.StrVal, pod)
	}
	return port, nil
}

// ServicePorts lists the ports of a service.
func (c *Client) ServicePorts(ctx context.Context, ns, service string) ([]int32, error) {
	svc, err := c.Core.CoreV1().Services(ns).Get(ctx, service, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	var out []int32
	for _, p := range svc.Spec.Ports {
		out = append(out, p.Port)
	}
	return out, nil
}

// PortForward forwards localPort (0: pick a free one) to remotePort of pod.
// It returns once the forward is listening, or failed to start. onEnd is
// called when a running forward stops on its own (pod gone, ...).
func (c *Client) PortForward(ns, pod, target string, localPort, remotePort int, onEnd func(*Forward)) (*Forward, error) {
	req := c.Core.CoreV1().RESTClient().Post().
		Resource("pods").Namespace(ns).Name(pod).SubResource("portforward")
	transport, upgrader, err := spdy.RoundTripperFor(c.Config)
	if err != nil {
		return nil, err
	}
	spdyDialer := spdy.NewDialer(upgrader, &http.Client{Transport: transport}, "POST", req.URL())
	// WebSockets first, as kubectl does: they also go through a SOCKS5
	// proxy-url (kubectl-bastion), which SPDY does not. Old API servers
	// without WebSocket port-forwarding get SPDY.
	dialer := spdyDialer
	if wsDialer, err := portforward.NewSPDYOverWebsocketDialer(req.URL(), c.Config); err == nil {
		dialer = portforward.NewFallbackDialer(wsDialer, spdyDialer, func(err error) bool {
			return httpstream.IsUpgradeFailure(err) || httpstream.IsHTTPSProxyError(err)
		})
	}
	f := &Forward{Namespace: ns, Pod: pod, Target: target, RemotePort: remotePort, stop: make(chan struct{})}
	ready := make(chan struct{})
	ports := []string{strconv.Itoa(localPort) + ":" + strconv.Itoa(remotePort)}
	pf, err := portforward.NewOnAddresses(dialer, []string{"localhost"}, ports, f.stop, ready, io.Discard, io.Discard)
	if err != nil {
		return nil, err
	}
	errc := make(chan error, 1)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		err := pf.ForwardPorts()
		cancel()
		f.mu.Lock()
		if f.err == nil {
			f.err = err
		}
		f.done = true
		f.mu.Unlock()
		errc <- err
		if onEnd != nil {
			onEnd(f)
		}
	}()
	select {
	case <-ready:
	case err := <-errc:
		if err == nil {
			err = fmt.Errorf("port-forward ended")
		}
		return nil, err
	}
	got, err := pf.GetPorts()
	if err == nil && len(got) > 0 {
		f.LocalPort = int(got[0].Local)
	} else {
		f.LocalPort = localPort
	}
	go c.endWithPod(ctx, f)
	return f, nil
}

const podCheck = 3 * time.Second

// endWithPod stops a forward when its pod goes. The API server keeps the
// connection open, and it would only fail when used.
func (c *Client) endWithPod(ctx context.Context, f *Forward) {
	uid := types.UID("")
	for {
		gctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		p, err := c.Core.CoreV1().Pods(f.Namespace).Get(gctx, f.Pod, metav1.GetOptions{})
		cancel()
		gone := apierrors.IsNotFound(err)
		if err == nil {
			if uid == "" {
				uid = p.UID
			}
			gone = p.UID != uid || p.DeletionTimestamp != nil ||
				p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed
		}
		if ctx.Err() != nil {
			return
		}
		if gone {
			f.mu.Lock()
			f.err = fmt.Errorf("pod %s is gone", f.Pod)
			f.mu.Unlock()
			f.Stop()
			return
		}
		if !Sleep(ctx, podCheck) {
			return
		}
	}
}

// ParsePorts parses "8080:80", "80" (same local port) or ":80" (random
// local port).
func ParsePorts(s string) (local, remote int, err error) {
	s = strings.TrimSpace(s)
	l, r, found := strings.Cut(s, ":")
	if !found {
		r = l
	}
	remote, err = strconv.Atoi(strings.TrimSpace(r))
	if err != nil || remote <= 0 || remote > 65535 {
		return 0, 0, fmt.Errorf("invalid remote port %q", r)
	}
	if strings.TrimSpace(l) == "" {
		return 0, remote, nil
	}
	local, err = strconv.Atoi(strings.TrimSpace(l))
	if err != nil || local < 0 || local > 65535 {
		return 0, 0, fmt.Errorf("invalid local port %q", l)
	}
	return local, remote, nil
}
