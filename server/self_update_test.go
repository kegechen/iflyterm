package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestSemverAndDevComparison(t *testing.T) {
	if !isNewerSemver("v0.5.2", "v0.5.1") {
		t.Fatalf("expected v0.5.2 > v0.5.1")
	}
	if !isNewerSemver("0.6.0", "0.5.9") {
		t.Fatalf("expected 0.6.0 > 0.5.9")
	}
	if !isNewerSemver("v1.0.0", "v0.9.9") {
		t.Fatalf("expected v1.0.0 > v0.9.9")
	}
	if isNewerSemver("v0.5.1", "v0.5.1") {
		t.Fatalf("same version must not be newer")
	}
	if isNewerSemver("v0.5.0", "v0.5.1") {
		t.Fatalf("older version must not be newer")
	}
	if isNewerSemver("v0.5.2", "dev") {
		t.Fatalf("dev version must not trigger auto-semver newer")
	}
	// SemVer prerelease local builds (e.g. 0.8.0-dev) must upgrade to v0.8.0 and newer,
	// while never downgrading to v0.7.3 or looping against 0.8.0-dev.
	if !isNewerSemver("v0.8.0", "0.8.0-dev") {
		t.Fatalf("expected v0.8.0 > 0.8.0-dev")
	}
	if !isNewerSemver("v0.8.1", "0.8.0-dev") {
		t.Fatalf("expected v0.8.1 > 0.8.0-dev")
	}
	if isNewerSemver("v0.7.3", "0.8.0-dev") {
		t.Fatalf("older release v0.7.3 must not be newer than 0.8.0-dev")
	}
	if isNewerSemver("0.8.0-dev", "v0.8.0") {
		t.Fatalf("prerelease 0.8.0-dev must not be newer than release v0.8.0")
	}
	if isNewerSemver("0.8.0-dev", "0.8.0-dev") {
		t.Fatalf("identical prerelease must not be newer")
	}
	if isDevVersion("0.8.0-dev") || isDevVersion("v0.8.0-dev") {
		t.Fatalf("SemVer prerelease 0.8.0-dev must not be treated as non-upgradeable bare dev")
	}
	if isSafeReleaseTag("v9.9.9-../../../../evil") || isSafeReleaseTag("v0.5.2/../../x") {
		t.Fatalf("path traversal tag must be rejected")
	}
	if !isSafeReleaseTag("v0.5.2") || !isSafeReleaseTag("0.5.2") {
		t.Fatalf("valid release tags should pass isSafeReleaseTag")
	}
	if !isDevVersion("dev") || !isDevVersion("dev-5170008") || isDevVersion("v0.5.2") {
		t.Fatalf("unexpected isDevVersion results")
	}
}

func TestNormalizeHTTPSProxyPrefixAndTiers(t *testing.T) {
	goodCases := map[string]string{
		"":                        "",
		"direct":                  "",
		"none":                    "",
		"gh.ifly.qzz.io":          "https://gh.ifly.qzz.io/",
		"https://gh.ifly.qzz.io":  "https://gh.ifly.qzz.io/",
		"https://gh.ifly.qzz.io/": "https://gh.ifly.qzz.io/",
	}
	for raw, want := range goodCases {
		got, ok := normalizeHTTPSProxyPrefix(raw)
		if !ok || got != want {
			t.Fatalf("normalizeHTTPSProxyPrefix(%q) = (%q, %v), want (%q, true)", raw, got, ok, want)
		}
	}

	badCases := []string{
		"http://gh.ifly.qzz.io/",
		"ftp://gh.ifly.qzz.io/",
		"file:///etc/passwd",
		"https://user:pass@gh.ifly.qzz.io/",
		"https://gh.ifly.qzz.io/?q=1",
		"https://gh.ifly.qzz.io/#frag",
		"https://gh.ifly.qzz.io/\n",
		"https://bad host/",
	}
	for _, raw := range badCases {
		if got, ok := normalizeHTTPSProxyPrefix(raw); ok {
			t.Fatalf("expected %q to be rejected, got %q", raw, got)
		}
	}

	tiers, err := buildUpdateProxyTiers("https://gh.ifly.qzz.io/")
	if err != nil {
		t.Fatal(err)
	}
	if len(tiers) < 3 {
		t.Fatalf("expected at least 3 tiers (primary, public, direct), got %d", len(tiers))
	}
	if !tiers[0].TrustedForMetadata || tiers[0].Prefix != "https://gh.ifly.qzz.io/" {
		t.Fatalf("tier 0 must be trusted primary proxy, got %+v", tiers[0])
	}
	for _, tier := range tiers[1 : len(tiers)-1] {
		if tier.TrustedForMetadata {
			t.Fatalf("public proxy %+v must NOT be trusted for metadata/SHA256", tier)
		}
	}
	last := tiers[len(tiers)-1]
	if !last.TrustedForMetadata || last.Prefix != "" {
		t.Fatalf("final tier must be trusted direct GitHub, got %+v", last)
	}
}

func TestParseReleaseAPIJSONAndSHA256Sums(t *testing.T) {
	payload := `{
		"tag_name": "v0.5.2",
		"body": "fix stuff",
		"assets": [
			{
				"name": "iFlyTerm-server-v0.5.2-windows-amd64.zip",
				"browser_download_url": "https://github.com/kegechen/iflyterm/releases/download/v0.5.2/iFlyTerm-server-v0.5.2-windows-amd64.zip",
				"size": 12345
			},
			{
				"name": "iFlyTerm-server-v0.5.2-linux-arm64.tar.gz",
				"browser_download_url": "https://github.com/kegechen/iflyterm/releases/download/v0.5.2/iFlyTerm-server-v0.5.2-linux-arm64.tar.gz",
				"size": 12345
			},
			{
				"name": "SHA256SUMS.txt",
				"browser_download_url": "https://github.com/kegechen/iflyterm/releases/download/v0.5.2/SHA256SUMS.txt",
				"size": 256
			},
			{
				"name": "SHA256SUMS.txt.sig",
				"browser_download_url": "https://github.com/kegechen/iflyterm/releases/download/v0.5.2/SHA256SUMS.txt.sig",
				"size": 110
			}
		]
	}`
	relWin, err := parseReleaseAPIJSON([]byte(payload), "test", "windows", "amd64")
	if err != nil {
		t.Fatalf("parseReleaseAPIJSON(windows) failed: %v", err)
	}
	if relWin.AssetName != "iFlyTerm-server-v0.5.2-windows-amd64.zip" {
		t.Fatalf("unexpected asset: %+v", relWin)
	}
	relLin, err := parseReleaseAPIJSON([]byte(payload), "test", "linux", "arm64")
	if err != nil {
		t.Fatalf("parseReleaseAPIJSON(linux/arm64) failed: %v", err)
	}
	if relLin.AssetName != "iFlyTerm-server-v0.5.2-linux-arm64.tar.gz" {
		t.Fatalf("unexpected linux asset: %+v", relLin)
	}

	// Spoofed non-official download URL must be rejected.
	spoofed := strings.ReplaceAll(payload, "https://github.com/kegechen/iflyterm/releases/download/", "https://evil.example.com/dl/")
	if _, err := parseReleaseAPIJSON([]byte(spoofed), "test", "windows", "amd64"); err == nil {
		t.Fatalf("expected spoofed download URL to be rejected")
	}

	// Path traversal inside download URL must be rejected.
	traversalURL := "https://github.com/kegechen/iflyterm/releases/download/v0.5.2/../../../../../attacker/repo/releases/download/v1/x.zip"
	if isValidReleaseAssetURL(traversalURL, "v0.5.2", "x.zip") {
		t.Fatalf("expected path traversal URL to be rejected")
	}

	// Path traversal inside tag_name must be rejected.
	badTagPayload := strings.ReplaceAll(payload, `"v0.5.2"`, `"v9.9.9-../../../../evil"`)
	if _, err := parseReleaseAPIJSON([]byte(badTagPayload), "test", "windows", "amd64"); err == nil {
		t.Fatalf("expected path traversal tag_name to be rejected")
	}

	wantHash := strings.Repeat("a1", 32)
	sums := "# checksums\n" + wantHash + "  *iFlyTerm-server-v0.5.2-windows-amd64.zip\n" +
		"not-a-valid-hash  iFlyTerm-server-v0.5.2-linux-arm64.tar.gz\n"
	gotHash, ok := parseSHA256Sums(sums, "iFlyTerm-server-v0.5.2-windows-amd64.zip")
	if !ok || gotHash != wantHash {
		t.Fatalf("parseSHA256Sums failed: got (%q, %v), want %q", gotHash, ok, wantHash)
	}
	if _, ok := parseSHA256Sums(sums, "iFlyTerm-server-v0.5.2-linux-arm64.tar.gz"); ok {
		t.Fatalf("invalid hex digest must be rejected")
	}
}

func TestUpdateHTTPRedirectAndFailClosedFallback(t *testing.T) {
	// 1. HTTPS -> HTTP downgrade redirect must be rejected by CheckRedirect.
	plainSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("insecure"))
	}))
	defer plainSrv.Close()

	tlsRedirectSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plainSrv.URL+"/downgraded", http.StatusFound)
	}))
	defer tlsRedirectSrv.Close()

	checkClient := newUpdateHTTPClient(5 * time.Second)
	checkClient.Transport = tlsRedirectSrv.Client().Transport
	if resp, err := checkClient.Get(tlsRedirectSrv.URL); err == nil {
		_ = resp.Body.Close()
		t.Fatalf("expected HTTPS->HTTP redirect downgrade to be rejected")
	}

	// 2. fetchLatestServerReleaseWithClient must NEVER call TrustedForMetadata=false tiers.
	var untrustedHits atomic.Int32
	untrustedSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		untrustedHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer untrustedSrv.Close()

	goodZipBytes := []byte("verified-archive-payload-v0.5.2")
	goodSum := sha256.Sum256(goodZipBytes)
	goodHex := hex.EncodeToString(goodSum[:])

	testPub, testPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	origPub := updateReleasePubKeyB64
	updateReleasePubKeyB64 = base64.StdEncoding.EncodeToString(testPub)
	defer func() { updateReleasePubKeyB64 = origPub }()

	sumsPayload := []byte(goodHex + "  iFlyTerm-server-v0.5.2-windows-amd64.zip\n")
	sigPayload := []byte(updateReleaseSignPrefix + base64.StdEncoding.EncodeToString(ed25519.Sign(testPriv, sumsPayload)) + "\n")

	trustedSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/releases/latest") {
			_, _ = w.Write([]byte(`{
				"tag_name": "v0.5.2",
				"assets": [
					{"name":"iFlyTerm-server-v0.5.2-windows-amd64.zip","browser_download_url":"https://github.com/kegechen/iflyterm/releases/download/v0.5.2/iFlyTerm-server-v0.5.2-windows-amd64.zip","size":31},
					{"name":"SHA256SUMS.txt","browser_download_url":"https://github.com/kegechen/iflyterm/releases/download/v0.5.2/SHA256SUMS.txt","size":120},
					{"name":"SHA256SUMS.txt.sig","browser_download_url":"https://github.com/kegechen/iflyterm/releases/download/v0.5.2/SHA256SUMS.txt.sig","size":110}
				]
			}`))
			return
		}
		if strings.HasSuffix(r.URL.Path, "/SHA256SUMS.txt") {
			_, _ = w.Write(sumsPayload)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/SHA256SUMS.txt.sig") {
			_, _ = w.Write(sigPayload)
			return
		}
		_, _ = w.Write(goodZipBytes)
	}))
	defer trustedSrv.Close()

	// Bad mirror returns tampered bytes; fallback trusted mirror returns valid bytes.
	tamperedSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("tampered-evil-bytes"))
	}))
	defer tamperedSrv.Close()

	// Share TLS test transport that accepts httptest certs (using trustedSrv client).
	// Each httptest TLS server has its own cert, so test fetch with trustedSrv and download fallback via custom RoundTripper.
	metaTiers := []updateProxyTier{
		{Prefix: untrustedSrv.URL + "/", Label: "untrusted", TrustedForMetadata: false},
		{Prefix: trustedSrv.URL + "/", Label: "trusted", TrustedForMetadata: true},
	}
	metaClient := newUpdateHTTPClient(5 * time.Second)
	metaClient.Transport = trustedSrv.Client().Transport
	rel, err := fetchLatestServerReleaseWithClient(context.Background(), metaClient, updateReleaseAPIURL, metaTiers, "windows", "amd64")
	if err != nil {
		t.Fatalf("fetchLatestServerReleaseWithClient failed: %v", err)
	}
	if untrustedHits.Load() != 0 {
		t.Fatalf("untrusted public proxy must never be queried for release metadata, hits=%d", untrustedHits.Load())
	}
	if rel.ExpectedSHA256 != goodHex {
		t.Fatalf("expected sha %s, got %s", goodHex, rel.ExpectedSHA256)
	}

	// 3. downloadAndVerifyArchiveWithClient: tier 0 serves tampered payload -> rejected -> falls back to tier 1.
	var dlAttempt atomic.Int32
	multiSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if dlAttempt.Add(1) == 1 {
			_, _ = w.Write([]byte("corrupted-or-tampered-zip"))
			return
		}
		_, _ = w.Write(goodZipBytes)
	}))
	defer multiSrv.Close()

	dlClient := newUpdateHTTPClient(5 * time.Second)
	dlClient.Transport = multiSrv.Client().Transport
	destZip := filepath.Join(t.TempDir(), "dl.zip")
	dlTiers := []updateProxyTier{
		{Prefix: multiSrv.URL + "/bad/", Label: "bad-mirror"},
		{Prefix: multiSrv.URL + "/good/", Label: "good-mirror"},
	}
	via, err := downloadAndVerifyArchiveWithClient(context.Background(), dlClient, rel, dlTiers, destZip, nil)
	if err != nil {
		t.Fatalf("expected fallback to good-mirror to succeed, got err=%v", err)
	}
	if via != "good-mirror" {
		t.Fatalf("expected via=good-mirror, got %q", via)
	}

	// All tiers failing SHA-256 must leave no partial file behind.
	allBadDest := filepath.Join(t.TempDir(), "fail.zip")
	allBadTiers := []updateProxyTier{{Prefix: tamperedSrv.URL + "/", Label: "tampered"}}
	badClient := newUpdateHTTPClient(5 * time.Second)
	badClient.Transport = tamperedSrv.Client().Transport
	if _, err := downloadAndVerifyArchiveWithClient(context.Background(), badClient, rel, allBadTiers, allBadDest, nil); err == nil {
		t.Fatalf("expected tampered archive to fail SHA-256 verification")
	}
	if _, err := os.Stat(allBadDest); !os.IsNotExist(err) {
		t.Fatalf("failed download must not leave unverified file behind")
	}
}

