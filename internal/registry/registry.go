package registry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

var (
	// ErrPrivate is a registry that does not answer without credentials.
	ErrPrivate = errors.New("private: the registry asks for credentials")
	errMissing = errors.New("not found in the registry")
)

const (
	maxPages = 100
	maxBody  = 16 << 20
)

// Client reads registries anonymously, over HTTPS only.
type Client struct {
	HTTP *http.Client

	mu     sync.Mutex
	tokens map[string]string // by repository
	lists  map[string]*tagList
}

type tagList struct {
	once sync.Once
	tags []string
	err  error
}

// New returns a client that remembers what it read.
func New() *Client {
	return &Client{HTTP: &http.Client{Timeout: 20 * time.Second}, tokens: map[string]string{}, lists: map[string]*tagList{}}
}

// Status is how an image compares with its registry.
type Status struct {
	Latest string // the newest tag of the same kind
	Level  string // what changes: major, minor, patch, build; "moved": the tag has another image now; "": up to date
	Behind int    // versions newer than this one
	Err    error
}

// Check compares an image, as a full name with a tag
// ("docker.io/library/nginx:1.27"), with its registry. digests are those it
// was pulled with: they tell whether the tag has moved, as "latest" does, and
// "1.27" at every patch.
func (c *Client) Check(ctx context.Context, image string, digests []string) Status {
	host, rest, ok := strings.Cut(image, "/")
	i := strings.LastIndex(rest, ":")
	if !ok || i < 0 || strings.Contains(rest, "@") {
		return Status{Err: errors.New("no tag to compare")}
	}
	repo, tag := rest[:i], rest[i+1:]
	if _, isVersion := parseVersion(tag); isVersion {
		tags, err := c.tags(ctx, host, repo)
		if err != nil {
			return Status{Err: err}
		}
		latest, level, behind, _ := Newer(tag, tags)
		if level != "" || len(digests) == 0 {
			return Status{Latest: latest, Level: level, Behind: behind}
		}
	} else if len(digests) == 0 {
		return Status{Err: errors.New("the tag is not a version")}
	}
	d, err := c.digest(ctx, host, repo, tag)
	if err != nil {
		return Status{Err: err}
	}
	if slices.ContainsFunc(digests, func(s string) bool { return strings.HasSuffix(s, d) }) {
		return Status{Latest: tag}
	}
	return Status{Latest: tag, Level: "moved"}
}

func base(host string) string {
	if host == "docker.io" {
		host = "registry-1.docker.io"
	}
	return "https://" + host
}

func (c *Client) tags(ctx context.Context, host, repo string) ([]string, error) {
	c.mu.Lock()
	l := c.lists[host+"/"+repo]
	if l == nil {
		l = &tagList{}
		c.lists[host+"/"+repo] = l
	}
	c.mu.Unlock()
	l.once.Do(func() { l.tags, l.err = c.readTags(ctx, host, repo) })
	return l.tags, l.err
}

func (c *Client) readTags(ctx context.Context, host, repo string) ([]string, error) {
	next, err := url.Parse(base(host) + "/v2/" + repo + "/tags/list?n=1000")
	if err != nil {
		return nil, err
	}
	var out []string
	for range maxPages {
		res, err := c.get(ctx, http.MethodGet, next, repo)
		if err != nil {
			return nil, err
		}
		var page struct {
			Tags []string `json:"tags"`
		}
		err = json.NewDecoder(io.LimitReader(res.Body, maxBody)).Decode(&page)
		res.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("the list of tags: %w", err)
		}
		out = append(out, page.Tags...)
		link := nextLink.FindStringSubmatch(res.Header.Get("Link"))
		if link == nil {
			return out, nil
		}
		n, err := next.Parse(link[1])
		if err != nil || n.Host != next.Host || n.Scheme != next.Scheme {
			return nil, errors.New("the registry gives an invalid next page")
		}
		next = n
	}
	return nil, errors.New("too many tags to read")
}

func (c *Client) digest(ctx context.Context, host, repo, tag string) (string, error) {
	u, err := url.Parse(base(host) + "/v2/" + repo + "/manifests/" + tag)
	if err != nil {
		return "", err
	}
	res, err := c.get(ctx, http.MethodHead, u, repo)
	if err != nil {
		return "", err
	}
	res.Body.Close()
	if d := res.Header.Get("Docker-Content-Digest"); d != "" {
		return d, nil
	}
	return "", errors.New("the registry does not give the digest")
}

var (
	nextLink  = regexp.MustCompile(`<([^>]+)>\s*;\s*rel="?next"?`)
	challenge = regexp.MustCompile(`(\w+)="([^"]*)"`)
)

// get sends a request, with an anonymous token if the registry wants one.
func (c *Client) get(ctx context.Context, method string, u *url.URL, repo string) (*http.Response, error) {
	key := u.Host + "/" + repo
	for try := 0; ; try++ {
		req, err := http.NewRequestWithContext(ctx, method, u.String(), nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", "kscope")
		if strings.Contains(u.Path, "/manifests/") {
			req.Header.Set("Accept", "application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.v2+json")
		}
		c.mu.Lock()
		if t := c.tokens[key]; t != "" {
			req.Header.Set("Authorization", "Bearer "+t)
		}
		c.mu.Unlock()
		res, err := c.HTTP.Do(req)
		if err != nil {
			var ue *url.Error
			if errors.As(err, &ue) {
				err = ue.Err // without the address, already known
			}
			return nil, err
		}
		if res.StatusCode == http.StatusOK {
			return res, nil
		}
		res.Body.Close()
		switch res.StatusCode {
		case http.StatusUnauthorized:
			if try > 0 {
				return nil, ErrPrivate
			}
			t, err := c.token(ctx, res.Header.Get("WWW-Authenticate"), repo)
			if err != nil {
				return nil, err
			}
			c.mu.Lock()
			c.tokens[key] = t
			c.mu.Unlock()
		case http.StatusForbidden:
			return nil, ErrPrivate
		case http.StatusNotFound:
			return nil, errMissing
		case http.StatusTooManyRequests:
			return nil, errors.New("too many requests: the registry asks to wait")
		default:
			return nil, errors.New("the registry answers " + res.Status)
		}
	}
}

// token asks for an anonymous one, as the registry says to.
func (c *Client) token(ctx context.Context, header, repo string) (string, error) {
	scheme, rest, _ := strings.Cut(header, " ")
	if !strings.EqualFold(scheme, "Bearer") {
		return "", ErrPrivate
	}
	args := map[string]string{}
	for _, m := range challenge.FindAllStringSubmatch(rest, -1) {
		args[m[1]] = m[2]
	}
	u, err := url.Parse(args["realm"])
	if err != nil || u.Scheme != "https" {
		return "", ErrPrivate
	}
	q := u.Query()
	if args["service"] != "" {
		q.Set("service", args["service"])
	}
	q.Set("scope", "repository:"+repo+":pull")
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "kscope")
	res, err := c.HTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	var t struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if res.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&t) != nil {
		return "", ErrPrivate
	}
	if t.Token == "" {
		t.Token = t.AccessToken
	}
	if t.Token == "" {
		return "", ErrPrivate
	}
	return t.Token, nil
}
