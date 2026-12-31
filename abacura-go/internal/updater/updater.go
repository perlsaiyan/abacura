package updater

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultOwner      = "perlsaiyan"
	DefaultRepo       = "abacura"
	DefaultAPIBaseURL = "https://api.github.com"
)

// ReleaseInfo describes the latest GitHub release relative to the running binary.
type ReleaseInfo struct {
	CurrentVersion string
	LatestVersion  string
	TagName        string
	HTMLURL        string
	AssetName      string
	AssetURL       string
	AssetSize      int64
	ChecksumsURL   string
	Available      bool
}

// Client checks GitHub Releases and performs verified self-updates.
type Client struct {
	Owner      string
	Repo       string
	APIBaseURL string
	HTTPClient *http.Client
	GOOS       string
	GOARCH     string
}

// DefaultClient returns a production updater client targeting perlsaiyan/abacura.
func DefaultClient() *Client {
	return &Client{
		Owner:      DefaultOwner,
		Repo:       DefaultRepo,
		APIBaseURL: DefaultAPIBaseURL,
		HTTPClient: &http.Client{Timeout: 8 * time.Second},
		GOOS:       runtime.GOOS,
		GOARCH:     runtime.GOARCH,
	}
}

func (c *Client) httpClient(timeout time.Duration) *http.Client {
	if c.HTTPClient != nil {
		return c.HTTPClient
	}
	return &http.Client{Timeout: timeout}
}

func (c *Client) goos() string {
	if c.GOOS != "" {
		return c.GOOS
	}
	return runtime.GOOS
}

func (c *Client) goarch() string {
	if c.GOARCH != "" {
		return c.GOARCH
	}
	return runtime.GOARCH
}

// AssetName returns the expected release binary filename for a GOOS/GOARCH pair.
func AssetName(goos, goarch string) string {
	switch goos + "/" + goarch {
	case "windows/amd64":
		return "abacura-windows-amd64.exe"
	case "linux/amd64":
		return "abacura-linux-amd64"
	case "darwin/arm64":
		return "abacura-darwin-arm64"
	case "darwin/amd64":
		return "abacura-darwin-amd64"
	default:
		return ""
	}
}

// CompareSemVer compares two semantic version strings (optional leading "v").
// Returns 1 if a > b, -1 if a < b, 0 if equal.
func CompareSemVer(a, b string) int {
	pa, prea := parseSemVer(a)
	pb, preb := parseSemVer(b)
	for i := 0; i < 3; i++ {
		if pa[i] > pb[i] {
			return 1
		}
		if pa[i] < pb[i] {
			return -1
		}
	}
	// Release > prerelease when major.minor.patch match.
	if prea == "" && preb != "" {
		return 1
	}
	if prea != "" && preb == "" {
		return -1
	}
	if prea > preb {
		return 1
	}
	if prea < preb {
		return -1
	}
	return 0
}

func parseSemVer(v string) ([3]int, string) {
	v = strings.TrimSpace(v)
	v = strings.TrimPrefix(v, "v")
	v = strings.TrimPrefix(v, "V")
	if idx := strings.IndexByte(v, '+'); idx >= 0 {
		v = v[:idx]
	}
	var pre string
	if idx := strings.IndexByte(v, '-'); idx >= 0 {
		pre = v[idx+1:]
		v = v[:idx]
	}
	parts := strings.Split(v, ".")
	var nums [3]int
	for i := 0; i < 3 && i < len(parts); i++ {
		n, _ := strconv.Atoi(parts[i])
		nums[i] = n
	}
	return nums, pre
}

type ghRelease struct {
	TagName    string    `json:"tag_name"`
	HTMLURL    string    `json:"html_url"`
	Draft      bool      `json:"draft"`
	Prerelease bool      `json:"prerelease"`
	Assets     []ghAsset `json:"assets"`
}

type ghAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
	Size               int64  `json:"size"`
}

