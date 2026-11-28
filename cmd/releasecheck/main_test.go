package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func sum(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func invoke(t *testing.T, srv *httptest.Server, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := run(context.Background(), args, &out, &errb, srv.URL, func() string { return "" })
	return code, out.String(), errb.String()
}

// stableFake serves one release the way the GitHub API does, with assets
// in a fixed order so that their ids are known.
func stableFake(t *testing.T, tamper, draft bool) *httptest.Server {
	t.Helper()
	order := []string{"SHA256SUMS.txt", "tool-linux-amd64", "tool-windows-amd64.exe"}
	body := map[string]string{
		"tool-linux-amd64":       "linux",
		"tool-windows-amd64.exe": "windows",
	}
	body["SHA256SUMS.txt"] = fmt.Sprintf("%s  tool-linux-amd64\n%s  tool-windows-amd64.exe\n", sum("linux"), sum("windows"))
	if tamper {
		body["tool-linux-amd64"] = "not what was hashed"
	}
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case p == "/repos/o/r/releases/latest" || p == "/repos/o/r/releases/tags/v1.0.0":
			var assets []string
			for i, name := range order {
				assets = append(assets, fmt.Sprintf(`{"name":%q,"size":%d,"url":"%s/repos/o/r/releases/assets/%d"}`, name, len(body[name]), srv.URL, i))
			}
			_, _ = fmt.Fprintf(w, `{"tag_name":"v1.0.0","draft":%t,"assets":[%s]}`, draft, strings.Join(assets, ","))
		case strings.HasPrefix(p, "/repos/o/r/releases/assets/"):
			var i int
			_, _ = fmt.Sscanf(strings.TrimPrefix(p, "/repos/o/r/releases/assets/"), "%d", &i)
			_, _ = w.Write([]byte(body[order[i]]))
		case p == "/repos/o/r/contents/CHANGELOG.md":
			_, _ = w.Write([]byte("## 1.0.0 - 2026-01-01\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestConsistentReleaseExitsZero(t *testing.T) {
	code, out, errOut := invoke(t, stableFake(t, false, false), "o/r", "v1.0.0")
	if code != 0 {
		t.Fatalf("exit %d\n%s%s", code, out, errOut)
	}
	for _, want := range []string{"o/r v1.0.0", "PASS", "2 verified by download", "result: ok, 0 warning(s)"} {
		if !strings.Contains(out, want) {
			t.Errorf("output is missing %q:\n%s", want, out)
		}
	}
}

func TestLatestIsTheDefault(t *testing.T) {
	if code, out, _ := invoke(t, stableFake(t, false, false), "o/r"); code != 0 || !strings.Contains(out, "v1.0.0") {
		t.Errorf("code=%d out=%s", code, out)
	}
}

func TestTamperedAssetExitsOne(t *testing.T) {
	code, out, _ := invoke(t, stableFake(t, true, false), "o/r", "v1.0.0")
	if code != 1 || !strings.Contains(out, "FAIL") || !strings.Contains(out, "tool-linux-amd64") || !strings.Contains(out, "result: FAILED") {
		t.Errorf("code=%d\n%s", code, out)
	}
}

func TestDraftExitsOne(t *testing.T) {
	if code, out, _ := invoke(t, stableFake(t, false, true), "o/r", "v1.0.0"); code != 1 || !strings.Contains(out, "draft") {
		t.Errorf("code=%d\n%s", code, out)
	}
}

func TestPlatformsFlagWarnsButDoesNotFail(t *testing.T) {
	code, out, _ := invoke(t, stableFake(t, false, false), "-platforms", "linux/amd64, darwin/arm64", "o/r", "v1.0.0")
	if code != 0 || !strings.Contains(out, "WARN") || !strings.Contains(out, "darwin/arm64") {
		t.Errorf("code=%d\n%s", code, out)
	}
}

func TestJSON(t *testing.T) {
	code, out, _ := invoke(t, stableFake(t, true, false), "-json", "o/r", "v1.0.0")
	if code != 1 {
		t.Fatalf("exit %d", code)
	}
	var got struct {
		Repo    string
		Tag     string
		Failed  bool
		Results []struct{ Check, Status, Detail string }
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, out)
	}
	if got.Repo != "o/r" || got.Tag != "v1.0.0" || !got.Failed || len(got.Results) == 0 {
		t.Errorf("json = %+v", got)
	}
}

func TestUnknownReleaseExitsTwoWithAClearMessage(t *testing.T) {
	code, _, errOut := invoke(t, stableFake(t, false, false), "o/r", "v9.9.9")
	if code != 2 || !strings.Contains(errOut, "release v9.9.9 of o/r was not found") {
		t.Errorf("code=%d err=%q", code, errOut)
	}
}

func TestUsageErrors(t *testing.T) {
	srv := stableFake(t, false, false)
	cases := map[string][]string{
		"no arguments":   {},
		"too many":       {"o/r", "v1", "extra"},
		"not owner/name": {"just-a-name"},
		"injection":      {"o/r/../../x"},
		"unknown flag":   {"-nope", "o/r"},
	}
	for name, args := range cases {
		if code, _, _ := invoke(t, srv, args...); code != 2 {
			t.Errorf("%s: exit %d, want 2", name, code)
		}
	}
}

func TestNetworkErrorExitsTwo(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	var out, errb bytes.Buffer
	if code := run(context.Background(), []string{"o/r"}, &out, &errb, srv.URL, func() string { return "" }); code != 2 {
		t.Errorf("exit %d, want 2", code)
	}
}

func TestVersion(t *testing.T) {
	if _, out, _ := invoke(t, stableFake(t, false, false), "-version"); strings.TrimSpace(out) != "dev" {
		t.Errorf("version = %q", out)
	}
}

func TestTokenFromEnvironment(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", " abc ")
	if got := token(); got != "abc" {
		t.Errorf("token = %q", got)
	}
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_TOKEN", "fallback")
	if got := token(); got != "fallback" {
		t.Errorf("fallback = %q", got)
	}
}

func TestFlagsMayFollowTheArguments(t *testing.T) {
	srv := stableFake(t, false, false)
	for name, args := range map[string][]string{
		"after":       {"o/r", "v1.0.0", "-json"},
		"in between":  {"o/r", "-platforms", "linux/amd64", "v1.0.0"},
		"before":      {"-json", "o/r", "v1.0.0"},
		"only a repo": {"o/r", "-json"},
	} {
		code, out, errOut := invoke(t, srv, args...)
		if code != 0 {
			t.Errorf("%s: exit %d, stderr %q", name, code, errOut)
		}
		if strings.Contains(strings.Join(args, " "), "-json") && !strings.Contains(out, `"repo": "o/r"`) {
			t.Errorf("%s: -json was ignored: %s", name, out)
		}
	}
	if code, _, _ := invoke(t, srv, "o/r", "v1.0.0", "extra", "-json"); code != 2 {
		t.Errorf("three positional arguments: exit %d, want 2", code)
	}
}
