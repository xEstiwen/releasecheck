package verify

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"testing"

	"releasecheck/internal/gh"
)

type fake struct {
	rel       gh.Release
	content   map[string]string
	changelog *string
	fileErr   error
	opened    []string
	relErr    error
}

func (f *fake) Release(context.Context, string, string) (gh.Release, error) {
	return f.rel, f.relErr
}

func (f *fake) Open(_ context.Context, a gh.Asset) (io.ReadCloser, error) {
	f.opened = append(f.opened, a.Name)
	c, ok := f.content[a.Name]
	if !ok {
		return nil, gh.ErrNotFound
	}
	return io.NopCloser(strings.NewReader(c)), nil
}

func (f *fake) File(context.Context, string, string, string) ([]byte, bool, error) {
	if f.fileErr != nil {
		return nil, false, f.fileErr
	}
	if f.changelog == nil {
		return nil, false, nil
	}
	return []byte(*f.changelog), true, nil
}

func sum(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func ptr(s string) *string { return &s }

// release builds a consistent release: the given files plus a SHA256SUMS.txt
// that covers them all.
func release(files map[string]string) *fake {
	f := &fake{rel: gh.Release{TagName: "v1.2.3"}, content: map[string]string{}, changelog: ptr("# Changelog\n\n## 1.2.3 - 2026-01-01\n")}
	var names []string
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	var lines []string
	for _, n := range names {
		f.content[n] = files[n]
		f.rel.Assets = append(f.rel.Assets, gh.Asset{Name: n, Size: int64(len(files[n]))})
		lines = append(lines, sum(files[n])+"  "+n)
	}
	f.content["SHA256SUMS.txt"] = strings.Join(lines, "\n") + "\n"
	f.rel.Assets = append(f.rel.Assets, gh.Asset{Name: "SHA256SUMS.txt", Size: int64(len(f.content["SHA256SUMS.txt"]))})
	return f
}

var base = map[string]string{
	"tool-linux-amd64":       "linux binary",
	"tool-darwin-arm64":      "mac binary",
	"tool-windows-amd64.exe": "windows binary",
}

func run(t *testing.T, f *fake, o Options) []Result {
	t.Helper()
	_, res, err := Run(context.Background(), f, "o/r", "v1.2.3", o)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	return res
}

func find(res []Result, check string) *Result {
	for i := range res {
		if res[i].Check == check {
			return &res[i]
		}
	}
	return nil
}

func want(t *testing.T, res []Result, check string, status Status, contains string) {
	t.Helper()
	r := find(res, check)
	if r == nil {
		t.Fatalf("no %q result in %+v", check, res)
	}
	if r.Status != status || !strings.Contains(r.Detail, contains) {
		t.Errorf("%s = %s %q, want %s containing %q", check, r.Status, r.Detail, status, contains)
	}
}

func TestConsistentReleasePasses(t *testing.T) {
	res := run(t, release(base), Options{})
	if Failed(res) {
		t.Fatalf("unexpected failure: %+v", res)
	}
	want(t, res, "published", Pass, "v1.2.3")
	want(t, res, "assets", Pass, "4 assets")
	want(t, res, "coverage", Pass, "SHA256SUMS.txt")
	want(t, res, "checksums", Pass, "3 verified by download")
	want(t, res, "changelog", Pass, "1.2.3")
	for _, r := range res {
		if r.Status == Warn {
			t.Errorf("unexpected warning: %+v", r)
		}
	}
}

func TestDraftAndPrerelease(t *testing.T) {
	f := release(base)
	f.rel.Draft = true
	want(t, run(t, f, Options{}), "published", Fail, "draft")
	f = release(base)
	f.rel.Prerelease = true
	res := run(t, f, Options{})
	want(t, res, "published", Warn, "pre-release")
	if Failed(res) {
		t.Error("a pre-release alone must not fail the check")
	}
}

func TestNoAssets(t *testing.T) {
	f := &fake{rel: gh.Release{TagName: "v1.2.3"}}
	res := run(t, f, Options{})
	want(t, res, "assets", Fail, "no assets")
	if !Failed(res) {
		t.Error("want a failure")
	}
}

func TestMissingChecksumFile(t *testing.T) {
	f := release(base)
	f.rel.Assets = f.rel.Assets[:3]
	want(t, run(t, f, Options{}), "checksum file", Fail, "no checksum file")
}

func TestAssetNotCoveredByChecksums(t *testing.T) {
	f := release(base)
	f.rel.Assets = append(f.rel.Assets, gh.Asset{Name: "tool-linux-arm64"})
	f.content["tool-linux-arm64"] = "forgotten"
	res := run(t, f, Options{})
	want(t, res, "coverage", Fail, "tool-linux-arm64")
}

func TestStaleChecksumEntry(t *testing.T) {
	f := release(base)
	f.content["SHA256SUMS.txt"] += sum("x") + "  tool-freebsd-amd64\n"
	res := run(t, f, Options{})
	want(t, res, "stale entries", Warn, "tool-freebsd-amd64")
	if Failed(res) {
		t.Error("a stale entry alone must not fail the check")
	}
}

func TestTamperedAssetIsCaught(t *testing.T) {
	f := release(base)
	f.content["tool-darwin-arm64"] = "tampered after the checksums were made"
	res := run(t, f, Options{})
	want(t, res, "checksums", Fail, "tool-darwin-arm64")
	if strings.Contains(find(res, "checksums").Detail, "tool-linux-amd64") {
		t.Error("an intact asset was reported as tampered")
	}
}

func TestChecksumFileFormats(t *testing.T) {
	f := release(base)
	var lines []string
	for _, n := range []string{"tool-darwin-arm64", "tool-linux-amd64", "tool-windows-amd64.exe"} {
		lines = append(lines, strings.ToUpper(sum(base[n]))+" *"+n)
	}
	f.content["SHA256SUMS.txt"] = "# generated\r\n\r\n" + strings.Join(lines, "\r\n") + "\r\nnot a checksum line\r\n"
	res := run(t, f, Options{})
	if Failed(res) {
		t.Fatalf("binary marker, upper case digits and CRLF must be accepted: %+v", res)
	}
	want(t, res, "checksums", Pass, "3 verified")
}

func TestPerAssetChecksumFiles(t *testing.T) {
	f := &fake{rel: gh.Release{TagName: "v1.2.3"}, content: map[string]string{}}
	add := func(name, body string) {
		f.rel.Assets = append(f.rel.Assets, gh.Asset{Name: name, Size: int64(len(body))})
		f.content[name] = body
	}
	add("a.tar.gz", "archive a")
	add("b.tar.gz", "archive b")
	add("a.tar.gz.sha256", sum("archive a")+"  a.tar.gz\n")
	add("b.tar.gz.sha256", sum("archive b")+"\n")
	res := run(t, f, Options{})
	if Failed(res) {
		t.Fatalf("per-asset checksum files must be understood: %+v", res)
	}
	want(t, res, "checksum file", Pass, "a.tar.gz.sha256, b.tar.gz.sha256")
	want(t, res, "checksums", Pass, "2 verified")
}

func TestConflictingChecksumFiles(t *testing.T) {
	f := release(base)
	f.rel.Assets = append(f.rel.Assets, gh.Asset{Name: "tool-linux-amd64.sha256"})
	f.content["tool-linux-amd64.sha256"] = sum("something else") + "  tool-linux-amd64\n"
	want(t, run(t, f, Options{}), "conflicts", Fail, "tool-linux-amd64")
}

func TestEmptyChecksumFile(t *testing.T) {
	f := release(base)
	f.content["SHA256SUMS.txt"] = "nothing useful\n"
	want(t, run(t, f, Options{}), "coverage", Fail, "no sha256 entries")
}

func TestDigestFromGitHub(t *testing.T) {
	f := release(base)
	for i := range f.rel.Assets {
		if f.rel.Assets[i].Name == "tool-linux-amd64" {
			f.rel.Assets[i].Digest = "sha256:" + sum("a different file")
		}
	}
	want(t, run(t, f, Options{}), "digests", Fail, "tool-linux-amd64")
}

func TestNoDownloadUsesDigests(t *testing.T) {
	f := release(base)
	for i := range f.rel.Assets {
		if f.rel.Assets[i].Name != "SHA256SUMS.txt" {
			f.rel.Assets[i].Digest = "sha256:" + sum(base[f.rel.Assets[i].Name])
		}
	}
	res := run(t, f, Options{NoDownload: true})
	want(t, res, "checksums", Pass, "3 verified against the digests")
	if len(f.opened) != 1 || f.opened[0] != "SHA256SUMS.txt" {
		t.Errorf("opened %v, only the checksum file may be read without downloading", f.opened)
	}
}

func TestNoDownloadWithoutDigestsIsNotVerified(t *testing.T) {
	res := run(t, release(base), Options{NoDownload: true})
	want(t, res, "skipped", Warn, "no digest from GitHub")
	want(t, res, "checksums", Pass, "0 verified")
}

func TestOversizedAssetsAreSkipped(t *testing.T) {
	f := release(base)
	for i := range f.rel.Assets {
		if f.rel.Assets[i].Name == "tool-linux-amd64" {
			f.rel.Assets[i].Size = 900 << 20
		}
	}
	res := run(t, f, Options{})
	want(t, res, "skipped", Warn, "tool-linux-amd64")
	for _, n := range f.opened {
		if n == "tool-linux-amd64" {
			t.Error("an oversized asset was downloaded")
		}
	}
}

func TestStreamLargerThanReportedSizeIsRefused(t *testing.T) {
	f := release(base)
	f.content["tool-linux-amd64"] = strings.Repeat("x", 4096)
	_, _, err := Run(context.Background(), f, "o/r", "v1.2.3", Options{MaxAssetBytes: 1024})
	if err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("err = %v, want a refusal to read an unbounded stream", err)
	}
}

