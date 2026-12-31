package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestCompareSemVer(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"1.2.0", "1.2.0", 0},
		{"v1.2.0", "1.2.0", 0},
		{"1.3.0", "1.2.0", 1},
		{"1.2.1", "1.2.0", 1},
		{"2.0.0", "1.9.9", 1},
		{"1.1.0", "1.2.0", -1},
		{"1.2.0", "1.2.0-beta.1", 1},
		{"1.2.0-beta.1", "1.2.0", -1},
	}
	for _, tc := range cases {
		if got := CompareSemVer(tc.a, tc.b); got != tc.want {
			t.Errorf("CompareSemVer(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestAssetName(t *testing.T) {
	if got := AssetName("windows", "amd64"); got != "abacura-windows-amd64.exe" {
		t.Fatalf("windows/amd64 = %q", got)
	}
	if got := AssetName("linux", "amd64"); got != "abacura-linux-amd64" {
		t.Fatalf("linux/amd64 = %q", got)
	}
	if got := AssetName("darwin", "arm64"); got != "abacura-darwin-arm64" {
		t.Fatalf("darwin/arm64 = %q", got)
	}
	if got := AssetName("plan9", "386"); got != "" {
		t.Fatalf("plan9/386 = %q, want empty", got)
	}
}

func TestCheckAndApplyEndToEnd(t *testing.T) {
	payload := []byte("new-abacura-v1.3.0-binary-payload")
	sumBytes := sha256.Sum256(payload)
	sumHex := hex.EncodeToString(sumBytes[:])

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/perlsaiyan/abacura/releases/latest":
			_ = json.NewEncoder(w).Encode(ghRelease{
				TagName: "v1.3.0",
				HTMLURL: "https://github.com/perlsaiyan/abacura/releases/tag/v1.3.0",
				Assets: []ghAsset{
					{Name: "abacura-windows-amd64.exe", BrowserDownloadURL: srv.URL + "/dl/win", Size: int64(len(payload))},
					{Name: "abacura-linux-amd64", BrowserDownloadURL: srv.URL + "/dl/lin", Size: int64(len(payload))},
					{Name: "SHA256SUMS.txt", BrowserDownloadURL: srv.URL + "/dl/sums"},
				},
			})
		case "/dl/win", "/dl/lin":
			_, _ = w.Write(payload)
		case "/dl/sums":
			_, _ = w.Write([]byte(sumHex + "  abacura-windows-amd64.exe\n" + sumHex + "  abacura-linux-amd64\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// 1. Test Windows .old swap path
	winClient := &Client{
		Owner:      "perlsaiyan",
		Repo:       "abacura",
		APIBaseURL: srv.URL,
		HTTPClient: srv.Client(),
		GOOS:       "windows",
		GOARCH:     "amd64",
	}
	info, err := winClient.Check(context.Background(), "1.2.0")
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if !info.Available || info.LatestVersion != "1.3.0" || info.AssetName != "abacura-windows-amd64.exe" {
		t.Fatalf("unexpected ReleaseInfo: %+v", info)
	}

	tmpDir := t.TempDir()
	exePath := filepath.Join(tmpDir, "abacura.exe")
	if err := os.WriteFile(exePath, []byte("old-v1.2.0"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := winClient.ApplyToPath(context.Background(), info, exePath, nil); err != nil {
		t.Fatalf("ApplyToPath (windows): %v", err)
	}
	got, err := os.ReadFile(exePath)
	if err != nil || string(got) != string(payload) {
		t.Fatalf("new exe content = %q (err=%v), want %q", string(got), err, string(payload))
	}
	oldBackup, err := os.ReadFile(exePath + ".old")
	if err != nil || string(oldBackup) != "old-v1.2.0" {
		t.Fatalf("expected .old backup with old binary, got %q (err=%v)", string(oldBackup), err)
	}

	// 2. Test Linux atomic replacement path
	linClient := &Client{
		Owner:      "perlsaiyan",
		Repo:       "abacura",
		APIBaseURL: srv.URL,
		HTTPClient: srv.Client(),
		GOOS:       "linux",
		GOARCH:     "amd64",
	}
	linInfo, err := linClient.Check(context.Background(), "1.2.0")
	if err != nil || !linInfo.Available {
		t.Fatalf("linux Check: %+v, err=%v", linInfo, err)
	}
	linExe := filepath.Join(tmpDir, "abacura")
	if err := os.WriteFile(linExe, []byte("old-linux"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := linClient.ApplyToPath(context.Background(), linInfo, linExe, nil); err != nil {
		t.Fatalf("ApplyToPath (linux): %v", err)
	}
	gotLin, _ := os.ReadFile(linExe)
	if string(gotLin) != string(payload) {
		t.Fatalf("linux exe content = %q, want %q", string(gotLin), string(payload))
	}
}

func TestApplyRejectsBadChecksum(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dl/bin":
			_, _ = w.Write([]byte("tampered-binary"))
		case "/dl/sums":
			_, _ = w.Write([]byte("0000000000000000000000000000000000000000000000000000000000000000  abacura-linux-amd64\n"))
		}
	}))
	defer srv.Close()

	c := &Client{APIBaseURL: srv.URL, HTTPClient: srv.Client(), GOOS: "linux", GOARCH: "amd64"}
	tmpDir := t.TempDir()
	exe := filepath.Join(tmpDir, "abacura")
	_ = os.WriteFile(exe, []byte("original-safe"), 0o755)

	info := &ReleaseInfo{
		CurrentVersion: "1.2.0",
		LatestVersion:  "1.3.0",
		TagName:        "v1.3.0",
		AssetName:      "abacura-linux-amd64",
		AssetURL:       srv.URL + "/dl/bin",
		ChecksumsURL:   srv.URL + "/dl/sums",
		Available:      true,
	}
	if err := c.ApplyToPath(context.Background(), info, exe, nil); err == nil {
		t.Fatal("expected SHA-256 mismatch error, got nil")
	}
	got, _ := os.ReadFile(exe)
	if string(got) != "original-safe" {
		t.Fatalf("original executable was modified on checksum failure: %q", string(got))
	}
}
