package kube

import (
	"context"
	"errors"
	"net"
	"net/url"
	"regexp"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

// An incident report is the overview of an object as a document to send to
// somebody else: what it may hold is decided here and in incidentmd.go.

// Incident is what a report is made from, as read at one moment.
type Incident struct {
	At      time.Time
	Context string
	Version string // of the cluster, "": not read
	Res     Resource
	Report  *ObjectReport
	Changes *Changes // nil: it has no rollouts, or they could not be read
	Unread  []string // the parts that could not be read, and why

	hide func(string) string // leaves out the API server and the user
}

// incidentLines is how much of a crashed container's output is in a report.
const incidentLines = 50

// Incident reads what a report of an object needs. Parts of it may fail: they
// are listed in Unread.
func (c *Client) Incident(ctx context.Context, r Resource, ns, name string) (*Incident, error) {
	version := make(chan string, 1)
	versionErr := make(chan error, 1)
	go func() { // it takes no context
		v, err := c.Core.Discovery().ServerVersion()
		if err != nil {
			versionErr <- err
			return
		}
		version <- v.GitVersion
	}()
	rep, err := c.Report(ctx, r, ns, name)
	if rep == nil {
		return nil, err
	}
	in := &Incident{At: time.Now(), Res: r, Report: rep, hide: c.identity()}
	in.Context = c.contextLabel(in.hide)
	failed := func(what string, err error) { in.Unread = append(in.Unread, what+": "+readProblem(err)) }
	if err != nil {
		failed("the pods and what is behind the object", err)
	}
	if rep.Output != nil {
		if o, err := c.lastOutput(ctx, rep.Pods, incidentLines); o != nil {
			rep.Output = o
		} else if err != nil {
			failed("more than the last lines of the output", err)
		}
	}
	for _, u := range rep.NotRead() {
		failed(u.What, u.Err)
	}
	if err == nil {
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		in.Changes, err = c.WhatChanged(cctx, r, rep, nil)
		cancel()
		if err != nil {
			failed("the rollout history", err)
		}
	}
	select {
	case in.Version = <-version:
	case err := <-versionErr:
		failed("the version of the cluster", err)
	case <-ctx.Done():
		failed("the version of the cluster", ctx.Err())
	case <-time.After(10 * time.Second):
		failed("the version of the cluster", context.DeadlineExceeded)
	}
	return in, nil
}

// readProblem says why a read failed without the words of the error: they
// name the API server and the user.
func readProblem(err error) string {
	var ne net.Error
	switch {
	case apierrors.IsForbidden(err):
		return "you may not read this"
	case apierrors.IsUnauthorized(err):
		return "the cluster did not accept the login"
	case apierrors.IsNotFound(err):
		return "not found"
	case errors.Is(err, errLogsGone):
		return errLogsGone.Error()
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled), apierrors.IsTimeout(err), apierrors.IsServerTimeout(err),
		errors.As(err, &ne) && ne.Timeout():
		return "it took too long"
	}
	if errors.As(err, &ne) { // also a *url.Error, with the address in it
		return "the connection to the cluster failed"
	}
	if reason := apierrors.ReasonForError(err); reason != "" {
		return "the read failed (" + string(reason) + ")"
	}
	return "the read failed"
}

// identity returns what takes the address of the API server and the user of
// the kubeconfig out of a text: errors and events repeat them.
func (c *Client) identity() func(string) string {
	var names []string
	add := func(host, port string) {
		if host == "" {
			return
		}
		if port != "" {
			names = append(names, regexp.QuoteMeta(net.JoinHostPort(host, port)), regexp.QuoteMeta(host+":"+port))
		}
		if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) { // these are everywhere
			names = append(names, regexp.QuoteMeta(host))
		}
	}
	if c.Config != nil {
		s := c.Config.Host
		if !strings.Contains(s, "://") {
			s = "https://" + s
		}
		if u, err := url.Parse(s); err == nil {
			add(u.Hostname(), u.Port())
			// OpenShift writes it so in the names of contexts.
			add(strings.ReplaceAll(u.Hostname(), ".", "-"), u.Port())
		}
		add(c.Config.ServerName, "")
	}
	var server, user *regexp.Regexp
	if len(names) > 0 {
		server = regexp.MustCompile(`(?i)(^|[^\w.-])(?:` + strings.Join(names, "|") + `)\b`)
	}
	if c.user != "" {
		user = regexp.MustCompile(`(?i)(\buser "?)` + regexp.QuoteMeta(c.user) + `\b`)
	}
	return func(s string) string {
		if server != nil {
			s = server.ReplaceAllString(s, "${1}[API server]")
		}
		if user != nil {
			s = user.ReplaceAllString(s, "${1}[user]")
		}
		return s
	}
}

// contextLabel is the name of the context, without the user and the server
// that tools write in it: admin@prod, shop/api-example-com:6443/alice.
func (c *Client) contextLabel(hide func(string) string) string {
	s := hide(c.Context)
	user, _, _ := strings.Cut(c.user, "/")
	if user == "" {
		return s
	}
	if rest, ok := strings.CutPrefix(s, user+"@"); ok {
		return rest
	}
	if rest, ok := strings.CutSuffix(s, "/"+user); ok {
		return rest
	}
	return s
}
