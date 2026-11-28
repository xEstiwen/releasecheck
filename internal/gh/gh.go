package gh

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const DefaultURL = "https://api.github.com"

var ErrNotFound = errors.New("not found")

type Asset struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	URL    string `json:"url"`
	Digest string `json:"digest"`
}

type Release struct {
	TagName    string  `json:"tag_name"`
	Name       string  `json:"name"`
	Draft      bool    `json:"draft"`
	Prerelease bool    `json:"prerelease"`
	Assets     []Asset `json:"assets"`
}

type Client struct {
	BaseURL string
	Token   string
	HTTP    *http.Client
}

func (c *Client) do(ctx context.Context, path, accept string) (*http.Response, error) {
	base := c.BaseURL
	if base == "" {
		base = DefaultURL
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("User-Agent", "releasecheck")
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 5 * time.Minute}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusOK {
		return resp, nil
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return nil, ErrNotFound
	case resp.StatusCode == http.StatusUnauthorized:
		return nil, errors.New("GitHub rejected the token (401)")
	case resp.StatusCode == http.StatusTooManyRequests,
		resp.StatusCode == http.StatusForbidden && limited(resp, body):
		return nil, fmt.Errorf("rate limited by GitHub, %s", resetHint(resp))
	default:
		return nil, fmt.Errorf("GitHub answered http %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
}

func limited(resp *http.Response, body []byte) bool {
	return resp.Header.Get("Retry-After") != "" || resp.Header.Get("X-RateLimit-Remaining") == "0" ||
		strings.Contains(strings.ToLower(string(body)), "rate limit")
}

func resetHint(resp *http.Response) string {
	if v := resp.Header.Get("Retry-After"); v != "" {
		return "retry after " + v + "s"
	}
	if v := resp.Header.Get("X-RateLimit-Reset"); v != "" {
		if sec, err := strconv.ParseInt(v, 10, 64); err == nil {
			return "resets at " + time.Unix(sec, 0).UTC().Format(time.RFC3339)
		}
	}
	return "try again later, or set GITHUB_TOKEN for a higher limit"
}

// Release returns the release for tag, or the latest one when tag is empty.
func (c *Client) Release(ctx context.Context, repo, tag string) (Release, error) {
	path := "/repos/" + repo + "/releases/latest"
	if tag != "" {
		path = "/repos/" + repo + "/releases/tags/" + url.PathEscape(tag)
	}
	resp, err := c.do(ctx, path, "application/vnd.github+json")
	if err != nil {
		return Release{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	var r Release
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&r); err != nil {
		return Release{}, fmt.Errorf("decode release: %w", err)
	}
	return r, nil
}

// Open streams the content of a release asset.
func (c *Client) Open(ctx context.Context, a Asset) (io.ReadCloser, error) {
	path := strings.TrimPrefix(a.URL, c.baseOrDefault())
	resp, err := c.do(ctx, path, "application/octet-stream")
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// File returns a file of the repository at ref. found is false when the
// file does not exist.
func (c *Client) File(ctx context.Context, repo, ref, name string) (data []byte, found bool, err error) {
	resp, err := c.do(ctx, "/repos/"+repo+"/contents/"+name+"?ref="+url.QueryEscape(ref), "application/vnd.github.raw")
	if errors.Is(err, ErrNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err = io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	return data, err == nil, err
}

func (c *Client) baseOrDefault() string {
	if c.BaseURL == "" {
		return DefaultURL
	}
	return c.BaseURL
}