func TestPlatforms(t *testing.T) {
	res := run(t, release(base), Options{Platforms: []string{"linux/amd64", "darwin/arm64", "windows/amd64"}})
	want(t, res, "platforms", Pass, "linux/amd64")

	res = run(t, release(base), Options{Platforms: []string{"linux/arm64", "freebsd/amd64"}})
	want(t, res, "platforms", Warn, "linux/arm64, freebsd/amd64")
}

// "win" used to be an alias of windows and matches inside "darwin"; "x86"
// used to be an alias of 386 and matches inside "x86_64".
func TestPlatformMatchingDoesNotConfuseSimilarNames(t *testing.T) {
	macOnly := release(map[string]string{"tool-darwin-amd64": "m", "tool-linux-x86_64": "l"})
	res := run(t, macOnly, Options{Platforms: []string{"windows/amd64"}})
	want(t, res, "platforms", Warn, "windows/amd64")

	res = run(t, macOnly, Options{Platforms: []string{"linux/386"}})
	want(t, res, "platforms", Warn, "linux/386")
}

func TestPlatformAliases(t *testing.T) {
	f := release(map[string]string{"tool_Linux_x86_64.tar.gz": "a", "tool_macOS_aarch64.zip": "b", "tool.exe": "c"})
	res := run(t, f, Options{Platforms: []string{"linux/amd64", "darwin/arm64"}})
	want(t, res, "platforms", Pass, "")
}

