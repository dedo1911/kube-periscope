package kube

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

// scrapeAccept asks for the text format: not protobuf, nor OpenMetrics.
const scrapeAccept = "text/plain;version=0.0.4;q=1,*/*;q=0.1"

// scrapeProxyWait is how long the API server may take to start answering
// before a port-forward is tried instead.
const scrapeProxyWait = 10 * time.Second

// errScrape is what the endpoint itself answered: another way to reach it
// would not help.
type errScrape struct{ msg string }

func (e errScrape) Error() string { return e.msg }

// Scrape reads a metrics endpoint: through the API server or, when it may not
// or cannot reach the pod, with a port-forward that lasts until the body is
// closed. forward goes straight to the second way; forwarded tells which one
// worked.
func (c *Client) Scrape(ctx context.Context, e MetricsEndpoint, forward bool) (body io.ReadCloser, forwarded bool, err error) {
	var proxyErr error
	if !forward {
		body, proxyErr = c.scrapeProxy(ctx, e)
		var answer errScrape
		if proxyErr == nil || errors.As(proxyErr, &answer) || ctx.Err() != nil || c.Config == nil {
			return body, false, proxyErr
		}
	}
	body, err = c.scrapeForward(ctx, e)
	var answer errScrape
	if err != nil && proxyErr != nil && !errors.As(err, &answer) {
		err = fmt.Errorf("port-forward: %s · through the API server: %w", FirstLine(err.Error()), proxyErr)
	}
	return body, true, err
}

// cancelBody releases what a response needs when it is closed.
type cancelBody struct {
	io.ReadCloser
	release func()
}

func (b cancelBody) Close() error {
	err := b.ReadCloser.Close()
	b.release()
	return err
}

func (c *Client) scrapeProxy(ctx context.Context, e MetricsEndpoint) (io.ReadCloser, error) {
	req := c.Core.CoreV1().RESTClient().Get().Namespace(e.Namespace).Resource("pods").SubResource("proxy").
		Name(fmt.Sprintf("%s:%s:%d", e.Scheme, e.Pod, e.Port)).Suffix(e.Path).
		SetHeader("Accept", scrapeAccept).MaxRetries(0)
	for k, vs := range e.Params {
		for _, v := range vs {
			req = req.Param(k, v)
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	late := time.AfterFunc(scrapeProxyWait, cancel)
	body, err := req.Stream(ctx)
	if !late.Stop() && err != nil {
		err = fmt.Errorf("no answer in %s", scrapeProxyWait)
	}
	if err != nil {
		cancel()
		return nil, proxyError(err, e)
	}
	return cancelBody{body, cancel}, nil
}

// proxyError tells what the endpoint answered from a failure to reach it.
func proxyError(err error, e MetricsEndpoint) error {
	var st *apierrors.StatusError
	if !errors.As(err, &st) {
		return err
	}
	// The API server answers with a Status of its own; what comes from the
	// pod is wrapped by the client, with the text in the causes.
	d := st.ErrStatus.Details
	if d == nil || len(d.Causes) == 0 || !apierrors.IsUnexpectedServerError(err) {
		return err
	}
	if strings.Contains(d.Causes[0].Message, "error trying to reach service") {
		return errors.New(FirstLine(d.Causes[0].Message))
	}
	return answerError(int(st.ErrStatus.Code), d.Causes[0].Message, e)
}

// answerError explains an HTTP error of the endpoint.
func answerError(code int, text string, e MetricsEndpoint) error {
	switch code {
	case http.StatusUnauthorized, http.StatusForbidden:
		what := orText(e.Auth, "credentials")
		return errScrape{fmt.Sprintf("the endpoint wants %s (HTTP %d): endpoints with authentication are not supported yet", what, code)}
	case http.StatusNotFound:
		return errScrape{fmt.Sprintf("nothing at %s (HTTP 404)", e.Path)}
	}
	s := fmt.Sprintf("the endpoint answered HTTP %d", code)
	if text = FirstLine(strings.TrimSpace(text)); text != "" && text != "unknown" && len(text) < 300 && !strings.HasPrefix(text, "<") {
		s += ": " + text
	}
	return errScrape{s}
}

func (c *Client) scrapeForward(ctx context.Context, e MetricsEndpoint) (io.ReadCloser, error) {
	type started struct {
		f   *Forward
		err error
	}
	ch := make(chan started, 1)
	go func() {
		f, err := c.PortForward(e.Namespace, e.Pod, "pod/"+e.Pod, 0, int(e.Port), nil)
		ch <- started{f, err}
	}()
	var s started
	select {
	case s = <-ch:
	case <-ctx.Done():
		go func() { // it cannot be interrupted: stop it when it starts
			if s := <-ch; s.f != nil {
				s.f.Stop()
			}
		}()
		return nil, ctx.Err()
	}
	if s.err != nil {
		return nil, s.err
	}
	body, err := getMetrics(ctx, e, s.f.LocalPort)
	if err != nil {
		s.f.Stop()
		return nil, err
	}
	return cancelBody{body, s.f.Stop}, nil
}

// getMetrics reads the endpoint at a local port. Like the API server does, it
// does not check the certificate, which cannot be for localhost.
func getMetrics(ctx context.Context, e MetricsEndpoint, port int) (io.ReadCloser, error) {
	tr := &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, DisableKeepAlives: true}
	hc := &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s://localhost:%d/", e.Scheme, port), nil)
	if err != nil {
		return nil, err
	}
	req.URL.Path, req.URL.RawQuery = e.Path, e.Params.Encode()
	req.Header.Set("Accept", scrapeAccept)
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		defer resp.Body.Close()
		text, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return nil, answerError(resp.StatusCode, string(text), e)
	}
	return resp.Body, nil
}