func TestVerifySHA256SumsEd25519Signature(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	origPub := updateReleasePubKeyB64
	updateReleasePubKeyB64 = base64.StdEncoding.EncodeToString(pub)
	defer func() { updateReleasePubKeyB64 = origPub }()

	sums := []byte("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa  iFlyTerm-server-v0.5.4-windows-amd64.zip\n")
	sig := []byte(updateReleaseSignPrefix + base64.StdEncoding.EncodeToString(ed25519.Sign(priv, sums)) + "\n")

	if err := verifySHA256SumsSignature(sums, sig); err != nil {
		t.Fatalf("expected valid signature to verify, got %v", err)
	}

	tampered := []byte("bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb  iFlyTerm-server-v0.5.4-windows-amd64.zip\n")
	if err := verifySHA256SumsSignature(tampered, sig); err == nil {
		t.Fatal("expected tampered SHA256SUMS.txt to fail Ed25519 verification")
	}

	if err := verifySHA256SumsSignature(sums, []byte("bad-prefix:AAAA")); err == nil {
		t.Fatal("expected malformed signature prefix to fail")
	}

	otherPub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	updateReleasePubKeyB64 = base64.StdEncoding.EncodeToString(otherPub)
	if err := verifySHA256SumsSignature(sums, sig); err == nil {
		t.Fatal("expected signature from mismatched key to fail")
	}

	// End-to-end fetchLatestServerReleaseWithClient Fail-Closed cases:
	// 1. Missing SHA256SUMS.txt.sig asset in release JSON
	updateReleasePubKeyB64 = base64.StdEncoding.EncodeToString(pub)
	noSigAssetSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{
			"tag_name": "v0.5.4",
			"assets": [
				{"name":"iFlyTerm-server-v0.5.4-windows-amd64.zip","browser_download_url":"https://github.com/kegechen/iflyterm/releases/download/v0.5.4/iFlyTerm-server-v0.5.4-windows-amd64.zip","size":100},
				{"name":"SHA256SUMS.txt","browser_download_url":"https://github.com/kegechen/iflyterm/releases/download/v0.5.4/SHA256SUMS.txt","size":120}
			]
		}`))
	}))
	defer noSigAssetSrv.Close()
	c1 := newUpdateHTTPClient(5 * time.Second)
	c1.Transport = noSigAssetSrv.Client().Transport
	if _, err := fetchLatestServerReleaseWithClient(context.Background(), c1, updateReleaseAPIURL, []updateProxyTier{{Prefix: noSigAssetSrv.URL + "/", Label: "t", TrustedForMetadata: true}}, "windows", "amd64"); err == nil {
		t.Fatal("expected missing SHA256SUMS.txt.sig asset to fail closed")
	}

	// 2. SHA256SUMS.txt.sig returns HTTP 404
	missingSigFileSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/releases/latest") {
			_, _ = w.Write([]byte(`{
				"tag_name": "v0.5.4",
				"assets": [
					{"name":"iFlyTerm-server-v0.5.4-windows-amd64.zip","browser_download_url":"https://github.com/kegechen/iflyterm/releases/download/v0.5.4/iFlyTerm-server-v0.5.4-windows-amd64.zip","size":100},
					{"name":"SHA256SUMS.txt","browser_download_url":"https://github.com/kegechen/iflyterm/releases/download/v0.5.4/SHA256SUMS.txt","size":120},
					{"name":"SHA256SUMS.txt.sig","browser_download_url":"https://github.com/kegechen/iflyterm/releases/download/v0.5.4/SHA256SUMS.txt.sig","size":110}
				]
			}`))
			return
		}
		if strings.HasSuffix(r.URL.Path, "/SHA256SUMS.txt") {
			_, _ = w.Write(sums)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer missingSigFileSrv.Close()
	c2 := newUpdateHTTPClient(5 * time.Second)
	c2.Transport = missingSigFileSrv.Client().Transport
	if _, err := fetchLatestServerReleaseWithClient(context.Background(), c2, updateReleaseAPIURL, []updateProxyTier{{Prefix: missingSigFileSrv.URL + "/", Label: "t", TrustedForMetadata: true}}, "windows", "amd64"); err == nil {
		t.Fatal("expected HTTP 404 on SHA256SUMS.txt.sig to fail closed")
	}

	// 3. Proxy tampers with SHA256SUMS.txt while serving original .sig
	tamperedProxySrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/releases/latest") {
			_, _ = w.Write([]byte(`{
				"tag_name": "v0.5.4",
				"assets": [
					{"name":"iFlyTerm-server-v0.5.4-windows-amd64.zip","browser_download_url":"https://github.com/kegechen/iflyterm/releases/download/v0.5.4/iFlyTerm-server-v0.5.4-windows-amd64.zip","size":100},
					{"name":"SHA256SUMS.txt","browser_download_url":"https://github.com/kegechen/iflyterm/releases/download/v0.5.4/SHA256SUMS.txt","size":120},
					{"name":"SHA256SUMS.txt.sig","browser_download_url":"https://github.com/kegechen/iflyterm/releases/download/v0.5.4/SHA256SUMS.txt.sig","size":110}
				]
			}`))
			return
		}
		if strings.HasSuffix(r.URL.Path, "/SHA256SUMS.txt") {
			_, _ = w.Write(tampered)
			return
		}
		_, _ = w.Write(sig)
	}))
	defer tamperedProxySrv.Close()
	c3 := newUpdateHTTPClient(5 * time.Second)
	c3.Transport = tamperedProxySrv.Client().Transport
	if _, err := fetchLatestServerReleaseWithClient(context.Background(), c3, updateReleaseAPIURL, []updateProxyTier{{Prefix: tamperedProxySrv.URL + "/", Label: "t", TrustedForMetadata: true}}, "windows", "amd64"); err == nil {
		t.Fatal("expected tampered SHA256SUMS.txt to fail closed in fetchLatestServerReleaseWithClient")
	}
}

func TestExtractBinaryFromZipAndTarGz(t *testing.T) {
	tmp := t.TempDir()
	binContent := []byte("fake-iflyterm-binary-payload-v0.5.2")
	sum := sha256.Sum256(binContent)
	wantSHA := hex.EncodeToString(sum[:])

	// 1. ZIP archive with decoy traversal entry + real root iflyterm.exe.
	zipPath := filepath.Join(tmp, "bundle.zip")
	zf, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(zf)
	if w, err := zw.Create("../iflyterm.exe"); err == nil {
		_, _ = w.Write([]byte("evil-traversal"))
	}
	if w, err := zw.Create("nested/iflyterm.exe"); err == nil {
		_, _ = w.Write([]byte("evil-nested"))
	}
	w, err := zw.Create("iflyterm.exe")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(binContent); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	_ = zf.Close()

	outZipBin := filepath.Join(tmp, "extracted.exe")
	gotSHA, err := extractBinaryFromArchive(zipPath, "zip", "iflyterm.exe", outZipBin)
	if err != nil {
		t.Fatalf("extractBinaryFromArchive(zip) failed: %v", err)
	}
	if gotSHA != wantSHA {
		t.Fatalf("zip extracted sha mismatch: got %s, want %s", gotSHA, wantSHA)
	}

	// Legacy tailterm.exe inside older ZIP releases must also extract cleanly when upgrading.
	legacyZipPath := filepath.Join(tmp, "legacy.zip")
	lzf, err := os.Create(legacyZipPath)
	if err != nil {
		t.Fatal(err)
	}
	lzw := zip.NewWriter(lzf)
	lw, err := lzw.Create("tailterm.exe")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = lw.Write(binContent)
	_ = lzw.Close()
	_ = lzf.Close()
	if legacySHA, err := extractBinaryFromArchive(legacyZipPath, "zip", "iflyterm.exe", filepath.Join(tmp, "legacy.exe")); err != nil || legacySHA != wantSHA {
		t.Fatalf("legacy tailterm.exe fallback extraction failed: err=%v sha=%s", err, legacySHA)
	}

	// 2. tar.gz archive with symlink decoy + real ./iflyterm entry.
	tgzPath := filepath.Join(tmp, "bundle.tar.gz")
	tf, err := os.Create(tgzPath)
	if err != nil {
		t.Fatal(err)
	}
	gw := gzip.NewWriter(tf)
	tw := tar.NewWriter(gw)
	_ = tw.WriteHeader(&tar.Header{
		Name:     "iflyterm",
		Typeflag: tar.TypeSymlink,
		Linkname: "/etc/passwd",
		Mode:     0755,
	})
	if err := tw.WriteHeader(&tar.Header{
		Name:     "./iflyterm",
		Typeflag: tar.TypeReg,
		Size:     int64(len(binContent)),
		Mode:     0755,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(binContent); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	_ = tf.Close()

	outTgzBin := filepath.Join(tmp, "extracted-unix")
	gotSHA, err = extractBinaryFromArchive(tgzPath, "targz", "iflyterm", outTgzBin)
	if err != nil {
		t.Fatalf("extractBinaryFromArchive(targz) failed: %v", err)
	}
	if gotSHA != wantSHA {
		t.Fatalf("targz extracted sha mismatch: got %s, want %s", gotSHA, wantSHA)
	}

	// Legacy ./tailterm inside older tar.gz releases must also extract cleanly.
	legacyTgzPath := filepath.Join(tmp, "legacy.tar.gz")
	ltf, err := os.Create(legacyTgzPath)
	if err != nil {
		t.Fatal(err)
	}
	lgw := gzip.NewWriter(ltf)
	ltw := tar.NewWriter(lgw)
	_ = ltw.WriteHeader(&tar.Header{Name: "./tailterm", Typeflag: tar.TypeReg, Size: int64(len(binContent)), Mode: 0755})
	_, _ = ltw.Write(binContent)
	_ = ltw.Close()
	_ = lgw.Close()
	_ = ltf.Close()
	if legacySHA, err := extractBinaryFromArchive(legacyTgzPath, "targz", "iflyterm", filepath.Join(tmp, "legacy-unix")); err != nil || legacySHA != wantSHA {
		t.Fatalf("legacy tar.gz tailterm fallback extraction failed: err=%v sha=%s", err, legacySHA)
	}
}

func TestStagedVerificationInstallAndLock(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)
	t.Setenv("XDG_STATE_HOME", tmp)
	t.Setenv("IFLYTERM_STATE_DIR", filepath.Join(tmp, "state"))

	updDir := updatesDir()
	stagedPath := filepath.Join(updDir, "iflyterm-v0.5.2.exe")
	newData := []byte("new-version-binary-bytes")
	if err := os.WriteFile(stagedPath, newData, 0700); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(newData)
	wantSHA := hex.EncodeToString(sum[:])
	meta := stagedUpdateMeta{
		Version:      "v0.5.2",
		BinaryPath:   stagedPath,
		BinarySHA256: wantSHA,
		AssetName:    "iFlyTerm-server-v0.5.2-windows-amd64.zip",
		AssetSHA256:  strings.Repeat("b2", 32),
		StagedAt:     time.Now().UTC(),
	}
	if !verifyStagedBinary(meta) {
		t.Fatalf("valid staged binary should pass verification")
	}

	// Path escape outside updatesDir or nested subdirectory must fail verification.
	outsidePath := filepath.Join(tmp, "outside.exe")
	_ = os.WriteFile(outsidePath, newData, 0700)
	escaped := meta
	escaped.BinaryPath = outsidePath
	if verifyStagedBinary(escaped) {
		t.Fatalf("staged binary outside updatesDir must be rejected")
	}
	nestedDir := filepath.Join(updDir, "sub")
	_ = os.MkdirAll(nestedDir, 0700)
	nestedPath := filepath.Join(nestedDir, "iflyterm-v0.5.2.exe")
	_ = os.WriteFile(nestedPath, newData, 0700)
	nestedMeta := meta
	nestedMeta.BinaryPath = nestedPath
	if verifyStagedBinary(nestedMeta) {
		t.Fatalf("nested subdirectory staged binary must be rejected")
	}

	// Tampered staged binary must fail Fail-Closed verification.
	tampered := meta
	tampered.BinarySHA256 = strings.Repeat("00", 32)
	if verifyStagedBinary(tampered) {
		t.Fatalf("tampered staged binary must fail SHA-256 check")
	}

	// installBinaryOverTarget must reject TOCTOU SHA-256 mismatch before touching targetExe.
	targetExe := filepath.Join(tmp, "bin", "wt-mirror.exe")
	if err := os.MkdirAll(filepath.Dir(targetExe), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(targetExe, []byte("old-binary"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := installBinaryOverTarget(stagedPath, strings.Repeat("ff", 32), targetExe); err == nil {
		t.Fatalf("installBinaryOverTarget must fail when SHA-256 does not match")
	}
	stillOld, _ := os.ReadFile(targetExe)
	if string(stillOld) != "old-binary" {
		t.Fatalf("targetExe must remain intact after failed SHA-256 check, got %q", string(stillOld))
	}

	// Valid SHA-256 install succeeds.
	if err := installBinaryOverTarget(stagedPath, wantSHA, targetExe); err != nil {
		t.Fatalf("installBinaryOverTarget failed: %v", err)
	}
	gotBytes, err := os.ReadFile(targetExe)
	if err != nil || string(gotBytes) != string(newData) {
		t.Fatalf("installed binary content mismatch: err=%v got=%q", err, string(gotBytes))
	}

	// Backup retention pruning: keep at most the single newest .old/.prev per executable,
	// prune older backups across both wt-mirror.exe & iflyterm.exe, skip dirs/symlinks,
	// preserve user .bak and non-backup names, and isolate third-party executables.
	{
		pruneDir := t.TempDir()
		wtExe := filepath.Join(pruneDir, "wt-mirror.exe")
		ifExe := filepath.Join(pruneDir, "iflyterm.exe")
		_ = os.WriteFile(wtExe, []byte("cur-wt"), 0600)
		_ = os.WriteFile(ifExe, []byte("cur-if"), 0600)

		t1 := time.Now().Add(-3 * time.Hour)
		t2 := time.Now().Add(-2 * time.Hour)
		t3 := time.Now().Add(-1 * time.Hour)
		mkFile := func(name string, mod time.Time) string {
			p := filepath.Join(pruneDir, name)
			_ = os.WriteFile(p, []byte(name), 0600)
			_ = os.Chtimes(p, mod, mod)
			return p
		}

		wtOld1 := mkFile("wt-mirror.exe.old", t1)
		wtPrev2 := mkFile("WT-MIRROR.EXE.PREV-20261228", t2)
		wtOldTieA := mkFile("wt-mirror.exe.old.20261231-230001", t3)
		wtOldTieB := mkFile("wt-mirror.exe.old.20261231-230002", t3)
		wtUserBak := mkFile("wt-mirror.exe.bak.manual", t1)
		wtNonBak1 := mkFile("wt-mirror.exe.preview", t1)
		wtNonBak2 := mkFile("wt-mirror.exe.oldconfig", t1)
		wtOldDir := filepath.Join(pruneDir, "wt-mirror.exe.old.dir")
		_ = os.Mkdir(wtOldDir, 0700)

		// Symlink with newer mtime must neither be deleted nor consume the keepLatest=1 slot.
		wtOldLink := filepath.Join(pruneDir, "wt-mirror.exe.old.99999999")
		linkCreated := os.Symlink(wtUserBak, wtOldLink) == nil

		ifPrev1 := mkFile("iflyterm.exe.prev", t1)
		ifOld2 := mkFile("iflyterm.exe.old.20261231-230000", t3)

		// Unrelated executable backups must NOT be touched when pruning wt-mirror.exe.
		otherOld1 := mkFile("custom.exe.old.1", t1)
		otherOld2 := mkFile("custom.exe.old.2", t2)

		pruneOldBackupBinariesInDir(pruneDir, "wt-mirror.exe", 1)

		for _, shouldRemove := range []string{wtOld1, wtPrev2, wtOldTieA, ifPrev1} {
			if _, err := os.Stat(shouldRemove); !os.IsNotExist(err) {
				t.Fatalf("expected older backup %s to be pruned", filepath.Base(shouldRemove))
			}
		}
		for _, shouldKeep := range []string{
			wtExe, ifExe, wtOldTieB, ifOld2,
			wtUserBak, wtNonBak1, wtNonBak2, wtOldDir,
			otherOld1, otherOld2,
		} {
			if _, err := os.Stat(shouldKeep); err != nil {
				t.Fatalf("expected %s to be preserved: %v", filepath.Base(shouldKeep), err)
			}
		}
		if linkCreated {
			if _, err := os.Lstat(wtOldLink); err != nil {
				t.Fatalf("expected symlink %s to be untouched: %v", filepath.Base(wtOldLink), err)
			}
		}

		// Pruning a third-party executable only affects its own backups.
		pruneOldBackupBinariesInDir(pruneDir, "custom.exe", 1)
		if _, err := os.Stat(otherOld1); !os.IsNotExist(err) {
			t.Fatalf("expected custom.exe.old.1 to be pruned")
		}
		if _, err := os.Stat(otherOld2); err != nil {
			t.Fatalf("expected custom.exe.old.2 to be preserved: %v", err)
		}
	}

	// OS-level non-blocking exclusive lock test.
	unlock, ok := acquireUpdateLock("test.lock")
	if !ok {
		t.Fatalf("first acquireUpdateLock should succeed")
	}
	if _, ok2 := acquireUpdateLock("test.lock"); ok2 {
		t.Fatalf("second concurrent acquireUpdateLock must fail while lock is held")
	}
	unlock()
	unlock3, ok3 := acquireUpdateLock("test.lock")
	if !ok3 {
		t.Fatalf("acquireUpdateLock should succeed after unlock")
	}
	unlock3()

	// stagedUpdateVersionForAPI caching & buildVersion comparison.
	origVer := buildVersion
	t.Cleanup(func() { buildVersion = origVer })
	buildVersion = "v0.5.1"
	rawMeta, _ := json.Marshal(meta)
	if err := atomicWriteFile(stagedMetaPath(), rawMeta); err != nil {
		t.Fatal(err)
	}
	if got := stagedUpdateVersionForAPI(); got != "v0.5.2" {
		t.Fatalf("stagedUpdateVersionForAPI = %q, want v0.5.2", got)
	}
	// Second call hits metadata cache cleanly.
	if got := stagedUpdateVersionForAPI(); got != "v0.5.2" {
		t.Fatalf("cached stagedUpdateVersionForAPI = %q, want v0.5.2", got)
	}
	buildVersion = "v0.5.2"
	if got := stagedUpdateVersionForAPI(); got != "" {
		t.Fatalf("stagedUpdateVersionForAPI when already on v0.5.2 = %q, want empty", got)
	}
}

func TestAutoApplyCommandFilterEnvAndRestartArgs(t *testing.T) {
	for _, skip := range []string{"", "upgrade", "update", "rollback", "version", "-v", "--version", "help", "hook", "mcp", "mcp-diag"} {
		if shouldAutoApplyOnCommand(skip) {
			t.Fatalf("shouldAutoApplyOnCommand(%q) must be false", skip)
		}
	}
	for _, apply := range []string{"run", "web", "web-daemon", "list", "attach", "pair"} {
		if !shouldAutoApplyOnCommand(apply) {
			t.Fatalf("shouldAutoApplyOnCommand(%q) must be true", apply)
		}
	}

	t.Setenv("IFLYTERM_AUTO_UPDATE", "0")
	if en, _ := isAutoUpdateEnabled(); en {
		t.Fatalf("IFLYTERM_AUTO_UPDATE=0 must disable auto update")
	}
	t.Setenv("IFLYTERM_AUTO_UPDATE", "force")
	if en, force := isAutoUpdateEnabled(); !en || !force {
		t.Fatalf("IFLYTERM_AUTO_UPDATE=force must enable forceOnDev")
	}

	deduped := envWithSetVar([]string{"FOO=1", updateReexecGuardEnv + "=0", "BAR=2"}, updateReexecGuardEnv, "1")
	count := 0
	for _, kv := range deduped {
		if strings.HasPrefix(kv, updateReexecGuardEnv+"=") {
			count++
			if kv != updateReexecGuardEnv+"=1" {
				t.Fatalf("unexpected guard value: %q", kv)
			}
		}
	}
	if count != 1 {
		t.Fatalf("expected exactly 1 deduplicated guard env entry, got %d (%v)", count, deduped)
	}

	args1 := buildWebRestartArgs(savedWebDaemonInfo{Args: []string{"--port", "8888", "--no-auth"}, Port: 7681})
	if strings.Join(args1, " ") != "--port 8888 --no-auth" {
		t.Fatalf("unexpected explicit restart args: %v", args1)
	}
	args2 := buildWebRestartArgs(savedWebDaemonInfo{Port: 7681, NoAuth: true})
	if strings.Join(args2, " ") != "--port 7681 --no-auth" {
		t.Fatalf("unexpected fallback restart args: %v", args2)
	}
}

func TestTriggerRemoteServerUpgradeAndStateNormalization(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("IFLYTERM_STATE_DIR", tmpDir)
	t.Setenv("IFLYTERM_AUTO_UPDATE", "1")

	origVer := buildVersion
	origSpawn := spawnDetachedUpgradeFn
	t.Cleanup(func() {
		buildVersion = origVer
		spawnDetachedUpgradeFn = origSpawn
	})

	// 1. Dev builds must be skipped automatically.
	buildVersion = "dev-abc1234"
	spawnCount := 0
	spawnDetachedUpgradeFn = func(targetExe string) (uint32, error) {
		spawnCount++
		return uint32(os.Getpid()), nil
	}
	if status, _, cur, _ := triggerRemoteServerUpgrade(false); status != "dev_skipped" || cur != "dev-abc1234" || spawnCount != 0 {
		t.Fatalf("dev build expected dev_skipped without spawn, got status=%q cur=%q spawns=%d", status, cur, spawnCount)
	}

	// 1b. SemVer prerelease local builds (e.g. 0.8.0-dev) MUST participate in auto-upgrade.
	buildVersion = "0.8.0-dev"
	if status, errMsg, cur, _ := triggerRemoteServerUpgrade(false); status != "started" || errMsg != "" || cur != "0.8.0-dev" || spawnCount != 1 {
		t.Fatalf("0.8.0-dev expected started, got status=%q err=%q cur=%q spawns=%d", status, errMsg, cur, spawnCount)
	}
	_ = os.Remove(remoteUpgradeStatePathReadOnly())
	spawnCount = 0

	// 2. Disabled auto-update rejects automatic trigger, allows manual trigger.
	buildVersion = "v0.5.3"
	t.Setenv("IFLYTERM_AUTO_UPDATE", "0")
	if status, errMsg, _, _ := triggerRemoteServerUpgrade(false); status != "disabled" || errMsg == "" || spawnCount != 0 {
		t.Fatalf("auto trigger with IFLYTERM_AUTO_UPDATE=0 expected disabled, got status=%q err=%q spawns=%d", status, errMsg, spawnCount)
	}
	if status, errMsg, _, _ := triggerRemoteServerUpgrade(true); status != "started" || errMsg != "" || spawnCount != 1 {
		t.Fatalf("manual trigger with IFLYTERM_AUTO_UPDATE=0 expected started, got status=%q err=%q spawns=%d", status, errMsg, spawnCount)
	}
	// Reset state for subsequent checks.
	_ = os.Remove(remoteUpgradeStatePathReadOnly())

	// 3. Normal trigger starts detached helper and writes running state; concurrent call returns in_progress.
	t.Setenv("IFLYTERM_AUTO_UPDATE", "1")
	status, errMsg, cur, _ := triggerRemoteServerUpgrade(false)
	if status != "started" || errMsg != "" || cur != "v0.5.3" || spawnCount != 2 {
		t.Fatalf("expected started with 2 spawns, got status=%q err=%q cur=%q spawns=%d", status, errMsg, cur, spawnCount)
	}
	if st, _, _ := remoteUpgradeSummaryForAPI(); st != "running" {
		t.Fatalf("expected running summary, got %q", st)
	}
	if status2, _, _, _ := triggerRemoteServerUpgrade(false); status2 != "in_progress" || spawnCount != 2 {
		t.Fatalf("concurrent trigger expected in_progress without respawning, got status=%q spawns=%d", status2, spawnCount)
	}

	// 4. Stale running state (exceeded timeout, missing StartedAt, or PID=0 startup timeout) transitions to failed
	// and MUST NOT permanently deadlock subsequent retries in cooldown!
	now := time.Now().UTC()
	stale := remoteUpgradeState{
		State:       "running",
		FromVersion: "v0.5.3",
		PID:         uint32(os.Getpid()),
		StartedAt:   now.Add(-remoteUpgradeStaleTimeout - time.Minute),
	}
	norm, valid, recovered := normalizeRemoteUpgradeState(stale, "v0.5.3", now)
	if !valid || !recovered || norm.State != "failed" || norm.Error == "" {
		t.Fatalf("stale running state expected recovered failed, got valid=%v recovered=%v state=%+v", valid, recovered, norm)
	}
	saveRemoteUpgradeState(stale)
	if statusRetry, _, _, _ := triggerRemoteServerUpgrade(false); statusRetry != "started" || spawnCount != 3 {
		t.Fatalf("stale running state must allow immediate retry without cooldown deadlock, got status=%q spawns=%d", statusRetry, spawnCount)
	}

	// 4a. Corrupted running state with zero StartedAt recovers as failed.
	zeroStart := remoteUpgradeState{State: "running", FromVersion: "v0.5.3"}
	if nz, vz, rz := normalizeRemoteUpgradeState(zeroStart, "v0.5.3", now); !vz || !rz || nz.State != "failed" {
		t.Fatalf("zero StartedAt running state expected recovered failed, got valid=%v recovered=%v state=%+v", vz, rz, nz)
	}

	// 4b. PID == 0 running state beyond startup timeout transitions to failed.
	pidZero := remoteUpgradeState{
		State:       "running",
		FromVersion: "v0.5.3",
		PID:         0,
		StartedAt:   now.Add(-remoteUpgradePIDStartupTimeout - 5*time.Second),
	}
	if n0, v0, r0 := normalizeRemoteUpgradeState(pidZero, "v0.5.3", now); !v0 || !r0 || n0.State != "failed" {
		t.Fatalf("pid=0 startup timeout expected recovered failed, got valid=%v recovered=%v state=%+v", v0, r0, n0)
	}

	// 4c. Succeeded within 30s grace period returns in_progress (no cooldown/double-spawn); beyond 30s transitions to failed.
	freshSucc := remoteUpgradeState{
		State:         "succeeded",
		FromVersion:   "v0.5.3",
		TargetVersion: "v0.6.0",
		StartedAt:     now.Add(-20 * time.Second),
		FinishedAt:    now.Add(-10 * time.Second),
	}
	saveRemoteUpgradeState(freshSucc)
	if stSucc, _, _, _ := triggerRemoteServerUpgrade(false); stSucc != "in_progress" || spawnCount != 3 {
		t.Fatalf("fresh succeeded within grace period expected in_progress, got %q spawns=%d", stSucc, spawnCount)
	}
	if stSuccM, _, _, _ := triggerRemoteServerUpgrade(true); stSuccM != "in_progress" || spawnCount != 3 {
		t.Fatalf("manual trigger during succeeded grace period expected in_progress, got %q spawns=%d", stSuccM, spawnCount)
	}
	staleSucc := remoteUpgradeState{
		State:         "succeeded",
		FromVersion:   "v0.5.3",
		TargetVersion: "v0.6.0",
		StartedAt:     now.Add(-2 * time.Minute),
		FinishedAt:    now.Add(-remoteUpgradeSucceededGrace - 10*time.Second),
	}
	if ns, vs, rs := normalizeRemoteUpgradeState(staleSucc, "v0.5.3", now); !vs || !rs || ns.State != "failed" {
		t.Fatalf("stale succeeded on old version expected failed, got valid=%v recovered=%v state=%+v", vs, rs, ns)
	}

	// 4d. up_to_date beyond 60s cooldown (still within 6h TTL) returns up_to_date for auto trigger without respawning.
	saveRemoteUpgradeState(remoteUpgradeState{
		State:         "up_to_date",
		FromVersion:   "v0.5.3",
		TargetVersion: "v0.5.3",
		StartedAt:     now.Add(-6 * time.Minute),
		FinishedAt:    now.Add(-5 * time.Minute),
	})
	if stUtd, _, _, _ := triggerRemoteServerUpgrade(false); stUtd != "up_to_date" || spawnCount != 3 {
		t.Fatalf("auto trigger within 6h up_to_date TTL expected up_to_date without spawn, got %q spawns=%d", stUtd, spawnCount)
	}

	// 5. Recent failed state enforces cooldown on automatic triggers.
	saveRemoteUpgradeState(remoteUpgradeState{
		State:         "failed",
		FromVersion:   "v0.5.3",
		TargetVersion: "v0.6.0",
		Error:         "network unreachable",
		StartedAt:     now.Add(-10 * time.Second),
		FinishedAt:    now.Add(-5 * time.Second),
	})
	if st, target, e := remoteUpgradeSummaryForAPI(); st != "failed" || target != "v0.6.0" || e != "network unreachable" {
		t.Fatalf("unexpected failed summary: state=%q target=%q err=%q", st, target, e)
	}
	if status3, _, _, _ := triggerRemoteServerUpgrade(false); status3 != "cooldown" || spawnCount != 3 {
		t.Fatalf("expected cooldown on rapid auto retry, got status=%q spawns=%d", status3, spawnCount)
	}

	// 6. Once server boots on a newer version, old state clears automatically.
	buildVersion = "v0.6.0"
	if st, target, e := remoteUpgradeSummaryForAPI(); st != "" || target != "" || e != "" {
		t.Fatalf("upgraded server must clear old remote upgrade state, got state=%q target=%q err=%q", st, target, e)
	}
}

func TestServerUpgradeHTTPRouteValidation(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("IFLYTERM_STATE_DIR", tmpDir)
	t.Setenv("IFLYTERM_AUTO_UPDATE", "1")

	origVer := buildVersion
	origSpawn := spawnDetachedUpgradeFn
	t.Cleanup(func() {
		buildVersion = origVer
		spawnDetachedUpgradeFn = origSpawn
	})
	buildVersion = "v0.5.3"
	spawnDetachedUpgradeFn = func(targetExe string) (uint32, error) {
		return uint32(os.Getpid()), nil
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/server/upgrade", func(w http.ResponseWriter, r *http.Request) {
		handleServerUpgradeHTTP(w, r, func(http.ResponseWriter, *http.Request) bool { return true })
	})

	// GET -> 405
	reqGet := httptest.NewRequest(http.MethodGet, "/api/server/upgrade", nil)
	recGet := httptest.NewRecorder()
	mux.ServeHTTP(recGet, reqGet)
	if recGet.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /api/server/upgrade expected 405, got %d", recGet.Code)
	}

	// Malformed JSON -> 400
	reqBad := httptest.NewRequest(http.MethodPost, "/api/server/upgrade", strings.NewReader("{bad"))
	recBad := httptest.NewRecorder()
	mux.ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("malformed JSON expected 400, got %d", recBad.Code)
	}

	// Oversized body (> 4096 bytes) -> 413
	bigBody := `{"manual":false,"pad":"` + strings.Repeat("a", 5000) + `"}`
	reqBig := httptest.NewRequest(http.MethodPost, "/api/server/upgrade", strings.NewReader(bigBody))
	recBig := httptest.NewRecorder()
	mux.ServeHTTP(recBig, reqBig)
	if recBig.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body expected 413, got %d", recBig.Code)
	}

	// Valid POST -> 200 JSON with status=started
	reqOK := httptest.NewRequest(http.MethodPost, "/api/server/upgrade", strings.NewReader(`{"manual":true}`))
	recOK := httptest.NewRecorder()
	mux.ServeHTTP(recOK, reqOK)
	if recOK.Code != http.StatusOK {
		t.Fatalf("valid POST expected 200, got %d: %s", recOK.Code, recOK.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(recOK.Body.Bytes(), &payload); err != nil {
		t.Fatalf("invalid JSON response: %v", err)
	}
	if payload["ok"] != true || payload["status"] != "started" || payload["current_version"] != "v0.5.3" {
		t.Fatalf("unexpected response payload: %+v", payload)
	}
}

func TestParseReleaseTagFromLocationSecurityBoundaries(t *testing.T) {
	goodCases := []struct {
		name         string
		location     string
		allowedHosts []string
		wantTag      string
	}{
		{
			name:     "direct github.com URL",
			location: "https://github.com/kegechen/iflyterm/releases/tag/v0.8.0",
			wantTag:  "v0.8.0",
		},
		{
			name:     "CF Worker rewritten URL",
			location: "https://gh.ifly.qzz.io/kegechen/iflyterm/releases/tag/v0.8.0",
			wantTag:  "v0.8.0",
		},
		{
			name:     "proxy prefixed URL",
			location: "https://gh.ifly.qzz.io/https://github.com/kegechen/iflyterm/releases/tag/v0.8.0",
			wantTag:  "v0.8.0",
		},
		{
			name:     "same-origin relative path",
			location: "/kegechen/iflyterm/releases/tag/v0.8.0",
			wantTag:  "v0.8.0",
		},
		{
			name:         "custom allowed proxy host",
			location:     "https://mirror.example.test/kegechen/iflyterm/releases/tag/0.8.1",
			allowedHosts: []string{"mirror.example.test"},
			wantTag:      "0.8.1",
		},
	}
	for _, tc := range goodCases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseReleaseTagFromLocation(tc.location, tc.allowedHosts...)
			if err != nil {
				t.Fatalf("parseReleaseTagFromLocation(%q) unexpected err: %v", tc.location, err)
			}
			if got != tc.wantTag {
				t.Fatalf("parseReleaseTagFromLocation(%q) = %q, want %q", tc.location, got, tc.wantTag)
			}
		})
	}

	badCases := []struct {
		name     string
		location string
	}{
		{"empty location", ""},
		{"HTTP downgrade github", "http://github.com/kegechen/iflyterm/releases/tag/v0.8.0"},
		{"HTTP downgrade CF worker", "http://gh.ifly.qzz.io/kegechen/iflyterm/releases/tag/v0.8.0"},
		{"scheme-relative URL", "//github.com/kegechen/iflyterm/releases/tag/v0.8.0"},
		{"untrusted host", "https://evil.example.com/kegechen/iflyterm/releases/tag/v0.8.0"},
		{"other owner repo", "https://github.com/attacker/iflyterm/releases/tag/v0.8.0"},
		{"other repo on CF worker", "https://gh.ifly.qzz.io/kegechen/otherrepo/releases/tag/v0.8.0"},
		{"prerelease unsafe tag", "https://github.com/kegechen/iflyterm/releases/tag/v0.8.0-rc1"},
		{"non-semver tag", "https://github.com/kegechen/iflyterm/releases/tag/latest"},
		{"trailing slash", "https://github.com/kegechen/iflyterm/releases/tag/v0.8.0/"},
		{"path traversal", "https://github.com/kegechen/iflyterm/releases/tag/v0.8.0/../../evil"},
		{"escaped path", "https://github.com/kegechen/iflyterm/releases/tag/v0.8.0%2Fevil"},
		{"embedded userinfo", "https://user:pass@github.com/kegechen/iflyterm/releases/tag/v0.8.0"},
		{"query string", "https://github.com/kegechen/iflyterm/releases/tag/v0.8.0?ref=1"},
		{"fragment", "https://github.com/kegechen/iflyterm/releases/tag/v0.8.0#top"},
		{"crlf injection", "https://github.com/kegechen/iflyterm/releases/tag/v0.8.0\r\nX-Test: 1"},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := parseReleaseTagFromLocation(tc.location); err == nil {
				t.Fatalf("expected Location %q to be rejected, got tag=%q", tc.location, got)
			}
		})
	}
}

func TestReleaseDiscoveryChannelARedirectAndEd25519(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	origPub := updateReleasePubKeyB64
	updateReleasePubKeyB64 = base64.StdEncoding.EncodeToString(pub)
	t.Cleanup(func() { updateReleasePubKeyB64 = origPub })

	winSum := sha256.Sum256([]byte("synthetic-win-v0.8.0"))
	winHex := hex.EncodeToString(winSum[:])
	sumsPayload := []byte(winHex + "  iFlyTerm-server-v0.8.0-windows-amd64.zip\n")
	sigPayload := []byte(updateReleaseSignPrefix + base64.StdEncoding.EncodeToString(ed25519.Sign(priv, sumsPayload)) + "\n")

	cases := []struct {
		name       string
		statusCode int
		location   string
	}{
		{
			name:       "github direct 302 Location",
			statusCode: http.StatusFound,
			location:   "https://github.com/kegechen/iflyterm/releases/tag/v0.8.0",
		},
		{
			name:       "CF Worker rewritten 302 Location",
			statusCode: http.StatusFound,
			location:   "https://gh.ifly.qzz.io/kegechen/iflyterm/releases/tag/v0.8.0",
		},
		{
			name:       "308 relative Location",
			statusCode: http.StatusPermanentRedirect,
			location:   "/kegechen/iflyterm/releases/tag/v0.8.0",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var apiHits atomic.Int32
			var latestSumsHits atomic.Int32
			var pinnedSumsHits atomic.Int32
			var pinnedSigHits atomic.Int32

			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.Contains(r.URL.Path, "api.github.com/"):
					apiHits.Add(1)
					w.Header().Set("X-RateLimit-Remaining", "0")
					w.WriteHeader(http.StatusForbidden)
					_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
				case strings.HasSuffix(r.URL.Path, "/releases/latest"):
					w.Header().Set("Location", tc.location)
					w.WriteHeader(tc.statusCode)
				case strings.HasSuffix(r.URL.Path, "/releases/latest/download/SHA256SUMS.txt"):
					latestSumsHits.Add(1)
					w.WriteHeader(http.StatusServiceUnavailable)
				case strings.HasSuffix(r.URL.Path, "/releases/download/v0.8.0/SHA256SUMS.txt"):
					pinnedSumsHits.Add(1)
					_, _ = w.Write(sumsPayload)
				case strings.HasSuffix(r.URL.Path, "/releases/download/v0.8.0/SHA256SUMS.txt.sig"):
					pinnedSigHits.Add(1)
					_, _ = w.Write(sigPayload)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()

			client := newUpdateHTTPClient(5 * time.Second)
			client.Transport = srv.Client().Transport
			tiers := []updateProxyTier{
				{Prefix: srv.URL + "/", Label: "cf-mock", TrustedForMetadata: true},
			}

			rel, err := fetchLatestServerReleaseWithClient(context.Background(), client, updateReleaseAPIURL, tiers, "windows", "amd64")
			if err != nil {
				t.Fatalf("fetchLatestServerReleaseWithClient failed: %v", err)
			}
			if apiHits.Load() != 0 {
				t.Fatalf("Channel A succeeded, api.github.com must NOT be called, hits=%d", apiHits.Load())
			}
			if latestSumsHits.Load() != 0 {
				t.Fatalf("Channel A succeeded, Channel B must NOT be called, hits=%d", latestSumsHits.Load())
			}
			if pinnedSumsHits.Load() != 1 || pinnedSigHits.Load() != 1 {
				t.Fatalf("expected tag-pinned SHA256SUMS + .sig verification once, got sums=%d sig=%d", pinnedSumsHits.Load(), pinnedSigHits.Load())
			}
			if rel.VersionTag != "v0.8.0" {
				t.Fatalf("VersionTag = %q, want v0.8.0", rel.VersionTag)
			}
			wantAssetURL := "https://github.com/kegechen/iflyterm/releases/download/v0.8.0/iFlyTerm-server-v0.8.0-windows-amd64.zip"
			if rel.AssetRawURL != wantAssetURL {
				t.Fatalf("AssetRawURL = %q, want %q", rel.AssetRawURL, wantAssetURL)
			}
			if rel.ExpectedSHA256 != winHex {
				t.Fatalf("ExpectedSHA256 = %q, want %q", rel.ExpectedSHA256, winHex)
			}
		})
	}
}

func TestReleaseDiscoveryChannelBFallbackAndPinnedVerification(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	origPub := updateReleasePubKeyB64
	updateReleasePubKeyB64 = base64.StdEncoding.EncodeToString(pub)
	t.Cleanup(func() { updateReleasePubKeyB64 = origPub })

	winHex := hex.EncodeToString(func() []byte { s := sha256.Sum256([]byte("win-v0.8.0")); return s[:] }())
	linHex := hex.EncodeToString(func() []byte { s := sha256.Sum256([]byte("lin-v0.8.0")); return s[:] }())
	sumsPayload := []byte(
		winHex + "  iFlyTerm-server-v0.8.0-windows-amd64.zip\n" +
			linHex + "  *iFlyTerm-server-v0.8.0-linux-arm64.tar.gz\n",
	)
	sigPayload := []byte(updateReleaseSignPrefix + base64.StdEncoding.EncodeToString(ed25519.Sign(priv, sumsPayload)) + "\n")

	var channelAHits atomic.Int32
	var channelBHits atomic.Int32
	var apiHits atomic.Int32
	var pinnedSumsHits atomic.Int32
	var pinnedSigHits atomic.Int32

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "api.github.com/"):
			apiHits.Add(1)
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
		case strings.HasSuffix(r.URL.Path, "/releases/latest"):
			channelAHits.Add(1)
			w.WriteHeader(http.StatusBadGateway)
		case strings.HasSuffix(r.URL.Path, "/releases/latest/download/SHA256SUMS.txt"):
			channelBHits.Add(1)
			_, _ = w.Write(sumsPayload)
		case strings.HasSuffix(r.URL.Path, "/releases/download/v0.8.0/SHA256SUMS.txt"):
			pinnedSumsHits.Add(1)
			_, _ = w.Write(sumsPayload)
		case strings.HasSuffix(r.URL.Path, "/releases/download/v0.8.0/SHA256SUMS.txt.sig"):
			pinnedSigHits.Add(1)
			_, _ = w.Write(sigPayload)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := newUpdateHTTPClient(5 * time.Second)
	client.Transport = srv.Client().Transport
	tiers := []updateProxyTier{
		{Prefix: srv.URL + "/", Label: "cf-mock", TrustedForMetadata: true},
	}

	relWin, err := fetchLatestServerReleaseWithClient(context.Background(), client, updateReleaseAPIURL, tiers, "windows", "amd64")
	if err != nil {
		t.Fatalf("Channel B fallback (windows/amd64) failed: %v", err)
	}
	if relWin.VersionTag != "v0.8.0" || relWin.ExpectedSHA256 != winHex {
		t.Fatalf("unexpected windows release: %+v", relWin)
	}
	if relWin.SHA256SigRawURL != "https://github.com/kegechen/iflyterm/releases/download/v0.8.0/SHA256SUMS.txt.sig" {
		t.Fatalf("expected tag-pinned .sig URL, got %q", relWin.SHA256SigRawURL)
	}

	relLin, err := fetchLatestServerReleaseWithClient(context.Background(), client, updateReleaseAPIURL, tiers, "linux", "arm64")
	if err != nil {
		t.Fatalf("Channel B fallback (linux/arm64) failed: %v", err)
	}
	if relLin.VersionTag != "v0.8.0" || relLin.ExpectedSHA256 != linHex {
		t.Fatalf("unexpected linux/arm64 release: %+v", relLin)
	}
	if channelAHits.Load() != 2 || channelBHits.Load() != 2 || pinnedSumsHits.Load() != 2 || pinnedSigHits.Load() != 2 {
		t.Fatalf("unexpected hit counts: A=%d B=%d pinnedSums=%d pinnedSig=%d",
			channelAHits.Load(), channelBHits.Load(), pinnedSumsHits.Load(), pinnedSigHits.Load())
	}
	if apiHits.Load() != 0 {
		t.Fatalf("Channel B succeeded, api.github.com must NOT be called, hits=%d", apiHits.Load())
	}

	// Channel B must still fail closed on tampered Ed25519 signature at Stage 2.
	badSigSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/releases/latest"):
			w.WriteHeader(http.StatusBadGateway)
		case strings.HasSuffix(r.URL.Path, "/SHA256SUMS.txt"):
			_, _ = w.Write(sumsPayload)
		case strings.HasSuffix(r.URL.Path, "/SHA256SUMS.txt.sig"):
			_, _ = w.Write([]byte(updateReleaseSignPrefix + base64.StdEncoding.EncodeToString(make([]byte, ed25519.SignatureSize)) + "\n"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer badSigSrv.Close()
	cBad := newUpdateHTTPClient(5 * time.Second)
	cBad.Transport = badSigSrv.Client().Transport
	if _, err := fetchLatestServerReleaseWithClient(context.Background(), cBad, updateReleaseAPIURL, []updateProxyTier{{Prefix: badSigSrv.URL + "/", Label: "cf", TrustedForMetadata: true}}, "windows", "amd64"); err == nil {
		t.Fatal("expected invalid Ed25519 signature after Channel B discovery to fail closed")
	}
}

func TestReleaseDiscoveryChannelCAndRateLimitSummary(t *testing.T) {
	// 1. Channel A (502) + Channel B (503) + Channel C (403 X-RateLimit-Remaining: 0)
	// must surface rate-limit classification AND preserve prior channel failure summaries.
	rateLimitSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "api.github.com/"):
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
		case strings.HasSuffix(r.URL.Path, "/releases/latest"):
			w.WriteHeader(http.StatusBadGateway)
		case strings.HasSuffix(r.URL.Path, "/releases/latest/download/SHA256SUMS.txt"):
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer rateLimitSrv.Close()

	c1 := newUpdateHTTPClient(5 * time.Second)
	c1.Transport = rateLimitSrv.Client().Transport
	_, err := fetchLatestServerReleaseWithClient(
		context.Background(),
		c1,
		updateReleaseAPIURL,
		[]updateProxyTier{{Prefix: rateLimitSrv.URL + "/", Label: "cf-mock", TrustedForMetadata: true}},
		"windows",
		"amd64",
	)
	if err == nil {
		t.Fatal("expected error when all three channels fail")
	}
	errMsg := err.Error()
	for _, want := range []string{"通道A", "502", "通道B", "503", "通道C", "限流", "403"} {
		if !strings.Contains(errMsg, want) {
			t.Fatalf("expected error summary to contain %q, got: %s", want, errMsg)
		}
	}

	// 2. HTTP 429 on Channel C is also classified as rate-limited.
	tooManySrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "api.github.com/"):
			w.WriteHeader(http.StatusTooManyRequests)
		case strings.HasSuffix(r.URL.Path, "/releases/latest"):
			// Malicious HTTP downgrade Location must be rejected by Channel A and fall through.
			w.Header().Set("Location", "http://github.com/kegechen/iflyterm/releases/tag/v0.8.0")
			w.WriteHeader(http.StatusFound)
		case strings.HasSuffix(r.URL.Path, "/releases/latest/download/SHA256SUMS.txt"):
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer tooManySrv.Close()

	c2 := newUpdateHTTPClient(5 * time.Second)
	c2.Transport = tooManySrv.Client().Transport
	_, err = fetchLatestServerReleaseWithClient(
		context.Background(),
		c2,
		updateReleaseAPIURL,
		[]updateProxyTier{{Prefix: tooManySrv.URL + "/", Label: "cf-mock", TrustedForMetadata: true}},
		"windows",
		"amd64",
	)
	if err == nil {
		t.Fatal("expected error when Channel A rejects HTTP downgrade, Channel B returns 404, Channel C returns 429")
	}
	if !strings.Contains(err.Error(), "非 HTTPS") || !strings.Contains(err.Error(), "限流") || !strings.Contains(err.Error(), "429") {
		t.Fatalf("unexpected error summary: %s", err.Error())
	}

	// 3. Custom httptest apiRawURL with empty Prefix must NOT contact real github.com.
	var customAPIHits atomic.Int32
	customAPISrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		customAPIHits.Add(1)
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer customAPISrv.Close()

	c3 := newUpdateHTTPClient(5 * time.Second)
	c3.Transport = customAPISrv.Client().Transport
	_, err = fetchLatestServerReleaseWithClient(
		context.Background(),
		c3,
		customAPISrv.URL+"/repos/kegechen/iflyterm/releases/latest",
		[]updateProxyTier{{Prefix: "", Label: "direct-mock", TrustedForMetadata: true}},
		"windows",
		"amd64",
	)
	if err == nil {
		t.Fatal("expected custom API 429 to fail")
	}
	if customAPIHits.Load() != 1 {
		t.Fatalf("expected custom API to be hit once without hitting real github.com, hits=%d", customAPIHits.Load())
	}
	if strings.Contains(err.Error(), "通道A") || strings.Contains(err.Error(), "通道B") {
		t.Fatalf("custom apiRawURL without Channel A/B overrides must skip default github.com channels, got: %s", err.Error())
	}

	// 4. Channel A (502) + Channel B (503) -> falls back to Channel C (API JSON) and verifies Ed25519.
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	origPub := updateReleasePubKeyB64
	updateReleasePubKeyB64 = base64.StdEncoding.EncodeToString(pub)
	t.Cleanup(func() { updateReleasePubKeyB64 = origPub })

	winHex := hex.EncodeToString(func() []byte { s := sha256.Sum256([]byte("win-v0.8.1")); return s[:] }())
	sumsPayload := []byte(winHex + "  iFlyTerm-server-v0.8.1-windows-amd64.zip\n")
	sigPayload := []byte(updateReleaseSignPrefix + base64.StdEncoding.EncodeToString(ed25519.Sign(priv, sumsPayload)) + "\n")

	var fallbackAPIHits atomic.Int32
	fallbackCSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "api.github.com/"):
			fallbackAPIHits.Add(1)
			_, _ = w.Write([]byte(`{
				"tag_name": "v0.8.1",
				"assets": [
					{"name":"iFlyTerm-server-v0.8.1-windows-amd64.zip","browser_download_url":"https://github.com/kegechen/iflyterm/releases/download/v0.8.1/iFlyTerm-server-v0.8.1-windows-amd64.zip","size":100},
					{"name":"SHA256SUMS.txt","browser_download_url":"https://github.com/kegechen/iflyterm/releases/download/v0.8.1/SHA256SUMS.txt","size":120},
					{"name":"SHA256SUMS.txt.sig","browser_download_url":"https://github.com/kegechen/iflyterm/releases/download/v0.8.1/SHA256SUMS.txt.sig","size":110}
				]
			}`))
		case strings.HasSuffix(r.URL.Path, "/releases/latest"):
			w.WriteHeader(http.StatusBadGateway)
		case strings.HasSuffix(r.URL.Path, "/releases/latest/download/SHA256SUMS.txt"):
			w.WriteHeader(http.StatusServiceUnavailable)
		case strings.HasSuffix(r.URL.Path, "/releases/download/v0.8.1/SHA256SUMS.txt"):
			_, _ = w.Write(sumsPayload)
		case strings.HasSuffix(r.URL.Path, "/releases/download/v0.8.1/SHA256SUMS.txt.sig"):
			_, _ = w.Write(sigPayload)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer fallbackCSrv.Close()

	c4 := newUpdateHTTPClient(5 * time.Second)
	c4.Transport = fallbackCSrv.Client().Transport
	relC, err := fetchLatestServerReleaseWithClient(
		context.Background(),
		c4,
		updateReleaseAPIURL,
		[]updateProxyTier{{Prefix: fallbackCSrv.URL + "/", Label: "cf-mock", TrustedForMetadata: true}},
		"windows",
		"amd64",
	)
	if err != nil {
		t.Fatalf("Channel C fallback failed: %v", err)
	}
	if fallbackAPIHits.Load() != 1 || relC.VersionTag != "v0.8.1" || relC.ExpectedSHA256 != winHex {
		t.Fatalf("unexpected Channel C result: hits=%d rel=%+v", fallbackAPIHits.Load(), relC)
	}
}

func TestDownloadArchiveLowSpeedStallAndHeaderFailover(t *testing.T) {
	origHeaderFallback := downloadHeaderTimeoutFallback
	origHeaderFinal := downloadHeaderTimeoutFinal
	origLowSpeedWin := downloadLowSpeedWindow
	origCheckInterval := downloadCheckInterval
	origMinSpeed := downloadMinSpeedBps
	origStallFallback := downloadStallTimeoutFallback
	origStallFinal := downloadStallTimeoutFinal
	origMaxTier := downloadMaxTierDuration
	origMaxFinal := downloadMaxFinalTierDuration
	t.Cleanup(func() {
		downloadHeaderTimeoutFallback = origHeaderFallback
		downloadHeaderTimeoutFinal = origHeaderFinal
		downloadLowSpeedWindow = origLowSpeedWin
		downloadCheckInterval = origCheckInterval
		downloadMinSpeedBps = origMinSpeed
		downloadStallTimeoutFallback = origStallFallback
		downloadStallTimeoutFinal = origStallFinal
		downloadMaxTierDuration = origMaxTier
		downloadMaxFinalTierDuration = origMaxFinal
	})

	downloadHeaderTimeoutFallback = 180 * time.Millisecond
	downloadHeaderTimeoutFinal = 500 * time.Millisecond
	downloadLowSpeedWindow = 280 * time.Millisecond
	downloadCheckInterval = 25 * time.Millisecond
	downloadMinSpeedBps = 24 * 1024
	downloadStallTimeoutFallback = 180 * time.Millisecond
	downloadStallTimeoutFinal = 500 * time.Millisecond
	downloadMaxTierDuration = 5 * time.Second
	downloadMaxFinalTierDuration = 5 * time.Second

	goodPayload := []byte(strings.Repeat("IFLYTERM-GOOD-ARCHIVE-PAYLOAD-0123456789", 64))
	goodSum := sha256.Sum256(goodPayload)
	goodHex := hex.EncodeToString(goodSum[:])
	rel := &releaseAssetInfo{
		VersionTag:     "v0.9.0",
		AssetName:      "iFlyTerm-server-v0.9.0-windows-amd64.zip",
		AssetRawURL:    "https://github.com/kegechen/iflyterm/releases/download/v0.9.0/iFlyTerm-server-v0.9.0-windows-amd64.zip",
		ExpectedSHA256: goodHex,
	}

	var fastHits atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher, _ := w.(http.Flusher)
		switch {
		case strings.HasPrefix(r.URL.Path, "/slow/"):
			// Trickle 64 bytes every 40ms (~1.6 KB/s, well below 24 KB/s) without stalling.
			w.WriteHeader(http.StatusOK)
			chunk := make([]byte, 64)
			for i := 0; i < 60; i++ {
				select {
				case <-r.Context().Done():
					return
				default:
				}
				if _, err := w.Write(chunk); err != nil {
					return
				}
				if flusher != nil {
					flusher.Flush()
				}
				select {
				case <-r.Context().Done():
					return
				case <-time.After(40 * time.Millisecond):
				}
			}
		case strings.HasPrefix(r.URL.Path, "/stall/"):
			// Write an initial 8 KiB burst (above the low-speed window threshold) then stall indefinitely.
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(make([]byte, 8*1024))
			if flusher != nil {
				flusher.Flush()
			}
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
		case strings.HasPrefix(r.URL.Path, "/hang-header/"):
			// Block before writing any response headers until canceled.
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
		case strings.HasPrefix(r.URL.Path, "/slow-final/"):
			// Slowly send the full valid payload (~300ms total, <24 KB/s) without hitting stall limit.
			w.WriteHeader(http.StatusOK)
			step := len(goodPayload) / 6
			if step < 1 {
				step = 1
			}
			for off := 0; off < len(goodPayload); off += step {
				end := off + step
				if end > len(goodPayload) {
					end = len(goodPayload)
				}
				if _, err := w.Write(goodPayload[off:end]); err != nil {
					return
				}
				if flusher != nil {
					flusher.Flush()
				}
				if end < len(goodPayload) {
					select {
					case <-r.Context().Done():
						return
					case <-time.After(55 * time.Millisecond):
					}
				}
			}
		case strings.HasPrefix(r.URL.Path, "/fast/"):
			fastHits.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(goodPayload)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	makeClient := func() *http.Client {
		c := newUpdateDownloadHTTPClient()
		c.Transport = srv.Client().Transport
		return c
	}

	t.Run("low_speed_trickle_fails_over_to_fast_tier", func(t *testing.T) {
		var msgs []string
		dest := filepath.Join(t.TempDir(), "lowspeed.zip")
		tiers := []updateProxyTier{
			{Prefix: srv.URL + "/slow/", Label: "slow-cf"},
			{Prefix: srv.URL + "/fast/", Label: "fast-proxy"},
		}
		start := time.Now()
		via, err := downloadAndVerifyArchiveWithClient(context.Background(), makeClient(), rel, tiers, dest, func(m string) {
			msgs = append(msgs, m)
		})
		if err != nil {
			t.Fatalf("expected failover to fast-proxy, got err=%v", err)
		}
		if via != "fast-proxy" {
			t.Fatalf("expected via=fast-proxy, got %q", via)
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("low-speed failover took too long: %v", elapsed)
		}
		joined := strings.Join(msgs, "\n")
		if !strings.Contains(joined, "下载速度过慢") {
			t.Fatalf("expected progress message to mention low speed, got:\n%s", joined)
		}
	})

	t.Run("zero_progress_stall_fails_over_to_fast_tier", func(t *testing.T) {
		var msgs []string
		dest := filepath.Join(t.TempDir(), "stall.zip")
		tiers := []updateProxyTier{
			{Prefix: srv.URL + "/stall/", Label: "stall-cf"},
			{Prefix: srv.URL + "/fast/", Label: "fast-proxy"},
		}
		via, err := downloadAndVerifyArchiveWithClient(context.Background(), makeClient(), rel, tiers, dest, func(m string) {
			msgs = append(msgs, m)
		})
		if err != nil {
			t.Fatalf("expected stall failover to succeed, got err=%v", err)
		}
		if via != "fast-proxy" {
			t.Fatalf("expected via=fast-proxy, got %q", via)
		}
		joined := strings.Join(msgs, "\n")
		if !strings.Contains(joined, "下载停滞") {
			t.Fatalf("expected progress message to mention stall, got:\n%s", joined)
		}
	})

	t.Run("header_timeout_fails_over_to_fast_tier", func(t *testing.T) {
		var msgs []string
		dest := filepath.Join(t.TempDir(), "header.zip")
		tiers := []updateProxyTier{
			{Prefix: srv.URL + "/hang-header/", Label: "hang-cf"},
			{Prefix: srv.URL + "/fast/", Label: "fast-proxy"},
		}
		via, err := downloadAndVerifyArchiveWithClient(context.Background(), makeClient(), rel, tiers, dest, func(m string) {
			msgs = append(msgs, m)
		})
		if err != nil {
			t.Fatalf("expected header-timeout failover to succeed, got err=%v", err)
		}
		if via != "fast-proxy" {
			t.Fatalf("expected via=fast-proxy, got %q", via)
		}
		joined := strings.Join(msgs, "\n")
		if !strings.Contains(joined, "响应头超时") {
			t.Fatalf("expected progress message to mention header timeout, got:\n%s", joined)
		}
	})

	t.Run("final_tier_slow_but_progressing_completes", func(t *testing.T) {
		dest := filepath.Join(t.TempDir(), "slow-final.zip")
		tiers := []updateProxyTier{
			{Prefix: srv.URL + "/slow-final/", Label: "only-tier"},
		}
		via, err := downloadAndVerifyArchiveWithClient(context.Background(), makeClient(), rel, tiers, dest, nil)
		if err != nil {
			t.Fatalf("expected final slow-but-progressing tier to succeed, got err=%v", err)
		}
		if via != "only-tier" {
			t.Fatalf("expected via=only-tier, got %q", via)
		}
	})

	t.Run("canceled_outer_context_stops_remaining_tiers", func(t *testing.T) {
		beforeHits := fastHits.Load()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		dest := filepath.Join(t.TempDir(), "canceled.zip")
		tiers := []updateProxyTier{
			{Prefix: srv.URL + "/fast/", Label: "fast-1"},
			{Prefix: srv.URL + "/fast/", Label: "fast-2"},
		}
		if _, err := downloadAndVerifyArchiveWithClient(ctx, makeClient(), rel, tiers, dest, nil); err == nil {
			t.Fatalf("expected error on canceled context")
		}
		if fastHits.Load() != beforeHits {
			t.Fatalf("expected 0 tier requests on pre-canceled context, got %d", fastHits.Load()-beforeHits)
		}
	})
}

func TestStaleWebDaemonVersionAndSync(t *testing.T) {
	t.Run("isWebDaemonVersionStale", func(t *testing.T) {
		cases := []struct {
			running string
			binary  string
			want    bool
		}{
			{"v0.5.3", "v1.0.1", true},
			{"", "v1.0.1", true},
			{"dev", "v1.0.1", true},
			{"dev-5170008", "v1.0.1", true},
			{"0.8.0-dev", "v0.8.0", true},
			{"v1.0.1-rc.1", "v1.0.1", true},
			{"v1.0.1-voice", "v1.0.1", true},
			{"v1.0.1", "v1.0.1", false},
			{"1.0.1", "v1.0.1", false},
			{"v1.0.1-voice", "v1.0.1-voice", false},
			{"v0.8.0", "0.8.0-dev", false},
			{"v1.0.1", "v1.0.1-voice", false},
			{"v1.0.2", "v1.0.1", false},
			{"v0.5.3", "dev", false},
			{"v0.5.3", "dev-5170008", false},
			{"", "custom", false},
			{"dev", "nightly", false},
			{"v0.5.3", "", false},
		}
		for _, tc := range cases {
			if got := isWebDaemonVersionStale(tc.running, tc.binary); got != tc.want {
				t.Fatalf("isWebDaemonVersionStale(%q, %q) = %v, want %v", tc.running, tc.binary, got, tc.want)
			}
		}
	})

	t.Run("shouldRestartWebDaemonOnAutoApply", func(t *testing.T) {
		for _, skip := range []string{"web", "WEB", "web-daemon", "caddy"} {
			if shouldRestartWebDaemonOnAutoApply(skip) {
				t.Fatalf("expected %q to skip auto-apply web restart", skip)
			}
		}
		for _, allow := range []string{"run", "list", "relay", "pair", "url"} {
			if !shouldRestartWebDaemonOnAutoApply(allow) {
				t.Fatalf("expected %q to allow auto-apply web restart", allow)
			}
		}
	})

	t.Run("readRunningWebDaemonInfo_parses_version", func(t *testing.T) {
		tmp := t.TempDir()
		t.Setenv("IFLYTERM_STATE_DIR", tmp)
		pid := uint32(os.Getpid())
		origCmdArgsFn := webDaemonQueryCmdArgsFn
		webDaemonQueryCmdArgsFn = func(p uint32) ([]string, bool) {
			if p == pid {
				return []string{"iflyterm.exe", "web", "--port", "7681"}, true
			}
			return nil, true
		}
		defer func() { webDaemonQueryCmdArgsFn = origCmdArgsFn }()
		raw, _ := json.Marshal(map[string]any{
			"pid":     pid,
			"port":    7681,
			"version": "v0.5.3",
		})
		if err := os.WriteFile(filepath.Join(tmp, "web.json"), raw, 0600); err != nil {
			t.Fatalf("write web.json: %v", err)
		}
		info, alive := readRunningWebDaemonInfo()
		if !alive || info.PID != pid || info.Version != "v0.5.3" {
			t.Fatalf("unexpected readRunningWebDaemonInfo: alive=%v info=%+v", alive, info)
		}
		if !isWebDaemonVersionStale(info.Version, "v1.0.1") {
			t.Fatalf("expected v0.5.3 daemon stale against v1.0.1 binary")
		}
	})

	t.Run("syncStaleWebDaemonIfNeeded_skips_up_to_date_and_self", func(t *testing.T) {
		restarted := false
		deps := staleWebDaemonDeps{
			selfPID: 999,
			readInfo: func() (savedWebDaemonInfo, bool) {
				return savedWebDaemonInfo{PID: 100, Version: "v1.0.1"}, true
			},
			restart: func(string, io.Writer) (bool, bool, savedWebDaemonInfo, bool) {
				restarted = true
				return true, true, savedWebDaemonInfo{}, false
			},
		}
		res := syncStaleWebDaemonIfNeeded("/bin/iflyterm", "v1.0.1", &bytes.Buffer{}, deps)
		if res.attempted || restarted {
			t.Fatalf("up-to-date daemon must not restart: %+v", res)
		}

		deps.readInfo = func() (savedWebDaemonInfo, bool) {
			return savedWebDaemonInfo{PID: 999, Version: "v0.5.3"}, true
		}
		res = syncStaleWebDaemonIfNeeded("/bin/iflyterm", "v1.0.1", &bytes.Buffer{}, deps)
		if res.attempted || restarted {
			t.Fatalf("self PID must not restart: %+v", res)
		}
	})

	t.Run("syncStaleWebDaemonIfNeeded_restarts_stale_to_new_pid", func(t *testing.T) {
		curPID := uint32(100)
		curVer := "v0.5.3"
		var buf bytes.Buffer
		deps := staleWebDaemonDeps{
			selfPID: 999,
			readInfo: func() (savedWebDaemonInfo, bool) {
				return savedWebDaemonInfo{PID: curPID, Version: curVer}, true
			},
			restart: func(_ string, out io.Writer) (bool, bool, savedWebDaemonInfo, bool) {
				prev := savedWebDaemonInfo{PID: curPID, Version: curVer}
				curPID = 200
				curVer = "v1.0.1"
				_, _ = io.WriteString(out, "restarted\n")
				return true, true, prev, true
			},
		}
		res := syncStaleWebDaemonIfNeeded("/bin/iflyterm", "v1.0.1", &buf, deps)
		if !res.attempted || !res.succeeded || res.rolledBack || res.prevVersion != "v0.5.3" {
			t.Fatalf("expected stale daemon sync success, got %+v", res)
		}
		if !strings.Contains(buf.String(), "v0.5.3") || !strings.Contains(buf.String(), "v1.0.1") {
			t.Fatalf("expected progress log on provided writer, got %q", buf.String())
		}
	})

	t.Run("syncStaleWebDaemonIfNeeded_not_attempted_when_exited_before_restart", func(t *testing.T) {
		deps := staleWebDaemonDeps{
			selfPID: 999,
			readInfo: func() (savedWebDaemonInfo, bool) {
				return savedWebDaemonInfo{PID: 100, Version: "v0.5.3"}, true
			},
			restart: func(string, io.Writer) (bool, bool, savedWebDaemonInfo, bool) {
				return false, false, savedWebDaemonInfo{}, false
			},
		}
		res := syncStaleWebDaemonIfNeeded("/bin/iflyterm", "v1.0.1", &bytes.Buffer{}, deps)
		if res.attempted || res.succeeded {
			t.Fatalf("expected attempted=false when daemon exited before restart, got %+v", res)
		}
	})

	t.Run("syncStaleWebDaemonIfNeeded_fails_when_old_pid_stuck_or_new_died_or_still_stale", func(t *testing.T) {
		// 1. Old PID stuck
		deps := staleWebDaemonDeps{
			selfPID: 999,
			readInfo: func() (savedWebDaemonInfo, bool) {
				return savedWebDaemonInfo{PID: 100, Version: "v0.5.3"}, true
			},
			restart: func(string, io.Writer) (bool, bool, savedWebDaemonInfo, bool) {
				return true, true, savedWebDaemonInfo{PID: 100, Version: "v0.5.3"}, false
			},
		}
		res := syncStaleWebDaemonIfNeeded("/bin/iflyterm", "v1.0.1", &bytes.Buffer{}, deps)
		if !res.attempted || res.succeeded || res.errMsg == "" {
			t.Fatalf("expected failure when old PID never exited, got %+v", res)
		}

		// 2. New daemon died immediately after restart (!stillAlive)
		alive := true
		deps.readInfo = func() (savedWebDaemonInfo, bool) {
			if !alive {
				return savedWebDaemonInfo{}, false
			}
			return savedWebDaemonInfo{PID: 100, Version: "v0.5.3"}, true
		}
		deps.restart = func(string, io.Writer) (bool, bool, savedWebDaemonInfo, bool) {
			alive = false
			return true, true, savedWebDaemonInfo{PID: 100, Version: "v0.5.3"}, true
		}
		res = syncStaleWebDaemonIfNeeded("/bin/iflyterm", "v1.0.1", &bytes.Buffer{}, deps)
		if !res.attempted || res.succeeded || res.errMsg == "" {
			t.Fatalf("expected failure when restarted daemon is not alive, got %+v", res)
		}

		// 3. New PID came up but service unit pointed to old binary (still v0.5.3)
		curPID := uint32(100)
		deps.readInfo = func() (savedWebDaemonInfo, bool) {
			return savedWebDaemonInfo{PID: curPID, Version: "v0.5.3"}, true
		}
		deps.restart = func(string, io.Writer) (bool, bool, savedWebDaemonInfo, bool) {
			prev := savedWebDaemonInfo{PID: curPID, Version: "v0.5.3"}
			curPID = 201
			return true, true, prev, true
		}
		res = syncStaleWebDaemonIfNeeded("/bin/iflyterm", "v1.0.1", &bytes.Buffer{}, deps)
		if !res.attempted || res.succeeded || !strings.Contains(res.errMsg, "v0.5.3") {
			t.Fatalf("expected stale-version failure when service unit launches old binary, got %+v", res)
		}
	})

	t.Run("syncStaleWebDaemonIfNeeded_does_not_rollback_or_freeze_when_disallowed", func(t *testing.T) {
		rollbackCalled := false
		deps := staleWebDaemonDeps{
			selfPID:       999,
			allowRollback: false,
			readInfo: func() (savedWebDaemonInfo, bool) {
				return savedWebDaemonInfo{PID: 100, Version: "v0.5.3"}, true
			},
			restart: func(string, io.Writer) (bool, bool, savedWebDaemonInfo, bool) {
				return true, false, savedWebDaemonInfo{PID: 100, Version: "v0.5.3"}, true
			},
			rollback: func(string, string, string) (string, error) {
				rollbackCalled = true
				return "v0.5.3", nil
			},
		}
		res := syncStaleWebDaemonIfNeeded("/bin/iflyterm", "v1.0.1", &bytes.Buffer{}, deps)
		if !res.attempted || res.succeeded || res.rolledBack || rollbackCalled || res.errMsg == "" {
			t.Fatalf("expected failure without rollback/freeze when allowRollback=false, got %+v rollbackCalled=%v", res, rollbackCalled)
		}
	})

	t.Run("syncStaleWebDaemonIfNeeded_rolls_back_on_start_failure_when_allowed", func(t *testing.T) {
		fallbackCalled := false
		deps := staleWebDaemonDeps{
			selfPID:       999,
			allowRollback: true,
			readInfo: func() (savedWebDaemonInfo, bool) {
				return savedWebDaemonInfo{PID: 100, Version: "v0.5.3"}, true
			},
			restart: func(string, io.Writer) (bool, bool, savedWebDaemonInfo, bool) {
				return true, false, savedWebDaemonInfo{PID: 100, Version: "v0.5.3"}, true
			},
			rollback: func(_, badVer, _ string) (string, error) {
				if badVer != "v1.0.1" {
					t.Fatalf("expected rollback of v1.0.1, got %q", badVer)
				}
				return "v0.5.3", nil
			},
			restartAfter: func(_ string, prev savedWebDaemonInfo, managed bool, _ io.Writer) {
				if prev.PID != 100 || !managed {
					t.Fatalf("unexpected fallback args: prev=%+v managed=%v", prev, managed)
				}
				fallbackCalled = true
			},
		}
		res := syncStaleWebDaemonIfNeeded("/bin/iflyterm", "v1.0.1", &bytes.Buffer{}, deps)
		if !res.attempted || res.succeeded || !res.rolledBack || !fallbackCalled {
			t.Fatalf("expected rollback + fallback restore, got %+v fallback=%v", res, fallbackCalled)
		}
	})

	t.Run("syncStaleWebDaemonIfNeeded_reports_error_when_rollback_unavailable", func(t *testing.T) {
		deps := staleWebDaemonDeps{
			selfPID:       999,
			allowRollback: true,
			readInfo: func() (savedWebDaemonInfo, bool) {
				return savedWebDaemonInfo{PID: 100, Version: "v0.5.3"}, true
			},
			restart: func(string, io.Writer) (bool, bool, savedWebDaemonInfo, bool) {
				return true, false, savedWebDaemonInfo{PID: 100, Version: "v0.5.3"}, false
			},
			rollback: func(string, string, string) (string, error) {
				return "", errors.New("no LKG")
			},
		}
		res := syncStaleWebDaemonIfNeeded("/bin/iflyterm", "v1.0.1", &bytes.Buffer{}, deps)
		if !res.attempted || res.succeeded || res.rolledBack || !strings.Contains(res.errMsg, "no LKG") {
			t.Fatalf("expected failure without rollback, got %+v", res)
		}
	})

	t.Run("hasActivePendingTrialWithLKG_false_without_trial_or_lkg", func(t *testing.T) {
		tmp := t.TempDir()
		t.Setenv("IFLYTERM_STATE_DIR", tmp)
		if hasActivePendingTrialWithLKG("v1.0.1") {
			t.Fatalf("expected false when no guard state / LKG exists")
		}
	})
}

func TestSwapTempBinaryOverTargetWindowsBackoffAndCopyFallback(t *testing.T) {
	// 1. Verify production Windows rename backoff window totals 5 seconds with monotonic growth.
	var total time.Duration
	for i, d := range windowsRenameRetryDelays {
		total += d
		if i > 0 && d < windowsRenameRetryDelays[i-1] {
			t.Fatalf("expected monotonic exponential backoff, got %v", windowsRenameRetryDelays)
		}
	}
	if total != 5*time.Second {
		t.Fatalf("expected 5s total Windows rename backoff window, got %v", total)
	}

	// 2. Simulate Defender locking tmpPath->targetExe AND locking rollback backupPath->targetExe;
	// copyFileSync MUST restore targetExe so the executable never disappears from disk.
	tmpDir := t.TempDir()
	targetExe := filepath.Join(tmpDir, "iflyterm.exe")
	tmpPath := filepath.Join(tmpDir, ".iflyterm-upd-new.tmp.exe")
	origBytes := []byte("original-lkg-iflyterm-binary-bytes")
	newBytes := []byte("new-iflyterm-binary-bytes")
	if err := os.WriteFile(targetExe, origBytes, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tmpPath, newBytes, 0755); err != nil {
		t.Fatal(err)
	}

	origDelays := windowsRenameRetryDelays
	origRename := renameFileFn
	windowsRenameRetryDelays = []time.Duration{time.Millisecond, 2 * time.Millisecond}
	var swapAttempts, rollbackAttempts atomic.Int32
	renameFileFn = func(oldPath, newPath string) error {
		// Allow targetExe -> backupPath rename to succeed.
		if oldPath == targetExe {
			return os.Rename(oldPath, newPath)
		}
		// Simulate Defender lock on tmpPath -> targetExe.
		if oldPath == tmpPath && newPath == targetExe {
			swapAttempts.Add(1)
			return errors.New("simulated defender lock on tmp swap")
		}
		// Simulate Defender lock on backupPath -> targetExe rollback rename.
		if strings.HasPrefix(oldPath, targetExe+".old.") && newPath == targetExe {
			rollbackAttempts.Add(1)
			return errors.New("simulated defender lock on backup rollback rename")
		}
		return os.Rename(oldPath, newPath)
	}
	defer func() {
		windowsRenameRetryDelays = origDelays
		renameFileFn = origRename
	}()

	err := swapTempBinaryOverTargetWindows(tmpPath, targetExe)
	if err == nil || !strings.Contains(err.Error(), "copyFileSync") {
		t.Fatalf("expected copyFileSync fallback error message, got: %v", err)
	}
	if swapAttempts.Load() != 3 || rollbackAttempts.Load() != 3 {
		t.Fatalf("expected retry loops (3 attempts each), got swap=%d rollback=%d", swapAttempts.Load(), rollbackAttempts.Load())
	}
	got, rerr := os.ReadFile(targetExe)
	if rerr != nil {
		t.Fatalf("targetExe vanished after failed swap! read err=%v", rerr)
	}
	if !bytes.Equal(got, origBytes) {
		t.Fatalf("targetExe content corrupted after copyFileSync rollback: got %q, want %q", string(got), string(origBytes))
	}

	// 3. P1-2: copyFileSyncOnce rejects empty source file without leaving a 0-byte/truncated target.
	emptySrc := filepath.Join(tmpDir, "empty.bin")
	badDst := filepath.Join(tmpDir, "bad-dst.exe")
	if err := os.WriteFile(emptySrc, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := copyFileSyncOnce(emptySrc, badDst); err == nil {
		t.Fatal("expected copyFileSyncOnce to reject 0-byte source file")
	}
	if _, statErr := os.Stat(badDst); !os.IsNotExist(statErr) {
		t.Fatalf("expected failed copyFileSyncOnce to leave no target file behind, statErr=%v", statErr)
	}
}

func TestWebDaemonPIDIdentityAndStopProtection(t *testing.T) {
	// 1. Command-line classification strictly accepts web/web-daemon and rejects run/mcp/unrelated.
	goodCmds := [][]string{
		{"C:\\Users\\demo\\AppData\\Local\\iFlyTerm\\iflyterm.exe", "web", "--port", "7681"},
		{"/usr/local/bin/wt-mirror", "web-daemon", "start", "--port", "7681"},
		{"iflyterm", "--flag", "web"},
	}
	for _, args := range goodCmds {
		if !isWebDaemonCommandArgs(args) {
			t.Fatalf("expected web daemon args %v to be accepted", args)
		}
	}
	badCmds := [][]string{
		nil,
		{"iflyterm.exe"},
		{"wt-mirror.exe", "web-daemon"},
		{"wt-mirror.exe", "web-daemon", "stop"},
		{"wt-mirror.exe", "web-daemon", "status"},
		{"wt-mirror.exe", "run", "pwsh.exe"},
		{"wt-mirror.exe", "run", "--", "echo", "web"},
		{"iflyterm.exe", "mcp"},
		{"iflyterm.exe", "mcp-diag"},
		{"C:\\Windows\\System32\\notepad.exe", "web"},
		{"python.exe", "web", "--port", "7681"},
	}
	for _, args := range badCmds {
		if isWebDaemonCommandArgs(args) {
			t.Fatalf("expected non-web args %v to be strictly rejected", args)
		}
	}

	origAlive := webDaemonIsAliveFn
	origStart := webDaemonQueryStartFn
	origArgs := webDaemonQueryCmdArgsFn
	origTerm := webDaemonTerminateFn
	origShut := webDaemonCallShutdownFn
	origGrace := webDaemonStopGracefulWaitMax
	origKillWait := webDaemonStopKillWaitMax
	origDirect := webDaemonRestartDirectFn
	defer func() {
		webDaemonIsAliveFn = origAlive
		webDaemonQueryStartFn = origStart
		webDaemonQueryCmdArgsFn = origArgs
		webDaemonTerminateFn = origTerm
		webDaemonCallShutdownFn = origShut
		webDaemonStopGracefulWaitMax = origGrace
		webDaemonStopKillWaitMax = origKillWait
		webDaemonRestartDirectFn = origDirect
	}()
	webDaemonStopGracefulWaitMax = 50 * time.Millisecond
	webDaemonStopKillWaitMax = 50 * time.Millisecond

	// 2. PID reused by `wt-mirror run`: readRunningWebDaemonInfo returns false and stopRunningWebDaemon MUST NOT kill it!
	tmp := t.TempDir()
	t.Setenv("IFLYTERM_STATE_DIR", tmp)
	recycledPID := uint32(42424)
	t0 := time.Now().Add(-10 * time.Minute).UTC()
	var termCalled atomic.Int32
	webDaemonIsAliveFn = func(pid uint32) bool { return pid == recycledPID }
	webDaemonQueryStartFn = func(pid uint32) time.Time { return t0 }
	webDaemonQueryCmdArgsFn = func(pid uint32) ([]string, bool) {
		return []string{"wt-mirror.exe", "run", "pwsh.exe"}, true
	}
	webDaemonTerminateFn = func(pid uint32) error {
		termCalled.Add(1)
		return nil
	}
	webDaemonCallShutdownFn = func() error { return errors.New("shutdown failed") }

	raw, _ := json.Marshal(savedWebDaemonInfo{
		PID:           recycledPID,
		Port:          7681,
		Version:       "v1.0.0",
		ProcStartNano: t0.UnixNano(),
		Role:          "web-daemon",
	})
	if err := os.WriteFile(filepath.Join(tmp, "web.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	if _, alive := readRunningWebDaemonInfo(); alive {
		t.Fatal("readRunningWebDaemonInfo must reject PID belonging to wt-mirror run")
	}
	if err := stopRunningWebDaemon(savedWebDaemonInfo{PID: recycledPID, ProcStartNano: t0.UnixNano(), Role: "web-daemon"}); err == nil {
		t.Fatal("stopRunningWebDaemon must return error when PID belongs to wt-mirror run")
	}
	if termCalled.Load() != 0 {
		t.Fatalf("stopRunningWebDaemon MUST NOT terminate wt-mirror run, termCalled=%d", termCalled.Load())
	}

	// 3. PID reused by another web process with mismatched proc_start_nano: MUST refuse to kill!
	webDaemonQueryCmdArgsFn = func(pid uint32) ([]string, bool) {
		return []string{"iflyterm.exe", "web", "--port", "7681"}, true
	}
	webDaemonQueryStartFn = func(pid uint32) time.Time { return t0.Add(30 * time.Second) }
	if _, alive := readRunningWebDaemonInfo(); alive {
		t.Fatal("readRunningWebDaemonInfo must reject mismatched proc_start_nano")
	}
	if err := stopRunningWebDaemon(savedWebDaemonInfo{PID: recycledPID, ProcStartNano: t0.UnixNano(), Role: "web-daemon"}); err == nil {
		t.Fatal("stopRunningWebDaemon must reject mismatched proc_start_nano")
	}
	if termCalled.Load() != 0 {
		t.Fatalf("stopRunningWebDaemon MUST NOT terminate mismatched start time, termCalled=%d", termCalled.Load())
	}

	// 4. Backward compatibility: legacy web.json without proc_start_nano/role still works if cmdline matches web.
	webDaemonQueryStartFn = func(pid uint32) time.Time { return t0 }
	legacyRaw, _ := json.Marshal(map[string]any{"pid": recycledPID, "port": 7681, "version": "v1.0.0"})
	if err := os.WriteFile(filepath.Join(tmp, "web.json"), legacyRaw, 0600); err != nil {
		t.Fatal(err)
	}
	if info, alive := readRunningWebDaemonInfo(); !alive || info.PID != recycledPID {
		t.Fatalf("legacy web.json without proc_start_nano/role must remain compatible, alive=%v info=%+v", alive, info)
	}

	// 5. stopRunningWebDaemon failure MUST set stopFailed=true & startedOK=false, and syncStaleWebDaemonIfNeeded
	// MUST NOT freeze/rollback the never-launched new version!
	webDaemonRestartDirectFn = func(uint32, string) (bool, string) { return false, "" }
	webDaemonTerminateFn = func(pid uint32) error {
		termCalled.Add(1)
		return errors.New("access denied")
	}
	outcome := restartWebDaemonForVersionWithStatus("C:\\iflyterm.exe", "v1.2.0", &bytes.Buffer{})
	if !outcome.wasRunning || outcome.startedOK || !outcome.stopFailed || outcome.prevInfo.PID != recycledPID {
		t.Fatalf("stop failure MUST return wasRunning=true, startedOK=false, stopFailed=true; got %+v", outcome)
	}
	rollbackCalled := false
	syncRes := syncStaleWebDaemonIfNeeded("C:\\iflyterm.exe", "v1.2.0", &bytes.Buffer{}, staleWebDaemonDeps{
		selfPID:       999,
		allowRollback: true,
		readInfo: func() (savedWebDaemonInfo, bool) {
			return savedWebDaemonInfo{PID: recycledPID, Version: "v1.0.0"}, true
		},
		restartDetailed: func(string, string, io.Writer) webDaemonRestartOutcome {
			return outcome
		},
		rollback: func(string, string, string) (string, error) {
			rollbackCalled = true
			return "v1.0.0", nil
		},
	})
	if !syncRes.attempted || syncRes.succeeded || syncRes.rolledBack || !syncRes.stopFailed || rollbackCalled {
		t.Fatalf("stop failure MUST NOT freeze/rollback new version: res=%+v rollbackCalled=%v", syncRes, rollbackCalled)
	}
}

func TestIsWebDaemonCommandArgsFlagParsing(t *testing.T) {
	accepted := [][]string{
		{"C:\\Users\\demo\\AppData\\Local\\iFlyTerm\\iflyterm.exe", "web", "--port", "7681"},
		{"iflyterm.exe", "-p", "7681", "web"},
		{"iflyterm.exe", "--bind", "127.0.0.1", "--port=7681", "web"},
		{"wt-mirror.exe", "web-daemon", "start", "--port", "7681"},
		{"wt-mirror.exe", "web-daemon", "--port", "7681", "start"},
		{"wt-mirror.exe", "web-daemon", "--port=7681", "--bind", "0.0.0.0", "start"},
		{"wt-mirror.exe", "--config", "C:\\cfg\\my.json", "web-daemon", "-p", "7681", "start"},
	}
	for _, args := range accepted {
		if !isWebDaemonCommandArgs(args) {
			t.Fatalf("expected web daemon command %v to be accepted", args)
		}
	}

	rejected := [][]string{
		{"wt-mirror.exe", "--title", "web", "run", "pwsh.exe"},
		{"wt-mirror.exe", "-t", "web", "run"},
		{"iflyterm.exe", "--config", "web", "mcp"},
		{"iflyterm.exe", "--port", "7681", "run", "--", "echo", "web"},
		{"iflyterm.exe", "--", "web"},
		{"wt-mirror.exe", "web-daemon", "--port", "7681", "stop"},
		{"wt-mirror.exe", "web-daemon", "--port", "7681", "status"},
		{"wt-mirror.exe", "web-daemon", "--port", "7681"},
		{"wt-mirror.exe", "run", "web-daemon", "start"},
		{"notepad.exe", "web-daemon", "start"},
	}
	for _, args := range rejected {
		if isWebDaemonCommandArgs(args) {
			t.Fatalf("expected non-web command %v to be strictly rejected", args)
		}
	}
}

func TestWaitForNewWebDaemonVersionAndHealthStability(t *testing.T) {
	if webDaemonStartTimeout != 15*time.Second {
		t.Fatalf("expected default webDaemonStartTimeout=15s, got %v", webDaemonStartTimeout)
	}

	tmp := t.TempDir()
	t.Setenv("IFLYTERM_STATE_DIR", tmp)

	origAlive := webDaemonIsAliveFn
	origArgs := webDaemonQueryCmdArgsFn
	origProbe := webDaemonHealthProbeFn
	origPoll := webDaemonPollInterval
	origInterval := webDaemonHealthInterval
	origWindow := webDaemonHealthWindow
	defer func() {
		webDaemonIsAliveFn = origAlive
		webDaemonQueryCmdArgsFn = origArgs
		webDaemonHealthProbeFn = origProbe
		webDaemonPollInterval = origPoll
		webDaemonHealthInterval = origInterval
		webDaemonHealthWindow = origWindow
	}()
	webDaemonPollInterval = 10 * time.Millisecond
	webDaemonHealthInterval = 20 * time.Millisecond
	webDaemonHealthWindow = 40 * time.Millisecond

	newPID := uint32(55555)
	webDaemonIsAliveFn = func(pid uint32) bool { return pid == newPID }
	webDaemonQueryCmdArgsFn = func(pid uint32) ([]string, bool) {
		return []string{"iflyterm.exe", "web", "--port", "7681"}, true
	}

	writeWebJSON := func(info savedWebDaemonInfo) {
		raw, _ := json.Marshal(info)
		if err := os.WriteFile(filepath.Join(tmp, "web.json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Version mismatch must NOT pass waitForNewWebDaemon.
	writeWebJSON(savedWebDaemonInfo{PID: newPID, Port: 7681, Version: "v1.0.0", Role: "web-daemon"})
	webDaemonHealthProbeFn = func(savedWebDaemonInfo) bool { return true }
	if pid, ok := waitForNewWebDaemon(100, "v1.2.0", 80*time.Millisecond); ok || pid != 0 {
		t.Fatalf("expected version mismatch to fail, got pid=%d ok=%v", pid, ok)
	}

	// 2. Matching version + flaky health probe (passes #1, fails #2 during stability window) MUST fail!
	writeWebJSON(savedWebDaemonInfo{PID: newPID, Port: 7681, Version: "v1.2.0", Role: "web-daemon"})
	var probeHits atomic.Int32
	webDaemonHealthProbeFn = func(savedWebDaemonInfo) bool {
		return probeHits.Add(1) == 1
	}
	if pid, ok := waitForNewWebDaemon(100, "v1.2.0", 300*time.Millisecond); ok || pid != 0 {
		t.Fatalf("expected transient health failure during stability window to fail, got pid=%d ok=%v", pid, ok)
	}
	if probeHits.Load() < 2 {
		t.Fatalf("expected at least 2 health probes, got %d", probeHits.Load())
	}

	// 3. Real HTTP health probe: /api/health 200 OK passes stability window (requiring >= 2 probes across window).
	var healthHits atomic.Int32
	srvHealth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/health" && r.Header.Get("Authorization") == "Bearer test-tok-123" {
			healthHits.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srvHealth.Close()
	_, portStr, _ := net.SplitHostPort(srvHealth.Listener.Addr().String())
	var portNum int
	for _, c := range portStr {
		portNum = portNum*10 + int(c-'0')
	}
	writeWebJSON(savedWebDaemonInfo{PID: newPID, Port: portNum, Token: "test-tok-123", Version: "v1.2.0", Role: "web-daemon"})
	webDaemonHealthProbeFn = defaultProbeWebDaemonHealth
	if pid, ok := waitForNewWebDaemon(100, "v1.2.0", 500*time.Millisecond); !ok || pid != newPID {
		t.Fatalf("expected stable /api/health 200 OK to succeed, got pid=%d ok=%v", pid, ok)
	}
	if healthHits.Load() < 2 {
		t.Fatalf("expected at least 2 /api/health 200 OK probes, got %d", healthHits.Load())
	}

	// 4. Backward compatibility: /api/health returns 404 -> falls back to /api/sessions 200 OK.
	var sessHits atomic.Int32
	srvFallback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/sessions" && r.Header.Get("Authorization") == "Bearer tok-fb" {
			sessHits.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`[]`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srvFallback.Close()
	_, portStr2, _ := net.SplitHostPort(srvFallback.Listener.Addr().String())
	portNum2 := 0
	for _, c := range portStr2 {
		portNum2 = portNum2*10 + int(c-'0')
	}
	writeWebJSON(savedWebDaemonInfo{PID: newPID, Port: portNum2, Token: "tok-fb", Version: "v1.2.0"})
	if pid, ok := waitForNewWebDaemon(100, "v1.2.0", 500*time.Millisecond); !ok || pid != newPID {
		t.Fatalf("expected /api/sessions fallback 200 OK to succeed, got pid=%d ok=%v", pid, ok)
	}
	if sessHits.Load() < 2 {
		t.Fatalf("expected at least 2 /api/sessions fallback probes, got %d", sessHits.Load())
	}

	// 4b. Explicit bind address regression (P0-1): when info.Addrs only contains an explicit bind
	// address and 127.0.0.1:<info.Port> is unreachable, health probe MUST follow info.Addrs and succeed.
	gotURLs := buildWebDaemonHealthProbeURLs(savedWebDaemonInfo{
		Port:  7681,
		Addrs: []string{"192.168.1.50:7681", "0.0.0.0:7681", "[::]:7681", "127.0.0.1:7681"},
	})
	if len(gotURLs) != 3 || gotURLs[0] != "http://127.0.0.1:7681" || gotURLs[1] != "http://[::1]:7681" || gotURLs[2] != "http://192.168.1.50:7681" {
		t.Fatalf("unexpected normalized probe URLs: %v", gotURLs)
	}
	deadLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	deadPort := deadLn.Addr().(*net.TCPAddr).Port
	_ = deadLn.Close()
	if !defaultProbeWebDaemonHealth(savedWebDaemonInfo{
		PID:   newPID,
		Port:  deadPort, // 127.0.0.1:<deadPort> is closed/unreachable!
		Addrs: []string{srvHealth.Listener.Addr().String()},
		Token: "test-tok-123",
	}) {
		t.Fatal("expected defaultProbeWebDaemonHealth to probe explicit info.Addrs even when 127.0.0.1:<Port> is unreachable")
	}

	// 5. Cross-platform scheduledTaskMatchesTargetExe & Windows scheduled task targetExe/disabled matching.
	enabledXML := `<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.2">
  <Settings><Enabled>true</Enabled></Settings>
  <Actions Context="Author">
    <Exec>
      <Command>C:\Windows\System32\conhost.exe</Command>
      <Arguments>--headless -- "C:\Program Files\iFlyTerm\iflyterm.exe" web --port 7681</Arguments>
    </Exec>
  </Actions>
</Task>`
	disabledXML := strings.ReplaceAll(enabledXML, "<Enabled>true</Enabled>", "<Enabled>false</Enabled>")
	wrongPathXML := strings.ReplaceAll(enabledXML, `C:\Program Files\iFlyTerm\iflyterm.exe`, `D:\Legacy\iflyterm.exe`)
	prefixOnlyXML := strings.ReplaceAll(enabledXML, `iflyterm.exe`, `iflyterm.exe.old`)

	if !scheduledTaskMatchesTargetExe(enabledXML, `c:/Program Files/iFlyTerm/iflyterm.exe`) {
		t.Fatal("expected enabled XML with matching targetExe (case/slash insensitive) to match")
	}
	if scheduledTaskMatchesTargetExe(disabledXML, `C:\Program Files\iFlyTerm\iflyterm.exe`) {
		t.Fatal("expected disabled Scheduled Task XML to be rejected")
	}
	if scheduledTaskMatchesTargetExe(wrongPathXML, `C:\Program Files\iFlyTerm\iflyterm.exe`) {
		t.Fatal("expected Scheduled Task pointing to different binary path to be rejected")
	}
	if scheduledTaskMatchesTargetExe(prefixOnlyXML, `C:\Program Files\iFlyTerm\iflyterm.exe`) {
		t.Fatal("expected prefix-only path iflyterm.exe.old NOT to match iflyterm.exe")
	}
	listEnabled := "Status: Ready\nScheduled Task State: Enabled\nTask To Run: C:\\Windows\\System32\\conhost.exe --headless -- \"C:\\App\\iflyterm.exe\" web\n"
	listDisabled := "Status: Disabled\nScheduled Task State: Disabled\nTask To Run: \"C:\\App\\iflyterm.exe\" web\n"
	if !scheduledTaskMatchesTargetExe(listEnabled, `C:\App\iflyterm.exe`) {
		t.Fatal("expected enabled /FO LIST output to match targetExe")
	}
	if scheduledTaskMatchesTargetExe(listDisabled, `C:\App\iflyterm.exe`) {
		t.Fatal("expected disabled /FO LIST output to be rejected")
	}

	if runtime.GOOS == "windows" {
		origQOut := winSchtasksQueryOutputFn
		origE := winSchtasksEndFn
		origR := winSchtasksRunFn
		origWait := winSchtasksEndWait
		origSpawn := winSpawnDetachedStartFn
		defer func() {
			winSchtasksQueryOutputFn = origQOut
			winSchtasksEndFn = origE
			winSchtasksRunFn = origR
			winSchtasksEndWait = origWait
			winSpawnDetachedStartFn = origSpawn
		}()
		winSchtasksEndWait = 5 * time.Millisecond

		targetBin := `C:\Program Files\iFlyTerm\iflyterm.exe`
		var events []string
		// wt-mirror-web is disabled, iFlyTerm-Web points to wrong binary, TailTerm-Web matches enabled targetExe -> ONLY TailTerm-Web runs!
		winSchtasksQueryOutputFn = func(_ context.Context, name string) (string, error) {
			switch name {
			case "wt-mirror-web":
				return disabledXML, nil
			case "iFlyTerm-Web":
				return wrongPathXML, nil
			case "TailTerm-Web":
				return enabledXML, nil
			default:
				return "", errors.New("not found")
			}
		}
		winSchtasksEndFn = func(_ context.Context, name string) error {
			events = append(events, "end:"+name)
			return errors.New("task not currently running") // must be ignored
		}
		winSchtasksRunFn = func(_ context.Context, name string) error {
			events = append(events, "run:"+name)
			return nil
		}
		ok, desc := startManagedWebServiceAfterStop(targetBin)
		if !ok || !strings.Contains(desc, "TailTerm-Web") || len(events) != 2 || events[0] != "end:TailTerm-Web" || events[1] != "run:TailTerm-Web" {
			t.Fatalf("expected disabled/mismatched tasks skipped and TailTerm-Web started with /End->/Run, got ok=%v desc=%q events=%v", ok, desc, events)
		}

		// When NO scheduled task matches targetExe, startManagedWebServiceAfterStop MUST return false.
		events = nil
		winSchtasksQueryOutputFn = func(_ context.Context, name string) (string, error) {
			return wrongPathXML, nil
		}
		ok, desc = startManagedWebServiceAfterStop(targetBin)
		if ok || desc != "" || len(events) != 0 {
			t.Fatalf("expected false when no task matches targetExe, got ok=%v desc=%q events=%v", ok, desc, events)
		}

		// Restricted Job Object: spawnDetachedWebStart MUST NOT silently fall back without breakaway.
		var spawnCalls int
		winSpawnDetachedStartFn = func(_ string, _ []string, _ uint32) error {
			spawnCalls++
			return errors.New("access denied: job breakaway disallowed")
		}
		err := spawnDetachedWebStart("C:\\iflyterm.exe", []string{"start", "--port", "7681"})
		if err == nil || !strings.Contains(err.Error(), "Job Object") || !strings.Contains(err.Error(), "wt-mirror-web") {
			t.Fatalf("expected actionable Job Object error guiding scheduled task, got: %v", err)
		}
		if spawnCalls != 1 {
			t.Fatalf("spawnDetachedWebStart must NOT retry without CREATE_BREAKAWAY_FROM_JOB, calls=%d", spawnCalls)
		}
	}
}