func TestChangelogVariants(t *testing.T) {
	for name, body := range map[string]string{
		"dated heading":  "## 1.2.3 - 2026-01-01\n",
		"bracketed":      "## [1.2.3] - 2026-01-01\n",
		"with v":         "# v1.2.3\n",
		"end of file":    "## 1.2.3",
		"deeper heading": "### 1.2.3 (2026)\n",
	} {
		f := release(base)
		f.changelog = ptr("# Changelog\n\n" + body)
		want(t, run(t, f, Options{}), "changelog", Pass, "1.2.3")
		_ = name
	}
}

func TestChangelogProblemsAreWarningsNotFailures(t *testing.T) {
	cases := map[string]func(*fake){
		"other version": func(f *fake) { f.changelog = ptr("## 1.2.30 - later\n## 0.1.2\n") },
		"missing file":  func(f *fake) { f.changelog = nil },
		"read error":    func(f *fake) { f.fileErr = errors.New("boom") },
		"mention only":  func(f *fake) { f.changelog = ptr("Released 1.2.3 yesterday\n") },
	}
	for name, mutate := range cases {
		f := release(base)
		mutate(f)
		res := run(t, f, Options{})
		r := find(res, "changelog")
		if r == nil || r.Status != Warn {
			t.Errorf("%s: changelog = %+v, want a warning", name, r)
		}
		if Failed(res) {
			t.Errorf("%s: a changelog problem must not fail the release", name)
		}
	}
}

func TestErrorsFromGitHubAreReturned(t *testing.T) {
	f := release(base)
	f.relErr = gh.ErrNotFound
	if _, _, err := Run(context.Background(), f, "o/r", "v1.2.3", Options{}); !errors.Is(err, gh.ErrNotFound) {
		t.Errorf("err = %v", err)
	}

	f = release(base)
	delete(f.content, "SHA256SUMS.txt")
	if _, _, err := Run(context.Background(), f, "o/r", "v1.2.3", Options{}); err == nil {
		t.Error("an unreadable checksum file must be reported as an error")
	}
}

func TestFailedHelper(t *testing.T) {
	if Failed(nil) || Failed([]Result{{Status: Pass}, {Status: Warn}}) || !Failed([]Result{{Status: Pass}, {Status: Fail}}) {
		t.Error("Failed is wrong")
	}
}

func TestResultsDoNotMentionMoreThanTheyDid(t *testing.T) {
	var out bytes.Buffer
	for _, r := range run(t, release(base), Options{}) {
		fmt.Fprintln(&out, r.Check, r.Status, r.Detail)
	}
	if strings.Contains(out.String(), "%!") {
		t.Errorf("formatting error in output:\n%s", out.String())
	}
}