// Check queries GitHub Releases for the latest release and compares it against currentVersion.
func (c *Client) Check(ctx context.Context, currentVersion string) (*ReleaseInfo, error) {
	owner := c.Owner
	if owner == "" {
		owner = DefaultOwner
	}
	repo := c.Repo
	if repo == "" {
		repo = DefaultRepo
	}
	base := strings.TrimRight(c.APIBaseURL, "/")
	if base == "" {
		base = DefaultAPIBaseURL
	}

	url := fmt.Sprintf("%s/repos/%s/%s/releases/latest", base, owner, repo)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "Abacura/"+strings.TrimPrefix(currentVersion, "v"))

	resp, err := c.httpClient(8 * time.Second).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("github releases API returned HTTP %d", resp.StatusCode)
	}

	var rel ghRelease
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&rel); err != nil {
		return nil, fmt.Errorf("decode release metadata: %w", err)
	}
	if rel.TagName == "" {
		return nil, errors.New("release metadata missing tag_name")
	}

	latest := strings.TrimPrefix(strings.TrimSpace(rel.TagName), "v")
	cur := strings.TrimPrefix(strings.TrimSpace(currentVersion), "v")
	wantAsset := AssetName(c.goos(), c.goarch())

	info := &ReleaseInfo{
		CurrentVersion: cur,
		LatestVersion:  latest,
		TagName:        rel.TagName,
		HTMLURL:        rel.HTMLURL,
		AssetName:      wantAsset,
		Available:      !rel.Draft && !rel.Prerelease && CompareSemVer(latest, cur) > 0,
	}
	for _, a := range rel.Assets {
		if wantAsset != "" && a.Name == wantAsset {
			info.AssetURL = a.BrowserDownloadURL
			info.AssetSize = a.Size
		} else if a.Name == "SHA256SUMS.txt" {
			info.ChecksumsURL = a.BrowserDownloadURL
		}
	}
	return info, nil
}

// ParseChecksums parses a sha256sum file ("<hex>  <filename>") into filename -> lowercase hex.
func ParseChecksums(r io.Reader) map[string]string {
	out := make(map[string]string)
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		sum := strings.ToLower(fields[0])
		name := strings.TrimPrefix(fields[1], "*")
		if len(sum) == 64 {
			out[name] = sum
		}
	}
	return out
}

// Apply downloads the release binary in info, verifies its SHA-256 checksum against
// SHA256SUMS.txt (when present), and atomically replaces the running executable
// (using Windows's rename-running-exe .old swap on Windows).
func (c *Client) Apply(ctx context.Context, info *ReleaseInfo, progress func(msg string)) (string, error) {
	exePath, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("locate current executable: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(exePath); err == nil {
		exePath = resolved
	}
	if err := c.ApplyToPath(ctx, info, exePath, progress); err != nil {
		return "", err
	}
	return exePath, nil
}

