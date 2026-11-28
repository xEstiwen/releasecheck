package verify

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"

	"releasecheck/internal/gh"
)

type Status string

const (
	Pass Status = "PASS"
	Warn Status = "WARN"
	Fail Status = "FAIL"
)

type Result struct {
	Check  string `json:"check"`
	Status Status `json:"status"`
	Detail string `json:"detail"`
}

type Source interface {
	Release(ctx context.Context, repo, tag string) (gh.Release, error)
	Open(ctx context.Context, a gh.Asset) (io.ReadCloser, error)
	File(ctx context.Context, repo, ref, name string) ([]byte, bool, error)
}

type Options struct {
	// Platforms like "linux/amd64"; each one must be present in an asset name.
	Platforms []string
	// NoDownload trusts the digests GitHub reports instead of hashing the assets.
	NoDownload bool
	// MaxAssetBytes skips hashing for larger assets, with a warning.
	MaxAssetBytes int64
}

var checksumName = regexp.MustCompile(`(?i)(sha256sums?|checksums?|\.sha256(sum)?$)`)

// Run checks that a release is complete and consistent. The returned error
// is for failures to reach GitHub, problems with the release are results.
func Run(ctx context.Context, src Source, repo, tag string, o Options) (gh.Release, []Result, error) {
	rel, err := src.Release(ctx, repo, tag)
	if err != nil {
		return gh.Release{}, nil, err
	}
	if o.MaxAssetBytes <= 0 {
		o.MaxAssetBytes = 300 << 20
	}

	var res []Result
	add := func(check string, s Status, format string, a ...any) {
		res = append(res, Result{check, s, fmt.Sprintf(format, a...)})
	}

	switch {
	case rel.Draft:
		add("published", Fail, "%s is still a draft", rel.TagName)
	case rel.Prerelease:
		add("published", Warn, "%s is marked as a pre-release", rel.TagName)
	default:
		add("published", Pass, "%s is published", rel.TagName)
	}

	if len(rel.Assets) == 0 {
		add("assets", Fail, "the release has no assets")
		return rel, append(res, changelog(ctx, src, repo, rel.TagName)...), nil
	}
	add("assets", Pass, "%d assets", len(rel.Assets))

	res = append(res, platforms(rel, o.Platforms)...)

	sums := findChecksumFiles(rel)
	if len(sums) == 0 {
		add("checksum file", Fail, "no checksum file such as SHA256SUMS.txt among the assets")
		return rel, append(res, changelog(ctx, src, repo, rel.TagName)...), nil
	}
	names := make([]string, len(sums))
	for i, a := range sums {
		names[i] = a.Name
	}
	add("checksum file", Pass, "%s", strings.Join(names, ", "))

	listed, conflicts, err := readChecksums(ctx, src, sums)
	if err != nil {
		return rel, nil, err
	}
	if len(conflicts) > 0 {
		add("conflicts", Fail, "checksum files disagree about: %s", strings.Join(conflicts, ", "))
	}
	res = append(res, coverage(rel, sums, listed)...)
	hashes, err := hashing(ctx, src, rel, sums, listed, o)
	if err != nil {
		return rel, nil, err
	}
	res = append(res, hashes...)
	res = append(res, changelog(ctx, src, repo, rel.TagName)...)
	return rel, res, nil
}

func findChecksumFiles(rel gh.Release) []gh.Asset {
	var out []gh.Asset
	for _, a := range rel.Assets {
		if checksumName.MatchString(a.Name) {
			out = append(out, a)
		}
	}
	return out
}

func isChecksum(sums []gh.Asset, name string) bool {
	for _, a := range sums {
		if a.Name == name {
			return true
		}
	}
	return false
}

// readChecksums merges every checksum file. A line is "<sha256>  <name>",
// optionally with a leading '*' on the name. A file that holds only a digest
// (name.sha256) describes the asset named without that suffix.
func readChecksums(ctx context.Context, src Source, sums []gh.Asset) (listed map[string]string, conflicts []string, err error) {
	listed = map[string]string{}
	seen := map[string]bool{}
	for _, a := range sums {
		rc, err := src.Open(ctx, a)
		if err != nil {
			return nil, nil, err
		}
		sc := bufio.NewScanner(io.LimitReader(rc, 1<<20))
		for sc.Scan() {
			f := strings.Fields(sc.Text())
			var name, sum string
			switch {
			case len(f) == 2 && isDigest(f[0]):
				name, sum = strings.TrimPrefix(f[1], "*"), strings.ToLower(f[0])
			case len(f) == 1 && isDigest(f[0]):
				name, sum = strings.TrimSuffix(strings.TrimSuffix(a.Name, ".sha256sum"), ".sha256"), strings.ToLower(f[0])
			default:
				continue
			}
			if prev, ok := listed[name]; ok && prev != sum && !seen[name] {
				conflicts = append(conflicts, name)
				seen[name] = true
			}
			listed[name] = sum
		}
		scanErr := sc.Err()
		_ = rc.Close()
		if scanErr != nil {
			return nil, nil, scanErr
		}
	}
	sort.Strings(conflicts)
	return listed, conflicts, nil
}

