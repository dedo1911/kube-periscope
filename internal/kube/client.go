// Package kube wraps client-go for Periscope: kubeconfig contexts, API
// discovery (built-in resources and CRDs), server-side tables with live
// updates, and the actions the UI offers (describe, logs, exec, edit, scale,
// restart, delete, port-forward).
package kube

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"

	"k8s.io/client-go/discovery"
	"k8s.io/client-go/discovery/cached/memory"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/restmapper"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	metricsclient "k8s.io/metrics/pkg/client/clientset/versioned"
)

// ErrReadOnly is returned by every action that would change the cluster when
// Periscope runs with --read-only.
var ErrReadOnly = errors.New("read-only mode: this action is disabled")

// Kubeconfig gives access to the contexts of the user's kubeconfig files
// (KUBECONFIG or ~/.kube/config, or an explicit path).
type Kubeconfig struct {
	rules *clientcmd.ClientConfigLoadingRules
}

// LoadKubeconfig prepares the loading rules. path overrides KUBECONFIG.
func LoadKubeconfig(path string) *Kubeconfig {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	if path != "" {
		rules.ExplicitPath = path
	}
	return &Kubeconfig{rules: rules}
}

// Contexts returns the context names (sorted) and the current context.
func (k *Kubeconfig) Contexts() ([]string, string, error) {
	cfg, err := k.rules.Load()
	if err != nil {
		return nil, "", err
	}
	names := make([]string, 0, len(cfg.Contexts))
	for n := range cfg.Contexts {
		names = append(names, n)
	}
	sort.Strings(names)
	return names, cfg.CurrentContext, nil
}

// DefaultNamespace is the namespace set on the context in the kubeconfig.
func (k *Kubeconfig) DefaultNamespace(context string) string {
	cfg, err := k.rules.Load()
	if err != nil {
		return ""
	}
	if c, ok := cfg.Contexts[context]; ok {
		return c.Namespace
	}
	return ""
}

// Client is a connection to one context.
type Client struct {
	Context  string
	ReadOnly bool

	Config  *rest.Config
	Core    kubernetes.Interface
	Dyn     dynamic.Interface
	Disc    discovery.CachedDiscoveryInterface
	Mapper  *restmapper.DeferredDiscoveryRESTMapper
	Metrics metricsclient.Interface

	// Perms caches what the user is allowed to do (SelfSubjectAccessReview).
	Perms *Permissions

	user string // its name in the kubeconfig: reports leave it out

	// exec replaces the remote execution of commands in tests.
	exec func(ctx context.Context, command []string, stdin io.Reader, stdout, stderr io.Writer) error
}

// Connect builds the clients for context (empty: the current context).
func (k *Kubeconfig) Connect(context string, readOnly bool) (*Client, error) {
	over := &clientcmd.ConfigOverrides{CurrentContext: context}
	cc := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(k.rules, over)
	raw, err := cc.RawConfig()
	if err != nil {
		return nil, err
	}
	if context == "" {
		context = raw.CurrentContext
	}
	if _, ok := raw.Contexts[context]; !ok {
		return nil, fmt.Errorf("context %q not found in kubeconfig", context)
	}
	cfg, err := cc.ClientConfig()
	if err != nil {
		return nil, err
	}
	if cfg.ExecProvider != nil {
		// The plugin had the terminal before connecting (see ExecLogin): from
		// now on it must not read the TUI's stdin.
		cfg.ExecProvider.InteractiveMode = clientcmdapi.NeverExecInteractiveMode
	}
	cfg.QPS, cfg.Burst = 50, 100
	cfg.WarningHandler = rest.NoWarnings{}

	core, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	disc := memory.NewMemCacheClient(core.Discovery())
	mc, err := metricsclient.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	return &Client{
		Context:  context,
		ReadOnly: readOnly,
		Config:   cfg,
		Core:     core,
		Dyn:      dyn,
		Disc:     disc,
		Mapper:   restmapper.NewDeferredDiscoveryRESTMapper(disc),
		Metrics:  mc,
		Perms:    &Permissions{},
		user:     raw.Contexts[context].AuthInfo,
	}, nil
}

func (c *Client) checkWrite() error {
	if c.ReadOnly {
		return ErrReadOnly
	}
	return nil
}