// ApplyToPath downloads, verifies, and installs the release binary to exePath.
func (c *Client) ApplyToPath(ctx context.Context, info *ReleaseInfo, exePath string, progress func(msg string)) error {
	if info == nil {
		return errors.New("missing release info")
	}
	if info.AssetURL == "" {
		return fmt.Errorf("no prebuilt binary asset for %s/%s in release %s (download manually at %s)",
			c.goos(), c.goarch(), info.TagName, info.HTMLURL)
	}

	dlClient := &http.Client{Timeout: 5 * time.Minute}
	if c.HTTPClient != nil && c.HTTPClient.Transport != nil {
		dlClient.Transport = c.HTTPClient.Transport
	}

	// 1. Fetch expected SHA-256 checksum if SHA256SUMS.txt is published with the release.
	var expectedSum string
	if info.ChecksumsURL != "" {
		if progress != nil {
			progress("Fetching SHA256SUMS.txt...")
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, info.ChecksumsURL, nil)
		if err != nil {
			return err
		}
		req.Header.Set("User-Agent", "Abacura/"+info.CurrentVersion)
		resp, err := dlClient.Do(req)
		if err != nil {
			return fmt.Errorf("download checksums: %w", err)
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("download checksums: HTTP %d", resp.StatusCode)
		}
		if readErr != nil {
			return fmt.Errorf("read checksums: %w", readErr)
		}
		sums := ParseChecksums(strings.NewReader(string(body)))
		expectedSum = sums[info.AssetName]
		if expectedSum == "" {
			return fmt.Errorf("SHA256SUMS.txt does not contain an entry for %s", info.AssetName)
		}
	}

	// 2. Download binary to a temp file in the SAME directory as exePath for atomic rename.
	dir := filepath.Dir(exePath)
	tmpFile, err := os.CreateTemp(dir, ".abacura-update-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp file in %s: %w", dir, err)
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	if progress != nil {
		progress(fmt.Sprintf("Downloading %s (%s)...", info.AssetName, info.TagName))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, info.AssetURL, nil)
	if err != nil {
		_ = tmpFile.Close()
		return err
	}
	req.Header.Set("User-Agent", "Abacura/"+info.CurrentVersion)
	resp, err := dlClient.Do(req)
	if err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("download %s: %w", info.AssetName, err)
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		_ = tmpFile.Close()
		return fmt.Errorf("download %s: HTTP %d", info.AssetName, resp.StatusCode)
	}

	hasher := sha256.New()
	written, copyErr := io.Copy(io.MultiWriter(tmpFile, hasher), resp.Body)
	resp.Body.Close()
	closeErr := tmpFile.Close()
	if copyErr != nil {
		return fmt.Errorf("write downloaded binary: %w", copyErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close downloaded binary: %w", closeErr)
	}
	if written == 0 {
		return errors.New("downloaded binary is empty")
	}

	// 3. Verify SHA-256 digest before touching the installed binary.
	actualSum := hex.EncodeToString(hasher.Sum(nil))
	if expectedSum != "" && actualSum != expectedSum {
		return fmt.Errorf("SHA-256 mismatch for %s: expected %s, got %s", info.AssetName, expectedSum, actualSum)
	}
	if progress != nil && expectedSum != "" {
		progress("Verified SHA-256 checksum cleanly.")
	}

	// 4. Replace binary safely (atomic rename on Unix; .old swap with rollback on Windows).
	if err := replaceBinary(tmpPath, exePath, c.goos()); err != nil {
		return err
	}
	cleanupTmp = false
	return nil
}

func replaceBinary(tmpPath, exePath, goos string) error {
	if goos == "windows" {
		oldPath := exePath + ".old"
		_ = os.Remove(oldPath)
		if _, err := os.Stat(exePath); err == nil {
			if err := os.Rename(exePath, oldPath); err != nil {
				return fmt.Errorf("move running executable aside (%s -> %s): %w", exePath, oldPath, err)
			}
		}
		if err := os.Rename(tmpPath, exePath); err != nil {
			// Roll back so user is never left without an executable.
			_ = os.Rename(oldPath, exePath)
			return fmt.Errorf("install new executable: %w", err)
		}
		return nil
	}

	if err := os.Chmod(tmpPath, 0o755); err != nil {
		return fmt.Errorf("chmod new executable: %w", err)
	}
	if err := os.Rename(tmpPath, exePath); err != nil {
		return fmt.Errorf("replace executable: %w", err)
	}
	return nil
}

// CleanupOldBinary removes any leftover `<exe>.old` left behind by a prior Windows self-update.
func CleanupOldBinary() {
	exePath, err := os.Executable()
	if err != nil {
		return
	}
	if resolved, err := filepath.EvalSymlinks(exePath); err == nil {
		exePath = resolved
	}
	_ = os.Remove(exePath + ".old")
}

// UpdateCheckDisabled reports whether background startup checks are disabled via environment variable.
func UpdateCheckDisabled() bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv("ABACURA_NO_UPDATE_CHECK")))
	return v == "1" || v == "true" || v == "yes"
}
