package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"regexp"
	"strings"

	"releasecheck/internal/gh"
	"releasecheck/internal/verify"
)

var version = "dev"

var repoRe = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})/[A-Za-z0-9._-]{1,100}$`)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr, gh.DefaultURL, token)
	stop()
	os.Exit(code)
}

// run returns 0 when no check failed, 1 when one did, and 2 on usage or
// network errors.
func run(ctx context.Context, args []string, stdout, stderr io.Writer, baseURL string, tokenFn func() string) int {
	fs := flag.NewFlagSet("releasecheck", flag.ContinueOnError)
	fs.SetOutput(stderr)
	platforms := fs.String("platforms", "", "comma separated os/arch pairs that must have an asset, e.g. linux/amd64,windows/amd64")
	noDownload := fs.Bool("no-download", false, "trust the digests reported by GitHub instead of hashing the assets")
	maxMiB := fs.Int64("max-size", 300, "largest asset to download, in MiB")
	asJSON := fs.Bool("json", false, "print JSON")
	showVersion := fs.Bool("version", false, "print version and exit")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(stderr, "usage: releasecheck [flags] owner/repo [tag]")
		fs.PrintDefaults()
	}
	// flag stops at the first argument that is not a flag, so keep parsing
	// to accept "releasecheck owner/repo v1.0.0 -json" as well.
	var pos []string
	for rest := args; ; {
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		if rest = fs.Args(); len(rest) == 0 {
			break
		}
		pos, rest = append(pos, rest[0]), rest[1:]
	}
	if *showVersion {
		_, _ = fmt.Fprintln(stdout, version)
		return 0
	}
	if len(pos) < 1 || len(pos) > 2 {
		fs.Usage()
		return 2
	}
	repo, tag := pos[0], ""
	if len(pos) == 2 {
		tag = pos[1]
	}
	if !repoRe.MatchString(repo) {
		_, _ = fmt.Fprintf(stderr, "releasecheck: %q is not owner/name\n", repo)
		return 2
	}

	var want []string
	for _, p := range strings.Split(*platforms, ",") {
		if p = strings.TrimSpace(p); p != "" {
			want = append(want, p)
		}
	}

	client := &gh.Client{BaseURL: baseURL, Token: tokenFn()}
	rel, res, err := verify.Run(ctx, client, repo, tag, verify.Options{
		Platforms: want, NoDownload: *noDownload, MaxAssetBytes: *maxMiB << 20,
	})
	if err != nil {
		if errors.Is(err, gh.ErrNotFound) {
			what := "the latest release"
			if tag != "" {
				what = "release " + tag
			}
			_, _ = fmt.Fprintf(stderr, "releasecheck: %s of %s was not found\n", what, repo)
		} else {
			_, _ = fmt.Fprintln(stderr, "releasecheck:", err)
		}
		return 2
	}

	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(map[string]any{"repo": repo, "tag": rel.TagName, "results": res, "failed": verify.Failed(res)}); err != nil {
			_, _ = fmt.Fprintln(stderr, "releasecheck:", err)
			return 2
		}
	} else {
		writeText(stdout, repo, rel.TagName, res)
	}
	if verify.Failed(res) {
		return 1
	}
	return 0
}

func writeText(w io.Writer, repo, tag string, res []verify.Result) {
	_, _ = fmt.Fprintf(w, "%s %s\n", repo, tag)
	warns := 0
	for _, r := range res {
		if r.Status == verify.Warn {
			warns++
		}
		_, _ = fmt.Fprintf(w, "  %-4s  %-14s %s\n", r.Status, r.Check, r.Detail)
	}
	if verify.Failed(res) {
		_, _ = fmt.Fprintln(w, "result: FAILED")
		return
	}
	_, _ = fmt.Fprintf(w, "result: ok, %d warning(s)\n", warns)
}

// token returns GITHUB_TOKEN, GH_TOKEN or the gh CLI's token. It may be empty:
// public releases can be checked anonymously at a lower rate limit.
func token() string {
	for _, k := range []string{"GITHUB_TOKEN", "GH_TOKEN"} {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	if out, err := exec.Command("gh", "auth", "token").Output(); err == nil {
		return strings.TrimSpace(string(out))
	}
	return ""
}
