package gh

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func server(t *testing.T, h http.HandlerFunc) (*Client, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return &Client{BaseURL: srv.URL, Token: "tok"}, srv
}

func TestReleaseByTagAndLatest(t *testing.T) {
	var paths []string
	c, _ := server(t, func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.EscapedPath())
		if r.Header.Get("Authorization") != "Bearer tok" || r.Header.Get("User-Agent") != "releasecheck" ||
			r.Header.Get("Accept") != "application/vnd.github+json" {
			t.Errorf("headers = %v", r.Header)
		}
		_, _ = w.Write([]byte(`{"tag_name":"v1.0.0","draft":false,"prerelease":true,"assets":[{"name":"a","size":3,"url":"u","digest":"sha256:ab"}]}`))
	})
	rel, err := c.Release(context.Background(), "o/r", "v1.0.0")
	if err != nil || rel.TagName != "v1.0.0" || !rel.Prerelease || len(rel.Assets) != 1 || rel.Assets[0].Digest != "sha256:ab" {
		t.Fatalf("rel=%+v err=%v", rel, err)
	}
	if _, err := c.Release(context.Background(), "o/r", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Release(context.Background(), "o/r", "release/1.0"); err != nil {
		t.Fatal(err)
	}
	want := []string{"/repos/o/r/releases/tags/v1.0.0", "/repos/o/r/releases/latest", "/repos/o/r/releases/tags/release%2F1.0"}
	if strings.Join(paths, " ") != strings.Join(want, " ") {
		t.Errorf("paths = %v, want %v", paths, want)
	}
}

func TestNoTokenSendsNoAuthorization(t *testing.T) {
	c, _ := server(t, func(w http.ResponseWriter, r *http.Request) {
		if _, ok := r.Header["Authorization"]; ok {
			t.Error("an Authorization header was sent without a token")
		}
		_, _ = w.Write([]byte(`{}`))
	})
	c.Token = ""
	if _, err := c.Release(context.Background(), "o/r", ""); err != nil {
		t.Fatal(err)
	}
}

func TestErrors(t *testing.T) {
	tests := []struct {
		name    string
		status  int
		headers map[string]string
		body    string
		want    string
		is      error
	}{
		{"not found", 404, nil, `{}`, "not found", ErrNotFound},
		{"unauthorized", 401, nil, `{}`, "rejected the token", nil},
		{"retry after", 403, map[string]string{"Retry-After": "30"}, `{}`, "retry after 30s", nil},
		{"reset header", 403, map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": "1800000000"}, `{}`, "resets at 2027-01-15T08:00:00Z", nil},
		{"rate limit in body", 403, nil, `{"message":"API rate limit exceeded"}`, "rate limited", nil},
		{"too many requests", 429, nil, `{}`, "rate limited", nil},
		{"plain forbidden", 403, nil, `{"message":"Resource not accessible"}`, "http 403", nil},
		{"server error", 500, nil, `oops`, "http 500", nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := server(t, func(w http.ResponseWriter, r *http.Request) {
				for k, v := range tc.headers {
					w.Header().Set(k, v)
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			})
			_, err := c.Release(context.Background(), "o/r", "v1")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.want)
			}
			if tc.is != nil && !errors.Is(err, tc.is) {
				t.Errorf("err = %v, want errors.Is %v", err, tc.is)
			}
		})
	}
}

func TestInvalidReleaseJSON(t *testing.T) {
	c, _ := server(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("<html>")) })
	if _, err := c.Release(context.Background(), "o/r", ""); err == nil || !strings.Contains(err.Error(), "decode") {
		t.Errorf("err = %v", err)
	}
}

func TestOpenDownloadsTheAsset(t *testing.T) {
	c, srv := server(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/o/r/releases/assets/7" || r.Header.Get("Accept") != "application/octet-stream" {
			t.Errorf("path=%q accept=%q", r.URL.Path, r.Header.Get("Accept"))
		}
		_, _ = w.Write([]byte("payload"))
	})
	rc, err := c.Open(context.Background(), Asset{Name: "a", URL: srv.URL + "/repos/o/r/releases/assets/7"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rc.Close() }()
	if b, _ := io.ReadAll(rc); string(b) != "payload" {
		t.Errorf("body = %q", b)
	}
}

// Go keeps the Authorization header when the host name stays the same, so the
// redirect target uses "localhost" while the API server is on 127.0.0.1, like
// api.github.com and its download host differ.
func TestOpenFollowsRedirectsWithoutLeakingTheToken(t *testing.T) {
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("the token was sent to the redirect target")
		}
		_, _ = w.Write([]byte("from cdn"))
	}))
	defer cdn.Close()
	c, srv := server(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, strings.Replace(cdn.URL, "127.0.0.1", "localhost", 1)+"/blob", http.StatusFound)
	})
	rc, err := c.Open(context.Background(), Asset{URL: srv.URL + "/repos/o/r/releases/assets/9"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rc.Close() }()
	if b, _ := io.ReadAll(rc); string(b) != "from cdn" {
		t.Errorf("body = %q", b)
	}
}

func TestFile(t *testing.T) {
	c, _ := server(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/o/r/contents/CHANGELOG.md" && r.URL.Query().Get("ref") == "v1.0.0" {
			if r.Header.Get("Accept") != "application/vnd.github.raw" {
				t.Errorf("accept = %q", r.Header.Get("Accept"))
			}
			_, _ = w.Write([]byte("# Changelog"))
			return
		}
		http.NotFound(w, r)
	})
	data, found, err := c.File(context.Background(), "o/r", "v1.0.0", "CHANGELOG.md")
	if err != nil || !found || string(data) != "# Changelog" {
		t.Fatalf("data=%q found=%v err=%v", data, found, err)
	}
	if _, found, err := c.File(context.Background(), "o/r", "v1.0.0", "missing.md"); err != nil || found {
		t.Errorf("missing file: found=%v err=%v", found, err)
	}
}

func TestUnreachableServer(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	if _, err := (&Client{BaseURL: url}).Release(context.Background(), "o/r", ""); err == nil {
		t.Error("want a network error")
	}
}
