package ui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

// forward is a port-forward the user asked for. It outlives its connection:
// when that ends (the pod was replaced, the network went away) it connects
// again, to a new pod of the same workload, on the same local port. The
// forwards of a context are opened again the next time Periscope connects to
// it, until they are stopped.
type forward struct {
	res    kube.Resource
	ns     string
	name   string
	local  int // 0: any free port, then the one that was chosen
	remote int

	// What replaces the pod, when the target is a pod.
	owner     kube.Resource
	ownerName string

	conn    *kube.Forward // nil while connecting
	err     error         // why the last connection ended or failed
	tries   int           // failures in a row
	seq     int           // the current attempt: answers of older ones are dropped
	stopped bool
}

type pfStartedMsg struct {
	f         *forward
	seq       int
	conn      *kube.Forward
	owner     kube.Resource
	ownerName string
	err       error
}

type pfEndedMsg struct {
	f    *forward
	conn *kube.Forward
}

type pfRetryMsg struct {
	f   *forward
	seq int
}

const forwardRetryMax = 30 * time.Second

func (f *forward) target() string { return shortName(f.res) + "/" + f.name }

func shortName(r kube.Resource) string {
	for id, s := range map[string]string{"pods": "pod", "services": "service", "deployments.apps": "deployment",
		"statefulsets.apps": "statefulset", "daemonsets.apps": "daemonset", "replicasets.apps": "replicaset"} {
		if r.ID() == id {
			return s
		}
	}
	return r.Kind
}

func (f *forward) String() string {
	return fmt.Sprintf("localhost:%d → %s:%d", f.local, f.target(), f.remote)
}

func (f *forward) stop() {
	f.stopped = true
	if f.conn != nil {
		f.conn.Stop()
	}
}

// addForward starts a new forward.
func (m *Model) addForward(f *forward) tea.Cmd {
	m.forwards = append(m.forwards, f)
	return m.connectForward(f)
}

// connectForward looks for a pod of the target and connects to it.
func (m *Model) connectForward(f *forward) tea.Cmd {
	if m.client == nil || f.stopped {
		return nil
	}
	f.seq++
	f.conn = nil
	c, send, seq, local := m.client, m.send, f.seq, f.local
	res, name, owner, ownerName := f.res, f.name, f.owner, f.ownerName
	return func() tea.Msg {
		msg := pfStartedMsg{f: f, seq: seq, owner: owner, ownerName: ownerName}
		ctx, cancel := contextTimeout(15 * time.Second)
		defer cancel()
		pod, err := forwardPod(ctx, c, res, f.ns, name)
		if err != nil && ownerName != "" {
			pod, err = forwardPod(ctx, c, owner, f.ns, ownerName)
		}
		if err != nil {
			msg.err = err
			return msg
		}
		if res.Is("", "pods") && ownerName == "" {
			msg.owner, msg.ownerName, _ = c.PodOwner(ctx, f.ns, pod)
		}
		port := f.remote
		if res.Is("", "services") {
			if port, err = c.ResolvePort(ctx, f.ns, name, pod, port); err != nil {
				msg.err = err
				return msg
			}
		}
		var conn *kube.Forward
		ready := make(chan struct{})
		conn, msg.err = c.PortForward(f.ns, pod, f.target(), local, port, func(*kube.Forward) {
			if <-ready; conn != nil { // else it never started: told below
				send(pfEndedMsg{f: f, conn: conn})
			}
		})
		close(ready)
		msg.conn = conn
		return msg
	}
}

// forwardPod picks a running pod of the target.
func forwardPod(ctx context.Context, c *kube.Client, r kube.Resource, ns, name string) (string, error) {
	pods, err := c.PodInfos(ctx, r, ns, name)
	if err != nil {
		return "", err
	}
	if len(pods) == 0 || !pods[0].Running { // the running ones come first
		return "", errors.New("no running pod")
	}
	return pods[0].Name, nil
}

func (m *Model) onForwardStarted(msg pfStartedMsg) tea.Cmd {
	f := msg.f
	if f.stopped || msg.seq != f.seq || !slices.Contains(m.forwards, f) {
		if msg.conn != nil {
			msg.conn.Stop()
		}
		return nil
	}
	if msg.err != nil {
		return m.retryForward(f, msg.err)
	}
	again := f.err != nil
	f.conn, f.err, f.tries = msg.conn, nil, 0
	f.local = msg.conn.LocalPort
	f.owner, f.ownerName = msg.owner, msg.ownerName
	if again {
		return m.setStatus("port-forward connected again: "+f.String(), false)
	}
	return m.setStatus("forwarding "+f.String()+" · P lists port-forwards", false)
}

func (m *Model) onForwardEnded(msg pfEndedMsg) tea.Cmd {
	f := msg.f
	if f.stopped || f.conn != msg.conn {
		return nil
	}
	_, err := msg.conn.State()
	if err == nil {
		err = errors.New("the connection ended")
	}
	return m.retryForward(f, err)
}

// retryForward connects again after a while, longer at each failure.
func (m *Model) retryForward(f *forward, err error) tea.Cmd {
	f.conn, f.err = nil, err
	f.tries++
	f.seq++
	msg := pfRetryMsg{f, f.seq}
	wait := min(time.Second<<min(f.tries-1, 5), forwardRetryMax)
	cmd := tea.Tick(wait, func(time.Time) tea.Msg { return msg })
	if f.tries > 1 {
		return cmd // said already
	}
	return tea.Batch(cmd, m.setStatus("port-forward "+f.String()+": "+kube.FirstLine(err.Error())+" · retrying", true))
}

func (m *Model) onForwardRetry(msg pfRetryMsg) tea.Cmd {
	if msg.seq != msg.f.seq || !slices.Contains(m.forwards, msg.f) {
		return nil
	}
	return m.connectForward(msg.f)
}

func (m *Model) stopForwards() {
	for _, f := range m.forwards {
		f.stop()
	}
	m.forwards = nil
}

func (m *Model) activeForwards() int { return len(m.forwards) }

// ---- saved forwards --------------------------------------------------------------

type savedForward struct {
	Resource  string `json:"resource"` // resource ID
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Local     int    `json:"local"`
	Remote    int    `json:"remote"`
	Owner     string `json:"owner,omitempty"` // resource ID of what replaces the pod
	OwnerName string `json:"ownerName,omitempty"`
}

func (m *Model) savedForwards() []savedForward {
	var out []savedForward
	for _, f := range m.forwards {
		s := savedForward{Resource: f.res.ID(), Namespace: f.ns, Name: f.name, Local: f.local, Remote: f.remote}
		if f.ownerName != "" {
			s.Owner, s.OwnerName = f.owner.ID(), f.ownerName
		}
		out = append(out, s)
	}
	return out
}

// restoreForwards opens the forwards saved for the context again.
func (m *Model) restoreForwards(context string) tea.Cmd {
	cs, ok := m.state.Contexts[context]
	if !ok || len(m.forwards) > 0 {
		return nil
	}
	var cmds []tea.Cmd
	for _, s := range cs.Forwards {
		r, ok := m.catalog.Find(s.Resource)
		if !ok {
			continue
		}
		f := &forward{res: r, ns: s.Namespace, name: s.Name, local: s.Local, remote: s.Remote}
		if o, ok := m.catalog.Find(s.Owner); ok && s.OwnerName != "" {
			f.owner, f.ownerName = o, s.OwnerName
		}
		cmds = append(cmds, m.addForward(f))
	}
	return tea.Batch(cmds...)
}
