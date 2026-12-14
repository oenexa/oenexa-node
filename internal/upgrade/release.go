package upgrade

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"time"
)

// ErrNoRelease indicates the release server has no published release yet (HTTP 404).
var ErrNoRelease = errors.New("no published releases found")

const (
	// DefaultReleaseURL is the GitHub Releases API endpoint.
	// Override via Config.ReleaseURL.
	DefaultReleaseURL = "https://api.github.com/repos/oenexa/oenexa-node/releases/latest"

	httpTimeout = 30 * time.Second
)

// Release describes a published node binary.
type Release struct {
	Version      Version
	TagName      string
	DownloadURL  string // binary download URL
	Checksum     string // expected SHA-3-256 hex of the binary
	SignatureURL string // optional detached ML-DSA-65 signature URL (<asset>.sig)
	ReleaseURL   string // HTML release page
}

type githubAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

// githubRelease mirrors the GitHub Releases API JSON schema.
type githubRelease struct {
	TagName string        `json:"tag_name"`
	HTMLURL string        `json:"html_url"`
	Assets  []githubAsset `json:"assets"`
	Body    string        `json:"body"` // release notes; contains checksum lines
}

// FetchLatestRelease queries the GitHub Releases API and returns the latest release.
// It picks the asset matching the current OS/arch (e.g. "node-linux-amd64",
// "node-windows-amd64.exe").  A companion "<name>.sha3sum" asset supplies the
// expected SHA-3-256 checksum.
func FetchLatestRelease(ctx context.Context, apiURL string) (*Release, error) {
	if apiURL == "" {
		apiURL = DefaultReleaseURL
	}
	if err := validateUpgradeURL(apiURL); err != nil {
		return nil, fmt.Errorf("unsafe release URL: %w", err)
	}

	client := newSecureHTTPClient(httpTimeout)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "OENEXA-node/"+Current().String())

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch release: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("%w (HTTP 404)", ErrNoRelease)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub API returned %d", resp.StatusCode)
	}

	var gr githubRelease
	if err := json.NewDecoder(resp.Body).Decode(&gr); err != nil {
		return nil, fmt.Errorf("decode release JSON: %w", err)
	}

	ver, err := ParseVersion(gr.TagName)
	if err != nil {
		return nil, fmt.Errorf("parse release tag %q: %w", gr.TagName, err)
	}

	matchedName, downloadURL, checksumURL, sigURL := selectReleaseAssets(gr.Assets)
	if downloadURL == "" {
		return nil, fmt.Errorf("no asset %q found in release %s", binaryAssetName(), gr.TagName)
	}

	var checksum string
	if checksumURL != "" {
		// Fetch the checksum asset inline (it's tiny). A failed fetch must not
		// silently produce a release with no checksum: Download would then
		// fail later and the manager could never apply the upgrade.
		cs, err := fetchText(ctx, client, checksumURL)
		if err != nil {
			return nil, fmt.Errorf("fetch checksum asset (%s.sha3sum): %w", matchedName, err)
		}
		checksum = normalizeChecksum(cs)
	}

	return &Release{
		Version:      ver,
		TagName:      gr.TagName,
		DownloadURL:  downloadURL,
		Checksum:     checksum,
		SignatureURL: sigURL,
		ReleaseURL:   gr.HTMLURL,
	}, nil
}

func selectReleaseAssets(assets []githubAsset) (matchedName, downloadURL, checksumURL, sigURL string) {
	primary := binaryAssetName()
	candidates := []string{primary, "oenexa-" + primary}
	byName := make(map[string]string, len(assets))
	for _, a := range assets {
		if a.Name != "" && a.BrowserDownloadURL != "" {
			byName[a.Name] = a.BrowserDownloadURL
		}
	}
	for _, name := range candidates {
		if url, ok := byName[name]; ok {
			return name, url, byName[name+".sha3sum"], byName[name+".sig"]
		}
	}
	return "", "", "", ""
}

// binaryAssetName returns the expected asset filename for this OS/arch.
// e.g. "node-linux-amd64", "node-windows-amd64.exe", "node-darwin-arm64"
func binaryAssetName() string {
	name := fmt.Sprintf("node-%s-%s", runtime.GOOS, runtime.GOARCH)
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return name
}

// fetchText GETs a URL and returns the body as a string.
func fetchText(ctx context.Context, client *http.Client, url string) (string, error) {
	if err := validateUpgradeURL(url); err != nil {
		return "", fmt.Errorf("unsafe checksum URL: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("checksum endpoint returned HTTP %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 256))
	if err != nil {
		return "", err
	}
	return string(b), nil
}