func isDigest(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func coverage(rel gh.Release, sums []gh.Asset, listed map[string]string) []Result {
	have := map[string]bool{}
	var missing []string
	for _, a := range rel.Assets {
		have[a.Name] = true
		if isChecksum(sums, a.Name) {
			continue
		}
		if _, ok := listed[a.Name]; !ok {
			missing = append(missing, a.Name)
		}
	}
	var extra []string
	for name := range listed {
		if !have[name] {
			extra = append(extra, name)
		}
	}
	sort.Strings(missing)
	sort.Strings(extra)

	var res []Result
	if len(listed) == 0 {
		return []Result{{"coverage", Fail, sumsLabel(sums) + " contains no sha256 entries"}}
	}
	if len(missing) > 0 {
		res = append(res, Result{"coverage", Fail, "not listed in " + sumsLabel(sums) + ": " + strings.Join(missing, ", ")})
	} else {
		res = append(res, Result{"coverage", Pass, "every asset is listed in " + sumsLabel(sums)})
	}
	if len(extra) > 0 {
		res = append(res, Result{"stale entries", Warn, sumsLabel(sums) + " lists files that are not assets: " + strings.Join(extra, ", ")})
	}
	return res
}

func hashing(ctx context.Context, src Source, rel gh.Release, sums []gh.Asset, listed map[string]string, o Options) ([]Result, error) {
	var bad, skipped, mismatchDigest []string
	verified := 0
	for _, a := range rel.Assets {
		want, ok := listed[a.Name]
		if !ok || isChecksum(sums, a.Name) {
			continue
		}
		api := strings.ToLower(strings.TrimPrefix(a.Digest, "sha256:"))
		if api != "" && api != want {
			mismatchDigest = append(mismatchDigest, a.Name)
		}
		if o.NoDownload {
			switch api {
			case "":
				skipped = append(skipped, a.Name+" (no digest from GitHub)")
			case want:
				verified++
			}
			continue
		}
		if a.Size > o.MaxAssetBytes {
			skipped = append(skipped, fmt.Sprintf("%s (%d MiB, over the limit)", a.Name, a.Size>>20))
			continue
		}
		got, err := hashAsset(ctx, src, a, o.MaxAssetBytes)
		if err != nil {
			return nil, err
		}
		if got != want {
			bad = append(bad, a.Name)
			continue
		}
		verified++
	}

	how := "by download"
	if o.NoDownload {
		how = "against the digests reported by GitHub"
	}
	var res []Result
	if len(bad) > 0 {
		sort.Strings(bad)
		res = append(res, Result{"checksums", Fail, "hash does not match " + sumsLabel(sums) + ": " + strings.Join(bad, ", ")})
	} else {
		res = append(res, Result{"checksums", Pass, fmt.Sprintf("%d verified %s", verified, how)})
	}
	if len(mismatchDigest) > 0 {
		sort.Strings(mismatchDigest)
		res = append(res, Result{"digests", Fail, "GitHub's digest differs from " + sumsLabel(sums) + ": " + strings.Join(mismatchDigest, ", ")})
	}
	if len(skipped) > 0 {
		res = append(res, Result{"skipped", Warn, "not verified: " + strings.Join(skipped, ", ")})
	}
	return res, nil
}

func hashAsset(ctx context.Context, src Source, a gh.Asset, limit int64) (string, error) {
	rc, err := src.Open(ctx, a)
	if err != nil {
		return "", err
	}
	defer func() { _ = rc.Close() }()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(rc, limit+1))
	if err != nil {
		return "", err
	}
	if n > limit {
		return "", fmt.Errorf("%s is larger than the %d MiB limit, GitHub reported %d bytes", a.Name, limit>>20, a.Size)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

var archAliases = map[string][]string{
	"amd64": {"amd64", "x86_64", "x64"},
	"arm64": {"arm64", "aarch64"},
	"386":   {"386", "i386", "i686"},
}

var osAliases = map[string][]string{
	"darwin":  {"darwin", "macos", "osx"},
	"windows": {"windows", ".exe"},
	"linux":   {"linux"},
}

func platforms(rel gh.Release, want []string) []Result {
	var missing []string
	for _, p := range want {
		osName, arch, _ := strings.Cut(p, "/")
		found := false
		for _, a := range rel.Assets {
			n := strings.ToLower(a.Name)
			if containsAny(n, aliases(osAliases, osName)) && containsAny(n, aliases(archAliases, arch)) {
				found = true
				break
			}
		}
		if !found {
			missing = append(missing, p)
		}
	}
	switch {
	case len(want) == 0:
		return nil
	case len(missing) > 0:
		return []Result{{"platforms", Warn, "no asset found for: " + strings.Join(missing, ", ")}}
	default:
		return []Result{{"platforms", Pass, "assets for " + strings.Join(want, ", ")}}
	}
}

func aliases(m map[string][]string, k string) []string {
	if v, ok := m[strings.ToLower(k)]; ok {
		return v
	}
	return []string{strings.ToLower(k)}
}

func containsAny(s string, subs []string) bool {
	for _, sub := range subs {
		if sub != "" && strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

// changelog looks for a heading that mentions the version in CHANGELOG.md
// at the tagged commit.
func changelog(ctx context.Context, src Source, repo, tag string) []Result {
	data, found, err := src.File(ctx, repo, tag, "CHANGELOG.md")
	if err != nil {
		return []Result{{"changelog", Warn, "could not read CHANGELOG.md: " + err.Error()}}
	}
	if !found {
		return []Result{{"changelog", Warn, "no CHANGELOG.md at " + tag}}
	}
	version := strings.TrimPrefix(tag, "v")
	re := regexp.MustCompile(`(?m)^#{1,4}\s*\[?v?` + regexp.QuoteMeta(version) + `\]?(\s|$)`)
	if re.Match(data) {
		return []Result{{"changelog", Pass, "CHANGELOG.md has an entry for " + version}}
	}
	return []Result{{"changelog", Warn, "CHANGELOG.md has no heading for " + version}}
}

// Failed reports whether any check failed.
func Failed(res []Result) bool {
	for _, r := range res {
		if r.Status == Fail {
			return true
		}
	}
	return false
}

func sumsLabel(sums []gh.Asset) string {
	names := make([]string, len(sums))
	for i, a := range sums {
		names[i] = a.Name
	}
	return strings.Join(names, ", ")
}
