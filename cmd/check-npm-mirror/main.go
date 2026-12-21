// Command check-npm-mirror verifies one published release without installing it.
// Run from the release commit so the expected platform set is the one cmd/dist built.
package main

import (
	"context"
	"crypto/sha1"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/meshy-dev/meshy-cli/internal/proxy"
)

const (
	npm    = "https://registry.npmjs.org"
	mirror = "https://registry.npmmirror.com"
)

type manifest struct {
	Name                 string            `json:"name"`
	Version              string            `json:"version"`
	OptionalDependencies map[string]string `json:"optionalDependencies"`
	Dist                 struct {
		Integrity string `json:"integrity"`
		Shasum    string `json:"shasum"`
		Tarball   string `json:"tarball"`
	} `json:"dist"`
}

func main() {
	version := flag.String("version", "", "exact npm release version")
	flag.Parse()
	if err := run(*version); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(version string) error {
	raw, err := os.ReadFile("package.json")
	if err != nil {
		return err
	}
	var m manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return err
	}
	if m.Version != version {
		return errors.New("pass the exact -version from this release's package.json")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	return check(ctx, newClient(), m, []time.Duration{
		5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second,
		time.Minute, time.Minute, time.Minute, time.Minute,
	})
}

func newClient() *http.Client {
	// No npm config, ambient proxy credentials, cookies or automatic redirects.
	return &http.Client{
		Transport:     proxy.Transport(func(string) string { return "" }),
		Timeout:       45 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

var (
	versionPattern  = regexp.MustCompile(`^\d+\.\d+\.\d+(-[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$`)
	platformPattern = regexp.MustCompile(`^@meshy-ai/cli-[a-z0-9-]+$`)
)

func check(ctx context.Context, c *http.Client, m manifest, delays []time.Duration) error {
	if m.Name != "meshy-cli" || !versionPattern.MatchString(m.Version) || len(m.OptionalDependencies) == 0 {
		return errors.New("invalid release manifest")
	}
	// cmd/dist checks these pins against every build target before packaging.
	pending := []string{m.Name, "@meshy-ai/cli"}
	for _, name := range slices.Sorted(maps.Keys(m.OptionalDependencies)) {
		if !platformPattern.MatchString(name) || m.OptionalDependencies[name] != m.Version {
			return errors.New("invalid release platform pin")
		}
		pending = append(pending, name)
	}
	// Serial downloads. Retry only packages still missing or inconsistent.
	for round := 0; ; round++ {
		var retry []string
		var failures []error
		for _, name := range pending {
			if err := verify(ctx, c, m, name); err != nil {
				retry = append(retry, name)
				failures = append(failures, fmt.Errorf("%s@%s: %w", name, m.Version, err))
			} else {
				fmt.Printf("Verified %s@%s on npm and npmmirror\n", name, m.Version)
			}
		}
		if len(retry) == 0 || round == len(delays) {
			return errors.Join(failures...)
		}
		fmt.Fprintf(os.Stderr, "%v\nRetrying in %s\n", errors.Join(failures...), delays[round])
		select {
		case <-ctx.Done():
			return errors.Join(append(failures, ctx.Err())...)
		case <-time.After(delays[round]):
		}
		pending = retry
	}
}

func verify(ctx context.Context, c *http.Client, m manifest, name string) error {
	source, stamp, err := metadata(ctx, c, npm, name, m)
	if err != nil {
		return fmt.Errorf("npm: %w", err)
	}
	target, other, err := metadata(ctx, c, mirror, name, m)
	if err != nil {
		return fmt.Errorf("npmmirror: %w", err)
	}
	if stamp != other {
		return fmt.Errorf("publication time mismatch (npm %s, npmmirror %s)", stamp, other)
	}
	if source.Dist.Integrity == "" || source.Dist.Integrity != target.Dist.Integrity ||
		source.Dist.Shasum == "" || source.Dist.Shasum != target.Dist.Shasum {
		return errors.New("missing or different dist.integrity or dist.shasum")
	}
	if err := archive(ctx, c, npm, source); err != nil {
		return fmt.Errorf("npm tarball: %w", err)
	}
	if err := archive(ctx, c, mirror, target); err != nil {
		return fmt.Errorf("npmmirror tarball: %w", err)
	}
	return nil
}

// Full registry documents include time[version], which pnpm can require even
// for a platform it will skip. Neither latest nor next identifies a rerun.
func metadata(ctx context.Context, c *http.Client, origin, name string, m manifest) (manifest, string, error) {
	body, err := get(ctx, c, origin+"/"+strings.Replace(name, "/", "%2f", 1), "")
	if err != nil {
		return manifest{}, "", err
	}
	defer body.Close()
	var doc struct {
		Versions map[string]manifest `json:"versions"`
		Time     map[string]string   `json:"time"`
	}
	const limit = 8 << 20
	raw, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil || len(raw) > limit || json.Unmarshal(raw, &doc) != nil {
		return manifest{}, "", errors.New("cannot read full registry metadata")
	}
	entry := doc.Versions[m.Version]
	if entry.Name != name || entry.Version != m.Version {
		return manifest{}, "", errors.New("missing or incorrect version")
	}
	stamp := doc.Time[m.Version]
	if _, err := time.Parse(time.RFC3339Nano, stamp); err != nil {
		return manifest{}, "", errors.New("missing or invalid publication time")
	}
	if (name == m.Name || name == "@meshy-ai/cli") && !maps.Equal(entry.OptionalDependencies, m.OptionalDependencies) {
		return manifest{}, "", errors.New("optionalDependencies differ from the release manifest")
	}
	return entry, stamp, nil
}

func archive(ctx context.Context, c *http.Client, origin string, m manifest) error {
	file := path.Base(m.Name) + "-" + m.Version + ".tgz"
	url := origin + "/" + m.Name + "/-/" + file
	if m.Dist.Tarball != url {
		return errors.New("unexpected dist.tarball URL")
	}
	var cdn string
	if origin == mirror {
		cdn = "https://cdn.npmmirror.com/packages/" + strings.Replace(m.Name, "@", "%40", 1) + "/" + m.Version + "/" + file
	}
	body, err := get(ctx, c, url, cdn)
	if err != nil {
		return err
	}
	defer body.Close()
	const limit = 128 << 20
	strong, legacy := sha512.New(), sha1.New()
	n, err := io.Copy(io.MultiWriter(strong, legacy), io.LimitReader(body, limit+1))
	if err != nil || n > limit {
		return errors.New("cannot read tarball or size limit exceeded")
	}
	if "sha512-"+base64.StdEncoding.EncodeToString(strong.Sum(nil)) != m.Dist.Integrity || hex.EncodeToString(legacy.Sum(nil)) != m.Dist.Shasum {
		return errors.New("tarball hash mismatch")
	}
	return nil
}

// Request only constructed URLs. The mirror may redirect once to the exact
// CDN path for this package. Do not log remote response bodies or locations.
func get(ctx context.Context, c *http.Client, url, cdn string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	res, err := c.Do(req)
	if err != nil {
		return nil, errors.New("request failed or timed out")
	}
	if res.StatusCode == http.StatusOK {
		return res.Body, nil
	}
	res.Body.Close()
	if res.StatusCode >= 300 && res.StatusCode < 400 {
		if cdn == "" || res.Header.Get("Location") != cdn {
			return nil, errors.New("unexpected redirect")
		}
		return get(ctx, c, cdn, "")
	}
	return nil, fmt.Errorf("HTTP %d", res.StatusCode)
}
