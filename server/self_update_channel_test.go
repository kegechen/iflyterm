package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func makeSignedChecksumsForTest(t *testing.T, priv ed25519.PrivateKey, assetName, digest string) (sumsBody, sigBody []byte) {
	t.Helper()
	sums := fmt.Sprintf("%s  %s\n", digest, assetName)
	sig := ed25519.Sign(priv, []byte(sums))
	sigText := updateReleaseSignPrefix + base64.StdEncoding.EncodeToString(sig) + "\n"
	return []byte(sums), []byte(sigText)
}

func newTestHTTPResponse(req *http.Request, status int, body []byte, headers map[string]string) *http.Response {
	h := make(http.Header)
	for k, v := range headers {
		h.Set(k, v)
	}
	return &http.Response{
		StatusCode: status,
		Status:     fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Header:     h,
		Body:       io.NopCloser(bytes.NewReader(body)),
		Request:    req,
	}
}

func TestSelfUpdateChannelSemverAndTagWhitelist(t *testing.T) {
	orderedDesc := []string{
		"v1.2.1",
		"v1.2.1-rc.2",
		"v1.2.1-rc.1",
		"v1.2.1-beta.10",
		"v1.2.1-beta.2",
		"v1.2.1-beta.1",
		"v1.2.1-beta",
		"v1.2.0",
	}
	for i := 0; i < len(orderedDesc); i++ {
		for j := i + 1; j < len(orderedDesc); j++ {
			hi, lo := orderedDesc[i], orderedDesc[j]
			if !isNewerSemver(hi, lo) {
				t.Fatalf("expected %s > %s", hi, lo)
			}
			if isNewerSemver(lo, hi) {
				t.Fatalf("expected %s NOT > %s", lo, hi)
			}
		}
		if isNewerSemver(orderedDesc[i], orderedDesc[i]) {
			t.Fatalf("identical version %s must not be newer", orderedDesc[i])
		}
	}

	// Build metadata must not affect SemVer 2.0 precedence.
	if cmp, ok := compareSemverFull("v1.2.1+build.9", "v1.2.1"); !ok || cmp != 0 {
		t.Fatalf("expected v1.2.1+build.9 == v1.2.1, got cmp=%d ok=%v", cmp, ok)
	}
	if isNewerSemver("v1.2.1-beta", "dev") {
		t.Fatalf("dev version must not satisfy isNewerSemver")
	}

	if _, _, ok := parseSemverParts("vV1.2.1"); ok {
		t.Fatalf("parseSemverParts must reject duplicate v prefix vV1.2.1")
	}
	if _, _, ok := parseSemverParts("Vv1.2.1"); ok {
		t.Fatalf("parseSemverParts must reject duplicate v prefix Vv1.2.1")
	}

	// Channel-specific tag whitelist.
	validBeta := []string{"v1.2.1", "1.2.1", "v1.2.1-beta", "v1.2.1-beta.1", "v1.2.1-beta.12", "v1.2.1-rc", "v1.2.1-rc.3"}
	for _, tag := range validBeta {
		if !isSafeReleaseTagForChannel(tag, updateChannelBeta) {
			t.Fatalf("beta channel must accept %q", tag)
		}
		if !isSafeReleaseTag(tag) {
			t.Fatalf("isSafeReleaseTag must accept %q", tag)
		}
	}
	if isSafeReleaseTagForChannel("v1.2.1-beta", updateChannelStable) {
		t.Fatalf("stable channel must reject prerelease tag v1.2.1-beta")
	}
	if isSafeReleaseTagForChannel("v1.2.1-rc.1", updateChannelStable) {
		t.Fatalf("stable channel must reject prerelease tag v1.2.1-rc.1")
	}
	if !isSafeReleaseTagForChannel("v1.2.1", updateChannelStable) {
		t.Fatalf("stable channel must accept v1.2.1")
	}

	rejected := []string{
		"v1.2.1-alpha",
		"v1.2.1-alpha.1",
		"v1.2.1-dev",
		"v1.2.1-test",
		"v1.2.1-beta.1.2",
		"v1.2.1-beta-2",
		"v1.2.1/../evil",
		"v1.2.1\n",
		"v1.2.1-beta+build",
		"",
	}
	for _, tag := range rejected {
		if isSafeReleaseTagForChannel(tag, updateChannelBeta) {
			t.Fatalf("beta channel must reject %q", tag)
		}
		if isSafeReleaseTagForChannel(tag, updateChannelStable) {
			t.Fatalf("stable channel must reject %q", tag)
		}
	}
}

func TestSelfUpdateChannelUpdateGuardFreezeKeyIsolation(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("IFLYTERM_STATE_DIR", tmpDir)

	if got := normalizeVersionKey("v1.2.1-beta"); got != "v1.2.1-beta" {
		t.Fatalf("normalizeVersionKey(v1.2.1-beta) = %q, want v1.2.1-beta", got)
	}
	if got := normalizeVersionKey("1.2.1-BETA+build.5"); got != "v1.2.1-beta" {
		t.Fatalf("normalizeVersionKey(1.2.1-BETA+build.5) = %q, want v1.2.1-beta", got)
	}
	if got := normalizeVersionKey("v1.2.1-rc.2+meta"); got != "v1.2.1-rc.2" {
		t.Fatalf("normalizeVersionKey(v1.2.1-rc.2+meta) = %q, want v1.2.1-rc.2", got)
	}
	if normalizeVersionKey("v1.2.1-beta") == normalizeVersionKey("v1.2.1") {
		t.Fatalf("beta freeze key must NOT collide with formal release key")
	}

	// Freezing v1.2.1-beta must NOT freeze v1.2.1 or v1.2.1-beta.2.
	st := updateGuardState{
		FrozenVersions: map[string]frozenVersionInfo{
			normalizeVersionKey("v1.2.1-beta"): {
				Version:  "v1.2.1-beta",
				Reason:   "crash on boot",
				FrozenAt: time.Now().UTC(),
			},
		},
	}
	saveGuardStateLocked(st)

	if _, frozen := isVersionFrozen("v1.2.1-beta"); !frozen {
		t.Fatalf("expected v1.2.1-beta to be frozen")
	}
	if _, frozen := isVersionFrozen("v1.2.1"); frozen {
		t.Fatalf("freezing v1.2.1-beta must NOT freeze formal release v1.2.1")
	}
	if _, frozen := isVersionFrozen("v1.2.1-beta.2"); frozen {
		t.Fatalf("freezing v1.2.1-beta must NOT freeze v1.2.1-beta.2")
	}
}

func TestSelfUpdateChannelCustomProxyUntrustedForMetadata(t *testing.T) {
	tiers, err := buildUpdateProxyTiers("https://custom-mirror.example.test/")
	if err != nil {
		t.Fatalf("buildUpdateProxyTiers failed: %v", err)
	}
	if len(tiers) < 3 {
		t.Fatalf("expected custom + official + direct tiers, got %+v", tiers)
	}
	if tiers[0].Prefix != "https://custom-mirror.example.test/" || tiers[0].TrustedForMetadata {
		t.Fatalf("custom user proxy must NOT be trusted for metadata, got %+v", tiers[0])
	}
	foundOfficial := false
	foundDirect := false
	for _, tier := range tiers {
		if strings.EqualFold(tier.Prefix, updateDefaultPrimaryProxy) && tier.TrustedForMetadata {
			foundOfficial = true
		}
		if tier.Prefix == "" && tier.TrustedForMetadata {
			foundDirect = true
		}
	}
	if !foundOfficial || !foundDirect {
		t.Fatalf("expected both official CF proxy and direct GitHub trusted tiers, got %+v", tiers)
	}
}

func TestSelfUpdateChannelBetaDiscoveryAtomAndSkipIncomplete(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	origPub := updateReleasePubKeyB64
	origAtom := updateReleaseAtomTargetURL
	origList := updateReleasesListAPITargetURL
	t.Cleanup(func() {
		updateReleasePubKeyB64 = origPub
		updateReleaseAtomTargetURL = origAtom
		updateReleasesListAPITargetURL = origList
		releasesListETagMu.Lock()
		clear(releasesListETagCache)
		releasesListETagMu.Unlock()
	})
	updateReleasePubKeyB64 = base64.StdEncoding.EncodeToString(pub)
	updateReleaseAtomTargetURL = updateReleaseAtomURL
	updateReleasesListAPITargetURL = updateReleasesListAPIURL

	wantAsset, _, _, err := platformArchiveSpec("linux", "amd64", "v1.2.1-rc.1")
	if err != nil {
		t.Fatal(err)
	}
	wantDigest := strings.Repeat("a", 64)
	rcSums, rcSig := makeSignedChecksumsForTest(t, priv, wantAsset, wantDigest)

	tamperedAsset, _, _, _ := platformArchiveSpec("linux", "amd64", "v1.2.2-beta.1")
	badSums, badSig := makeSignedChecksumsForTest(t, priv, tamperedAsset, strings.Repeat("b", 64))
	badSig[len(badSig)-3] ^= 0x01 // corrupt signature

	atomXML := `<?xml version="1.0" encoding="UTF-8"?>
<feed xmlns="http://www.w3.org/2005/Atom">
  <entry>
    <id>tag:github.com,2008:Repository/1/v1.2.0</id>
    <link rel="alternate" type="text/html" href="https://github.com/kegechen/iflyterm/releases/tag/v1.2.0"/>
    <content type="html">&lt;a href="https://github.com/kegechen/iflyterm/releases/tag/v9.9.9-beta"&gt;fake&lt;/a&gt;</content>
  </entry>
  <entry>
    <id>tag:github.com,2008:Repository/1/v9.9.8-alpha</id>
    <link rel="alternate" type="text/html" href="https://github.com/kegechen/iflyterm/releases/tag/v9.9.8-alpha"/>
  </entry>
  <entry>
    <id>tag:github.com,2008:Repository/1/evil</id>
    <link rel="alternate" type="text/html" href="https://evil.example/kegechen/iflyterm/releases/tag/v9.9.7-beta"/>
  </entry>
  <entry>
    <id>tag:github.com,2008:Repository/1/v1.2.2-beta.2</id>
    <link rel="alternate" type="text/html" href="https://github.com/kegechen/iflyterm/releases/tag/v1.2.2-beta.2"/>
  </entry>
  <entry>
    <id>tag:github.com,2008:Repository/1/v1.2.2-beta.1</id>
    <link rel="alternate" type="text/html" href="https://github.com/kegechen/iflyterm/releases/tag/v1.2.2-beta.1"/>
  </entry>
  <entry>
    <id>tag:github.com,2008:Repository/1/v1.2.1-rc.1</id>
    <link rel="alternate" type="text/html" href="https://github.com/kegechen/iflyterm/releases/tag/v1.2.1-rc.1"/>
  </entry>
</feed>`

	var untrustedHits atomic.Int32
	client := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if strings.EqualFold(req.URL.Host, "untrusted.proxy.test") {
				untrustedHits.Add(1)
				return newTestHTTPResponse(req, http.StatusTeapot, nil, nil), nil
			}
			switch req.URL.String() {
			case updateReleaseAtomURL:
				return newTestHTTPResponse(req, http.StatusOK, []byte(atomXML), nil), nil
			// Candidate 1 (v1.2.2-beta.2): SHA256SUMS.txt present, .sig missing (404 mid-build)
			case "https://github.com/kegechen/iflyterm/releases/download/v1.2.2-beta.2/SHA256SUMS.txt":
				return newTestHTTPResponse(req, http.StatusOK, []byte("abcd  foo\n"), nil), nil
			case "https://github.com/kegechen/iflyterm/releases/download/v1.2.2-beta.2/SHA256SUMS.txt.sig":
				return newTestHTTPResponse(req, http.StatusNotFound, nil, nil), nil
			// Candidate 2 (v1.2.2-beta.1): corrupted Ed25519 signature
			case "https://github.com/kegechen/iflyterm/releases/download/v1.2.2-beta.1/SHA256SUMS.txt":
				return newTestHTTPResponse(req, http.StatusOK, badSums, nil), nil
			case "https://github.com/kegechen/iflyterm/releases/download/v1.2.2-beta.1/SHA256SUMS.txt.sig":
				return newTestHTTPResponse(req, http.StatusOK, badSig, nil), nil
			// Candidate 3 (v1.2.1-rc.1): valid signed release
			case "https://github.com/kegechen/iflyterm/releases/download/v1.2.1-rc.1/SHA256SUMS.txt":
				return newTestHTTPResponse(req, http.StatusOK, rcSums, nil), nil
			case "https://github.com/kegechen/iflyterm/releases/download/v1.2.1-rc.1/SHA256SUMS.txt.sig":
				return newTestHTTPResponse(req, http.StatusOK, rcSig, nil), nil
			default:
				return newTestHTTPResponse(req, http.StatusNotFound, nil, nil), nil
			}
		}),
	}

	tiers := []updateProxyTier{
		{Prefix: "https://untrusted.proxy.test/", Label: "不可信代理", TrustedForMetadata: false},
		{Prefix: "", Label: "GitHub 直连", TrustedForMetadata: true},
	}
	rel, err := fetchLatestServerReleaseForChannelWithClient(context.Background(), client, updateChannelBeta, updateReleaseAPIURL, tiers, "linux", "amd64")
	if err != nil {
		t.Fatalf("fetchLatestServerReleaseForChannelWithClient failed: %v", err)
	}
	if rel.VersionTag != "v1.2.1-rc.1" {
		t.Fatalf("got VersionTag=%q, want v1.2.1-rc.1 (skipping unsigned & tampered candidates)", rel.VersionTag)
	}
	if rel.ExpectedSHA256 != wantDigest {
		t.Fatalf("got ExpectedSHA256=%q, want %q", rel.ExpectedSHA256, wantDigest)
	}
	if untrustedHits.Load() != 0 {
		t.Fatalf("untrusted proxy must NEVER be queried for metadata/signatures, got %d hits", untrustedHits.Load())
	}

	// Oversized Atom XML (> 512 KiB) must be rejected cleanly.
	oversizedXML := append([]byte("<feed>"), bytes.Repeat([]byte("a"), maxReleaseAtomSize+128)...)
	oversizedXML = append(oversizedXML, []byte("</feed>")...)
	bigClient := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return newTestHTTPResponse(req, http.StatusOK, oversizedXML, nil), nil
		}),
	}
	if _, _, err := fetchCandidateTagsViaAtom(context.Background(), bigClient, updateReleaseAtomURL, tiers, "test"); err == nil {
		t.Fatalf("expected oversized Atom XML (> 512 KiB) to be rejected")
	}
}

func TestSelfUpdateChannelBetaDiscoveryFallbackAPIEtagAndStable(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	origPub := updateReleasePubKeyB64
	origAtom := updateReleaseAtomTargetURL
	origList := updateReleasesListAPITargetURL
	origLatest := updateReleaseLatestTargetURL
	origSums := updateReleaseSumsTargetURL
	t.Cleanup(func() {
		updateReleasePubKeyB64 = origPub
		updateReleaseAtomTargetURL = origAtom
		updateReleasesListAPITargetURL = origList
		updateReleaseLatestTargetURL = origLatest
		updateReleaseSumsTargetURL = origSums
		releasesListETagMu.Lock()
		clear(releasesListETagCache)
		releasesListETagMu.Unlock()
	})
	updateReleasePubKeyB64 = base64.StdEncoding.EncodeToString(pub)
	updateReleaseAtomTargetURL = updateReleaseAtomURL
	updateReleasesListAPITargetURL = updateReleasesListAPIURL
	updateReleaseLatestTargetURL = updateReleaseLatestURL
	updateReleaseSumsTargetURL = updateReleaseLatestSumsURL
	releasesListETagMu.Lock()
	clear(releasesListETagCache)
	releasesListETagMu.Unlock()

	betaAsset, _, _, _ := platformArchiveSpec("linux", "amd64", "v1.2.2-beta")
	betaDigest := strings.Repeat("c", 64)
	betaSums, betaSig := makeSignedChecksumsForTest(t, priv, betaAsset, betaDigest)

	stableAsset, _, _, _ := platformArchiveSpec("linux", "amd64", "v1.2.0")
	stableDigest := strings.Repeat("d", 64)
	stableSums, stableSig := makeSignedChecksumsForTest(t, priv, stableAsset, stableDigest)

	var untrustedHits atomic.Int32
	var listAPICalls atomic.Int32
	var sawIfNoneMatch atomic.Bool
	failListAPI := false

	client := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if strings.EqualFold(req.URL.Host, "untrusted.proxy.test") {
				untrustedHits.Add(1)
				return newTestHTTPResponse(req, http.StatusTeapot, nil, nil), nil
			}
			switch req.URL.String() {
			case updateReleaseAtomURL:
				// Force Atom failure so Channel B (/releases?per_page=10) runs.
				return newTestHTTPResponse(req, http.StatusInternalServerError, nil, nil), nil
			case updateReleasesListAPIURL:
				if failListAPI {
					return newTestHTTPResponse(req, http.StatusServiceUnavailable, nil, nil), nil
				}
				n := listAPICalls.Add(1)
				if req.Header.Get("If-None-Match") == `"etag-beta-1"` {
					sawIfNoneMatch.Store(true)
					return newTestHTTPResponse(req, http.StatusNotModified, nil, nil), nil
				}
				if n == 1 {
					payload := `[
						{"tag_name": "v1.2.9-beta", "draft": true},
						{"tag_name": "v1.2.2-beta", "draft": false},
						{"tag_name": "v1.2.0", "draft": false}
					]`
					return newTestHTTPResponse(req, http.StatusOK, []byte(payload), map[string]string{"ETag": `"etag-beta-1"`}), nil
				}
				return newTestHTTPResponse(req, http.StatusInternalServerError, nil, nil), nil
			case "https://github.com/kegechen/iflyterm/releases/download/v1.2.2-beta/SHA256SUMS.txt":
				return newTestHTTPResponse(req, http.StatusOK, betaSums, nil), nil
			case "https://github.com/kegechen/iflyterm/releases/download/v1.2.2-beta/SHA256SUMS.txt.sig":
				return newTestHTTPResponse(req, http.StatusOK, betaSig, nil), nil
			case updateReleaseLatestURL:
				return newTestHTTPResponse(req, http.StatusFound, nil, map[string]string{
					"Location": "https://github.com/kegechen/iflyterm/releases/tag/v1.2.0",
				}), nil
			case "https://github.com/kegechen/iflyterm/releases/download/v1.2.0/SHA256SUMS.txt":
				return newTestHTTPResponse(req, http.StatusOK, stableSums, nil), nil
			case "https://github.com/kegechen/iflyterm/releases/download/v1.2.0/SHA256SUMS.txt.sig":
				return newTestHTTPResponse(req, http.StatusOK, stableSig, nil), nil
			default:
				return newTestHTTPResponse(req, http.StatusNotFound, nil, nil), nil
			}
		}),
	}
	tiers := []updateProxyTier{
		{Prefix: "https://untrusted.proxy.test/", Label: "不可信代理", TrustedForMetadata: false},
		{Prefix: "", Label: "GitHub 直连", TrustedForMetadata: true},
	}

	// 1st call: Atom fails -> /releases?per_page=10 returns 200 + ETag, ignores draft v1.2.9-beta, returns v1.2.2-beta.
	rel1, err := fetchLatestServerReleaseForChannelWithClient(context.Background(), client, updateChannelBeta, updateReleaseAPIURL, tiers, "linux", "amd64")
	if err != nil {
		t.Fatalf("1st fallback call failed: %v", err)
	}
	if rel1.VersionTag != "v1.2.2-beta" || rel1.ExpectedSHA256 != betaDigest {
		t.Fatalf("unexpected 1st fallback result: %+v", rel1)
	}

	// 2nd call: /releases?per_page=10 sends If-None-Match and reuses cached tags on 304 Not Modified.
	rel2, err := fetchLatestServerReleaseForChannelWithClient(context.Background(), client, updateChannelBeta, updateReleaseAPIURL, tiers, "linux", "amd64")
	if err != nil {
		t.Fatalf("2nd ETag 304 fallback call failed: %v", err)
	}
	if !sawIfNoneMatch.Load() {
		t.Fatalf("expected 2nd call to send If-None-Match ETag header")
	}
	if rel2.VersionTag != "v1.2.2-beta" || !strings.Contains(rel2.CheckedVia, "304") {
		t.Fatalf("expected 304 cache hit for v1.2.2-beta, got %+v", rel2)
	}

	// 3rd call: Both Atom & /releases?per_page=10 fail -> falls back to Stable channel (v1.2.0).
	failListAPI = true
	rel3, err := fetchLatestServerReleaseForChannelWithClient(context.Background(), client, updateChannelBeta, updateReleaseAPIURL, tiers, "linux", "amd64")
	if err != nil {
		t.Fatalf("3rd stable fallback call failed: %v", err)
	}
	if rel3.VersionTag != "v1.2.0" || rel3.ExpectedSHA256 != stableDigest {
		t.Fatalf("expected fallback to stable v1.2.0, got %+v", rel3)
	}
	if untrustedHits.Load() != 0 {
		t.Fatalf("untrusted proxy must NEVER be queried for metadata, got %d hits", untrustedHits.Load())
	}
}

func TestSelfUpdateChannelConfigPersistencePriorityAndSideEffects(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("IFLYTERM_STATE_DIR", tmpDir)
	t.Setenv(updateChannelEnvVar, "")

	origVer := buildVersion
	t.Cleanup(func() {
		buildVersion = origVer
		invalidateStagedAPICache()
	})
	buildVersion = "v1.2.0"
	invalidateStagedAPICache()

	// 1. Default channel is stable.
	eff, persisted, locked, _ := resolveEffectiveUpdateChannel("")
	if eff != updateChannelStable || persisted != updateChannelStable || locked {
		t.Fatalf("default resolve mismatch: eff=%q persisted=%q locked=%v", eff, persisted, locked)
	}

	// Drain any stale poke signal.
	for len(autoUpdatePokeCh) > 0 {
		<-autoUpdatePokeCh
	}

	// Seed check_state.LastCheckedAt & up_to_date remote_upgrade_state before stable -> beta.
	saveCheckState(updateCheckState{LastCheckedAt: time.Now().UTC(), LatestVersion: "v1.2.0"})
	saveRemoteUpgradeState(remoteUpgradeState{
		State:         "up_to_date",
		FromVersion:   "v1.2.0",
		TargetVersion: "v1.2.0",
		StartedAt:     time.Now().UTC(),
		FinishedAt:    time.Now().UTC(),
	})

	// 2a. Switch stable -> beta with triggerCheck=false: verifies atomic persistence, sanitization,
	// check reset, up_to_date clear, and that autoUpdatePokeCh is NOT signaled (avoids download.lock contention).
	res, err := setUpdateChannel("beta", "mobile_sync", "Pixel\x00\n9\tPro", false)
	if err != nil {
		t.Fatalf("setUpdateChannel(beta, triggerCheck=false) failed: %v", err)
	}
	if !res.Changed || res.Channel != updateChannelBeta || res.CheckTriggered {
		t.Fatalf("unexpected setUpdateChannel(beta, triggerCheck=false) result: %+v", res)
	}
	cfg := loadUpdateChannelConfig()
	if cfg.Channel != updateChannelBeta || cfg.UpdatedBy != "mobile_sync" || cfg.SourceDevice != "Pixel9Pro" {
		t.Fatalf("unexpected persisted update_config.json: %+v", cfg)
	}
	if runtime.GOOS != "windows" {
		fi, serr := os.Stat(updateConfigPathReadOnly())
		if serr != nil {
			t.Fatalf("stat update_config.json failed: %v", serr)
		}
		if fi.Mode().Perm() != 0600 {
			t.Fatalf("update_config.json mode = %o, want 0600", fi.Mode().Perm())
		}
	}
	if st := loadCheckState(); !st.LastCheckedAt.IsZero() || st.Channel != updateChannelBeta {
		t.Fatalf("expected check_state.LastCheckedAt cleared and Channel=beta on stable->beta, got %+v", st)
	}
	if _, ok := loadRemoteUpgradeState(); ok {
		t.Fatalf("expected stale up_to_date remote_upgrade_state.json removed on stable->beta")
	}
	select {
	case <-autoUpdatePokeCh:
		t.Fatalf("autoUpdatePokeCh must NOT be poked when triggerCheck=false")
	default:
	}

	// 2b. Re-apply beta with triggerCheck=true (changed=false): must clear check_state/up_to_date AND poke loop.
	saveCheckState(updateCheckState{LastCheckedAt: time.Now().UTC(), Channel: updateChannelBeta, LatestVersion: "v1.2.0"})
	saveRemoteUpgradeState(remoteUpgradeState{
		State:         "up_to_date",
		FromVersion:   "v1.2.0",
		TargetVersion: "v1.2.0",
		StartedAt:     time.Now().UTC(),
		FinishedAt:    time.Now().UTC(),
	})
	resTrigSame, err := setUpdateChannel("beta", "mobile_sync", "Pixel\x00\n9\tPro", true)
	if err != nil {
		t.Fatalf("setUpdateChannel(beta, triggerCheck=true, changed=false) failed: %v", err)
	}
	if resTrigSame.Changed || resTrigSame.Channel != updateChannelBeta || !resTrigSame.CheckTriggered {
		t.Fatalf("unexpected setUpdateChannel(beta, triggerCheck=true, changed=false) result: %+v", resTrigSame)
	}
	if st := loadCheckState(); !st.LastCheckedAt.IsZero() || st.Channel != updateChannelBeta {
		t.Fatalf("expected check_state reset on triggerCheck=true, got %+v", st)
	}
	if _, ok := loadRemoteUpgradeState(); ok {
		t.Fatalf("expected stale up_to_date removed on triggerCheck=true")
	}
	select {
	case <-autoUpdatePokeCh:
	default:
		t.Fatalf("expected autoUpdatePokeCh to be poked when triggerCheck=true (changed=false)")
	}

	// 2c. Switch stable -> beta with triggerCheck=true (changed=true): must also poke loop.
	if _, err := setUpdateChannel("stable", "cli", "", false); err != nil {
		t.Fatalf("reset to stable failed: %v", err)
	}
	saveCheckState(updateCheckState{LastCheckedAt: time.Now().UTC(), Channel: updateChannelStable, LatestVersion: "v1.2.0"})
	saveRemoteUpgradeState(remoteUpgradeState{
		State:         "up_to_date",
		FromVersion:   "v1.2.0",
		TargetVersion: "v1.2.0",
		StartedAt:     time.Now().UTC(),
		FinishedAt:    time.Now().UTC(),
	})
	resTrigChanged, err := setUpdateChannel("beta", "mobile_sync", "Pixel\x00\n9\tPro", true)
	if err != nil {
		t.Fatalf("setUpdateChannel(beta, triggerCheck=true, changed=true) failed: %v", err)
	}
	if !resTrigChanged.Changed || resTrigChanged.Channel != updateChannelBeta || !resTrigChanged.CheckTriggered {
		t.Fatalf("unexpected setUpdateChannel(beta, triggerCheck=true, changed=true) result: %+v", resTrigChanged)
	}
	if st := loadCheckState(); !st.LastCheckedAt.IsZero() || st.Channel != updateChannelBeta {
		t.Fatalf("expected check_state reset on stable->beta triggerCheck=true, got %+v", st)
	}
	if _, ok := loadRemoteUpgradeState(); ok {
		t.Fatalf("expected stale up_to_date removed on stable->beta triggerCheck=true")
	}
	select {
	case <-autoUpdatePokeCh:
	default:
		t.Fatalf("expected autoUpdatePokeCh to be poked when triggerCheck=true (changed=true)")
	}

	// 3. Priority check: CLI > ENV > File > Default.
	t.Setenv(updateChannelEnvVar, "stable")
	eff, persisted, locked, _ = resolveEffectiveUpdateChannel("")
	if eff != updateChannelStable || persisted != updateChannelBeta || !locked {
		t.Fatalf("env override mismatch: eff=%q persisted=%q locked=%v", eff, persisted, locked)
	}
	eff, persisted, locked, _ = resolveEffectiveUpdateChannel("beta")
	if eff != updateChannelBeta || persisted != updateChannelBeta || !locked {
		t.Fatalf("CLI override must take highest priority: eff=%q persisted=%q locked=%v", eff, persisted, locked)
	}
	// Clear env lock for beta -> stable test.
	t.Setenv(updateChannelEnvVar, "")

	// 4. Stage a prerelease binary, verify stagedUpdateVersionForAPI sees it on beta, then switch beta -> stable.
	updDir := updatesDir()
	stagedBin := filepath.Join(updDir, "iflyterm-v1.2.1-beta")
	binPayload := []byte("fake-beta-binary-content")
	if err := os.WriteFile(stagedBin, binPayload, 0700); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(binPayload)
	metaRaw, _ := json.Marshal(stagedUpdateMeta{
		Version:      "v1.2.1-beta",
		BinaryPath:   stagedBin,
		BinarySHA256: hex.EncodeToString(sum[:]),
		AssetName:    "iFlyTerm-server-v1.2.1-beta-linux-amd64.tar.gz",
		AssetSHA256:  strings.Repeat("e", 64),
		StagedAt:     time.Now().UTC(),
	})
	if err := atomicWriteFile(stagedMetaPath(), metaRaw); err != nil {
		t.Fatal(err)
	}
	invalidateStagedAPICache()
	if got := stagedUpdateVersionForAPI(); got != "v1.2.1-beta" {
		t.Fatalf("stagedUpdateVersionForAPI() on beta = %q, want v1.2.1-beta", got)
	}

	res2, err := setUpdateChannel("stable", "web_ui", "", false)
	if err != nil {
		t.Fatalf("setUpdateChannel(stable) failed: %v", err)
	}
	if !res2.Changed || res2.Channel != updateChannelStable {
		t.Fatalf("unexpected beta->stable result: %+v", res2)
	}
	if _, ok := loadStagedMeta(); ok {
		t.Fatalf("expected prerelease staged.json to be cleaned when switching beta->stable")
	}
	if _, err := os.Stat(stagedBin); !os.IsNotExist(err) {
		t.Fatalf("expected prerelease staged binary to be deleted on beta->stable")
	}
	if got := stagedUpdateVersionForAPI(); got != "" {
		t.Fatalf("stagedUpdateVersionForAPI() after beta->stable = %q, want empty", got)
	}

	// Running beta must NEVER downgrade to older formal release on stable channel.
	buildVersion = "v1.2.1-beta"
	if isNewerSemver("v1.2.0", currentVersion()) {
		t.Fatalf("running v1.2.1-beta must never downgrade to v1.2.0")
	}
	if !isNewerSemver("v1.2.1", currentVersion()) {
		t.Fatalf("running v1.2.1-beta must upgrade to formal v1.2.1")
	}
}

func TestSelfUpdateChannelHTTPAuthMatrixAndEnvLock(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("IFLYTERM_STATE_DIR", tmpDir)
	t.Setenv(updateChannelEnvVar, "")
	t.Setenv("IFLYTERM_AUTO_UPDATE", "1")

	origVer := buildVersion
	origSpawn := spawnDetachedUpgradeFn
	t.Cleanup(func() {
		buildVersion = origVer
		spawnDetachedUpgradeFn = origSpawn
		invalidateStagedAPICache()
	})
	buildVersion = "v1.2.0"
	spawnDetachedUpgradeFn = func(targetExe string) (uint32, error) {
		return uint32(os.Getpid()), nil
	}

	uiNonces := newFedUINonceManager()
	uiNonces.SetWebToken("test-web-token")
	browserSID := uiNonces.IssueBrowserSession()
	passAuth := func(http.ResponseWriter, *http.Request) bool { return true }
	withRelayCtx := func(req *http.Request, ra RelayAuthContext) *http.Request {
		return req.WithContext(context.WithValue(req.Context(), relayDeviceCtxKey, ra))
	}

	callChannel := func(req *http.Request) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		handleServerUpdateChannelHTTP(rec, req, passAuth, uiNonces)
		return rec
	}

	// 1. GET allowed even over RelayTransportWeb (read-only).
	webRelayAuth := RelayAuthContext{
		Transport:    RelayTransportWeb,
		WebSessionID: "web-1",
		GatewayFP:    "fp-gw-1",
	}
	mobileRelayAuth := RelayAuthContext{
		Transport:      RelayTransportMobileRelay,
		MobileDeviceID: "phone-1",
		MobileDeviceFP: "fp-phone-1",
	}
	reqWebGet := withRelayCtx(httptest.NewRequest(http.MethodGet, "/api/server/update-channel", nil), webRelayAuth)
	recWebGet := callChannel(reqWebGet)
	if recWebGet.Code != http.StatusOK {
		t.Fatalf("GET /api/server/update-channel over RelayTransportWeb expected 200, got %d: %s", recWebGet.Code, recWebGet.Body.String())
	}

	// 2. Non-GET/HEAD methods forbidden over RelayTransportWeb (Fail-Closed 403).
	reqWebHead := withRelayCtx(httptest.NewRequest(http.MethodHead, "/api/server/update-channel", nil), webRelayAuth)
	if rec := callChannel(reqWebHead); rec.Code != http.StatusOK {
		t.Fatalf("HEAD /api/server/update-channel over RelayTransportWeb expected 200, got %d", rec.Code)
	}
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		reqWebWrite := withRelayCtx(httptest.NewRequest(method, "/api/server/update-channel", strings.NewReader(`{"channel":"beta"}`)), webRelayAuth)
		recWebWrite := callChannel(reqWebWrite)
		if recWebWrite.Code != http.StatusForbidden {
			t.Fatalf("%s over RelayTransportWeb expected 403, got %d: %s", method, recWebWrite.Code, recWebWrite.Body.String())
		}
	}

	// 3. POST forbidden for Agent/CLI/MCP, anonymous/Bearer loopback scripts, self-host LAN/Tailscale IP, and cross-site CSRF.
	for _, clientHdr := range []string{"cli", "peer-cli", "mcp"} {
		req := httptest.NewRequest(http.MethodPost, "/api/server/update-channel", strings.NewReader(`{"channel":"beta"}`))
		req.RemoteAddr = "127.0.0.1:54321"
		req.Header.Set(peerClientHeaderKey, clientHdr)
		rec := callChannel(req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("POST with X-IFlyTerm-Client=%s expected 403, got %d", clientHdr, rec.Code)
		}
	}
	reqLoopBearer := httptest.NewRequest(http.MethodPost, "/api/server/update-channel", strings.NewReader(`{"channel":"beta"}`))
	reqLoopBearer.RemoteAddr = "127.0.0.1:54321"
	reqLoopBearer.Header.Set("Authorization", "Bearer test-web-token")
	if rec := callChannel(reqLoopBearer); rec.Code != http.StatusForbidden {
		t.Fatalf("loopback Bearer script POST expected 403, got %d: %s", rec.Code, rec.Body.String())
	}
	reqLoopAnon := httptest.NewRequest(http.MethodPost, "/api/server/update-channel", strings.NewReader(`{"channel":"beta"}`))
	reqLoopAnon.RemoteAddr = "127.0.0.1:54321"
	if rec := callChannel(reqLoopAnon); rec.Code != http.StatusForbidden {
		t.Fatalf("loopback anonymous POST without iflyterm_ui_sid expected 403, got %d", rec.Code)
	}

	// Self-host connection via own non-loopback LAN/Tailscale IP must be rejected (P0-3).
	reqSelfLAN := httptest.NewRequest(http.MethodPost, "/api/server/update-channel", strings.NewReader(`{"channel":"beta"}`))
	reqSelfLAN.RemoteAddr = "100.64.99.9:54321"
	reqSelfLAN = reqSelfLAN.WithContext(context.WithValue(reqSelfLAN.Context(), http.LocalAddrContextKey, &net.TCPAddr{
		IP:   net.ParseIP("100.64.99.9"),
		Port: 7681,
	}))
	if rec := callChannel(reqSelfLAN); rec.Code != http.StatusForbidden {
		t.Fatalf("self-host non-loopback IP POST expected 403, got %d: %s", rec.Code, rec.Body.String())
	}
	if ifAddrs, ierr := net.InterfaceAddrs(); ierr == nil {
		for _, a := range ifAddrs {
			if ipNet, ok := a.(*net.IPNet); ok && ipNet.IP != nil && !ipNet.IP.IsLoopback() {
				ipStr := ipNet.IP.String()
				if isDirectRemoteClientAddr(ipStr) {
					reqLocalIf := httptest.NewRequest(http.MethodPost, "/api/server/update-channel", strings.NewReader(`{"channel":"beta"}`))
					reqLocalIf.RemoteAddr = net.JoinHostPort(ipStr, "54321")
					if rec := callChannel(reqLocalIf); rec.Code != http.StatusForbidden {
						t.Fatalf("local interface IP %s self-connect POST expected 403, got %d", ipStr, rec.Code)
					}
					break
				}
			}
		}
	}

	// Cross-site browser CSRF must be rejected even with valid iflyterm_ui_sid cookie.
	reqCSRForigin := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7681/api/server/update-channel", strings.NewReader(`{"channel":"beta"}`))
	reqCSRForigin.RemoteAddr = "127.0.0.1:54321"
	reqCSRForigin.Host = "127.0.0.1:7681"
	reqCSRForigin.Header.Set("Origin", "https://evil.example")
	reqCSRForigin.AddCookie(&http.Cookie{Name: fedUISessionCookieName, Value: browserSID})
	if rec := callChannel(reqCSRForigin); rec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin browser POST expected 403, got %d", rec.Code)
	}
	reqCSRFsite := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7681/api/server/update-channel", strings.NewReader(`{"channel":"beta"}`))
	reqCSRFsite.RemoteAddr = "127.0.0.1:54321"
	reqCSRFsite.Host = "127.0.0.1:7681"
	reqCSRFsite.Header.Set("Sec-Fetch-Site", "cross-site")
	reqCSRFsite.AddCookie(&http.Cookie{Name: fedUISessionCookieName, Value: browserSID})
	if rec := callChannel(reqCSRFsite); rec.Code != http.StatusForbidden {
		t.Fatalf("Sec-Fetch-Site: cross-site POST expected 403, got %d", rec.Code)
	}

	// 4. POST allowed for paired mobile mTLS, direct LAN/Tailscale mobile, and desktop browser with iflyterm_ui_sid.
	reqMobileMTLS := withRelayCtx(httptest.NewRequest(http.MethodPost, "/api/server/update-channel", strings.NewReader(`{"channel":"beta","trigger_check":true,"source":"mobile_sync","device_label":"Android"}`)), mobileRelayAuth)
	if rec := callChannel(reqMobileMTLS); rec.Code != http.StatusOK {
		t.Fatalf("mobile mTLS POST expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	reqBrowser := httptest.NewRequest(http.MethodPost, "/api/server/update-channel", strings.NewReader(`{"channel":"stable","source":"web_ui"}`))
	reqBrowser.RemoteAddr = "127.0.0.1:54321"
	reqBrowser.AddCookie(&http.Cookie{Name: fedUISessionCookieName, Value: browserSID})
	if rec := callChannel(reqBrowser); rec.Code != http.StatusOK {
		t.Fatalf("desktop browser with iflyterm_ui_sid POST expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	reqTailscaleMobile := httptest.NewRequest(http.MethodPost, "/api/server/update-channel", strings.NewReader(`{"channel":"beta","source":"mobile_sync"}`))
	reqTailscaleMobile.RemoteAddr = "100.64.10.2:54321"
	if rec := callChannel(reqTailscaleMobile); rec.Code != http.StatusOK {
		t.Fatalf("direct Tailscale mobile POST expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// 5. Validation errors: invalid channel (400), oversized body (413), wrong method (405).
	reqInvalidCh := withRelayCtx(httptest.NewRequest(http.MethodPost, "/api/server/update-channel", strings.NewReader(`{"channel":"nightly"}`)), mobileRelayAuth)
	if rec := callChannel(reqInvalidCh); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid channel expected 400, got %d", rec.Code)
	}
	reqBig := withRelayCtx(httptest.NewRequest(http.MethodPost, "/api/server/update-channel", strings.NewReader(`{"channel":"beta","device_label":"`+strings.Repeat("x", 3000)+`"}`)), mobileRelayAuth)
	if rec := callChannel(reqBig); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body expected 413, got %d", rec.Code)
	}
	reqPut := httptest.NewRequest(http.MethodPut, "/api/server/update-channel", nil)
	if rec := callChannel(reqPut); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("PUT expected 405, got %d", rec.Code)
	}

	// 6. Env lock returns 409 Conflict with code=channel_locked_by_env on both /update-channel and /upgrade.
	t.Setenv(updateChannelEnvVar, "stable")
	reqLocked := withRelayCtx(httptest.NewRequest(http.MethodPost, "/api/server/update-channel", strings.NewReader(`{"channel":"beta"}`)), mobileRelayAuth)
	recLocked := callChannel(reqLocked)
	if recLocked.Code != http.StatusConflict {
		t.Fatalf("env-locked POST /update-channel expected 409, got %d: %s", recLocked.Code, recLocked.Body.String())
	}
	var lockedPayload map[string]any
	if err := json.Unmarshal(recLocked.Body.Bytes(), &lockedPayload); err != nil {
		t.Fatal(err)
	}
	if lockedPayload["code"] != "channel_locked_by_env" || lockedPayload["locked_by_env"] != true {
		t.Fatalf("unexpected 409 payload: %+v", lockedPayload)
	}

	// POST /api/server/upgrade with ANY explicit channel under env lock -> 409 (both mismatched & same value).
	for _, ch := range []string{"beta", "stable"} {
		reqUpgLocked := withRelayCtx(httptest.NewRequest(http.MethodPost, "/api/server/upgrade", strings.NewReader(`{"manual":true,"channel":"`+ch+`"}`)), mobileRelayAuth)
		recUpgLocked := httptest.NewRecorder()
		handleServerUpgradeHTTPWithUI(recUpgLocked, reqUpgLocked, passAuth, uiNonces)
		if recUpgLocked.Code != http.StatusConflict {
			t.Fatalf("env-locked POST /upgrade with channel=%s expected 409, got %d: %s", ch, recUpgLocked.Code, recUpgLocked.Body.String())
		}
	}

	// POST /api/server/upgrade omitting channel MUST still enforce write auth (P0-2).
	for _, clientHdr := range []string{"cli", "peer-cli", "mcp"} {
		req := httptest.NewRequest(http.MethodPost, "/api/server/upgrade", strings.NewReader(`{"manual":true}`))
		req.RemoteAddr = "127.0.0.1:54321"
		req.Header.Set(peerClientHeaderKey, clientHdr)
		rec := httptest.NewRecorder()
		handleServerUpgradeHTTPWithUI(rec, req, passAuth, uiNonces)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("POST /upgrade (no channel) with X-IFlyTerm-Client=%s expected 403, got %d", clientHdr, rec.Code)
		}
	}
	reqUpgLoopBearer := httptest.NewRequest(http.MethodPost, "/api/server/upgrade", strings.NewReader(`{"manual":true}`))
	reqUpgLoopBearer.RemoteAddr = "127.0.0.1:54321"
	reqUpgLoopBearer.Header.Set("Authorization", "Bearer test-web-token")
	recUpgLoopBearer := httptest.NewRecorder()
	handleServerUpgradeHTTPWithUI(recUpgLoopBearer, reqUpgLoopBearer, passAuth, uiNonces)
	if recUpgLoopBearer.Code != http.StatusForbidden {
		t.Fatalf("POST /upgrade (no channel) by loopback Bearer script expected 403, got %d", recUpgLoopBearer.Code)
	}
	reqUpgSelfLAN := httptest.NewRequest(http.MethodPost, "/api/server/upgrade", strings.NewReader(`{"manual":true}`))
	reqUpgSelfLAN.RemoteAddr = "100.64.99.9:54321"
	reqUpgSelfLAN = reqUpgSelfLAN.WithContext(context.WithValue(reqUpgSelfLAN.Context(), http.LocalAddrContextKey, &net.TCPAddr{
		IP:   net.ParseIP("100.64.99.9"),
		Port: 7681,
	}))
	recUpgSelfLAN := httptest.NewRecorder()
	handleServerUpgradeHTTPWithUI(recUpgSelfLAN, reqUpgSelfLAN, passAuth, uiNonces)
	if recUpgSelfLAN.Code != http.StatusForbidden {
		t.Fatalf("POST /upgrade (no channel) by self-host LAN/Tailscale IP expected 403, got %d", recUpgSelfLAN.Code)
	}

	// POST /api/server/upgrade over RelayTransportWeb -> 403.
	reqUpgWeb := withRelayCtx(httptest.NewRequest(http.MethodPost, "/api/server/upgrade", strings.NewReader(`{"manual":true}`)), webRelayAuth)
	recUpgWeb := httptest.NewRecorder()
	handleServerUpgradeHTTPWithUI(recUpgWeb, reqUpgWeb, passAuth, uiNonces)
	if recUpgWeb.Code != http.StatusForbidden {
		t.Fatalf("POST /upgrade over RelayTransportWeb expected 403, got %d", recUpgWeb.Code)
	}

	// POST /api/server/upgrade with channel by Agent -> 403 (even when uiNonces is nil).
	reqUpgAgent := httptest.NewRequest(http.MethodPost, "/api/server/upgrade", strings.NewReader(`{"manual":true,"channel":"beta"}`))
	reqUpgAgent.RemoteAddr = "127.0.0.1:54321"
	reqUpgAgent.Header.Set(peerClientHeaderKey, "cli")
	recUpgAgent := httptest.NewRecorder()
	handleServerUpgradeHTTPWithUI(recUpgAgent, reqUpgAgent, passAuth, nil)
	if recUpgAgent.Code != http.StatusForbidden {
		t.Fatalf("POST /upgrade with channel by Agent expected 403, got %d", recUpgAgent.Code)
	}

	// Unlock env and verify POST /api/server/upgrade with channel="beta" persists beta & starts upgrade.
	t.Setenv(updateChannelEnvVar, "")
	_, _ = setUpdateChannel("stable", "cli", "", false)
	reqUpgBeta := withRelayCtx(httptest.NewRequest(http.MethodPost, "/api/server/upgrade", strings.NewReader(`{"manual":true,"channel":"beta"}`)), mobileRelayAuth)
	recUpgBeta := httptest.NewRecorder()
	handleServerUpgradeHTTPWithUI(recUpgBeta, reqUpgBeta, passAuth, uiNonces)
	if recUpgBeta.Code != http.StatusOK {
		t.Fatalf("POST /upgrade with channel=beta expected 200, got %d: %s", recUpgBeta.Code, recUpgBeta.Body.String())
	}
	if cfg := loadUpdateChannelConfig(); cfg.Channel != updateChannelBeta {
		t.Fatalf("POST /upgrade with channel=beta should persist beta, got %q", cfg.Channel)
	}

	// Same-channel POST /api/server/upgrade must NOT overwrite existing updated_by/updated_at/source_device metadata.
	_ = os.Remove(remoteUpgradeStatePath())
	if _, err := setUpdateChannel("beta", "mobile_sync", "Pixel9", false); err != nil {
		t.Fatalf("setUpdateChannel(beta, mobile_sync) failed: %v", err)
	}
	beforeCfg := loadUpdateChannelConfig()
	if beforeCfg.UpdatedBy != "mobile_sync" || beforeCfg.SourceDevice != "Pixel9" {
		t.Fatalf("unexpected seed update_config.json: %+v", beforeCfg)
	}
	reqUpgSame := withRelayCtx(httptest.NewRequest(http.MethodPost, "/api/server/upgrade", strings.NewReader(`{"manual":true,"channel":"beta"}`)), mobileRelayAuth)
	recUpgSame := httptest.NewRecorder()
	handleServerUpgradeHTTPWithUI(recUpgSame, reqUpgSame, passAuth, uiNonces)
	if recUpgSame.Code != http.StatusOK {
		t.Fatalf("same-channel POST /upgrade expected 200, got %d: %s", recUpgSame.Code, recUpgSame.Body.String())
	}
	afterCfg := loadUpdateChannelConfig()
	if afterCfg.Channel != updateChannelBeta ||
		afterCfg.UpdatedBy != "mobile_sync" ||
		afterCfg.SourceDevice != "Pixel9" ||
		afterCfg.UpdatedAt != beforeCfg.UpdatedAt {
		t.Fatalf("same-channel POST /upgrade overwrote metadata: before=%+v after=%+v", beforeCfg, afterCfg)
	}

	// Re-verify env lock still returns 409 even when passing the same channel value as the env lock ("stable").
	t.Setenv(updateChannelEnvVar, "stable")
	reqUpgSameLocked := withRelayCtx(httptest.NewRequest(http.MethodPost, "/api/server/upgrade", strings.NewReader(`{"manual":true,"channel":"stable"}`)), mobileRelayAuth)
	recUpgSameLocked := httptest.NewRecorder()
	handleServerUpgradeHTTPWithUI(recUpgSameLocked, reqUpgSameLocked, passAuth, uiNonces)
	if recUpgSameLocked.Code != http.StatusConflict {
		t.Fatalf("env-locked POST /upgrade with same channel=stable expected 409, got %d: %s", recUpgSameLocked.Code, recUpgSameLocked.Body.String())
	}
	var sameLockedPayload map[string]any
	if err := json.Unmarshal(recUpgSameLocked.Body.Bytes(), &sameLockedPayload); err != nil {
		t.Fatal(err)
	}
	if sameLockedPayload["code"] != "channel_locked_by_env" || sameLockedPayload["locked_by_env"] != true || sameLockedPayload["channel"] != updateChannelStable {
		t.Fatalf("unexpected 409 payload for same-value env-locked upgrade: %+v", sameLockedPayload)
	}
}

func TestSelfUpdateChannelCLICheckStateOverrideIsolation(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("IFLYTERM_STATE_DIR", tmpDir)

	prevChecked := time.Now().UTC().Add(-1 * time.Hour).Truncate(time.Second)
	saveCheckState(updateCheckState{
		LastCheckedAt: prevChecked,
		Channel:       updateChannelStable,
		LatestVersion: "v1.2.0",
		LastError:     "",
	})

	// One-shot CLI override (--channel beta / --prerelease while standing channel is stable)
	// must NOT pollute check_state.json for the standing channel.
	saveCLICheckStateIfNotOverride(updateChannelBeta, updateChannelBeta, updateChannelStable, "v1.2.1-beta")
	st := loadCheckState()
	if !st.LastCheckedAt.Equal(prevChecked) || st.Channel != updateChannelStable || st.LatestVersion != "v1.2.0" {
		t.Fatalf("one-shot CLI override polluted check_state.json: %+v", st)
	}

	// Normal CLI check without override updates check_state.json including Channel.
	saveCLICheckStateIfNotOverride("", updateChannelStable, updateChannelStable, "v1.2.1")
	st = loadCheckState()
	if !st.LastCheckedAt.After(prevChecked) || st.Channel != updateChannelStable || st.LatestVersion != "v1.2.1" || st.LastError != "" {
		t.Fatalf("normal CLI check did not update check_state.json with Channel: %+v", st)
	}

	// Explicit CLI flag matching the standing channel updates check_state.json including Channel.
	saveCLICheckStateIfNotOverride(updateChannelBeta, updateChannelBeta, updateChannelBeta, "v1.2.2-beta")
	st = loadCheckState()
	if st.Channel != updateChannelBeta || st.LatestVersion != "v1.2.2-beta" || st.LastError != "" {
		t.Fatalf("matching CLI channel flag did not update check_state.json: %+v", st)
	}
}

func TestSelfUpdateChannelConversationsRouteExposesChannelFields(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("IFLYTERM_STATE_DIR", tmpDir)
	t.Setenv(updateChannelEnvVar, "")

	if _, err := setUpdateChannel("beta", "mobile_sync", "Android", false); err != nil {
		t.Fatalf("setUpdateChannel failed: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	mux := http.NewServeMux()
	mgr := registerAgyChatRoutes(ctx, mux, func(http.ResponseWriter, *http.Request) bool { return true }, nil)
	mgr.SetUINonces(newFedUINonceManager())

	for _, path := range []string{"/api/agy/conversations", "/api/agy/conversations?tabs_only=1"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s expected 200, got %d: %s", path, rec.Code, rec.Body.String())
		}
		var payload map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("GET %s invalid JSON: %v", path, err)
		}
		if payload["update_channel"] != updateChannelBeta {
			t.Fatalf("GET %s expected update_channel=beta, got %#v", path, payload["update_channel"])
		}
		if payload["update_channel_locked"] != false {
			t.Fatalf("GET %s expected update_channel_locked=false, got %#v", path, payload["update_channel_locked"])
		}
		if payload["update_channel_updated_by"] != "mobile_sync" {
			t.Fatalf("GET %s expected update_channel_updated_by=mobile_sync, got %#v", path, payload["update_channel_updated_by"])
		}
	}

	// Verify env lock reflects in conversations response too.
	t.Setenv(updateChannelEnvVar, "stable")
	rec2 := httptest.NewRecorder()
	mux.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/api/agy/conversations?tabs_only=1", nil))
	var payload2 map[string]any
	if err := json.Unmarshal(rec2.Body.Bytes(), &payload2); err != nil {
		t.Fatal(err)
	}
	if payload2["update_channel"] != updateChannelStable || payload2["update_channel_locked"] != true {
		t.Fatalf("expected env-locked stable in /api/agy/conversations, got channel=%#v locked=%#v", payload2["update_channel"], payload2["update_channel_locked"])
	}

	// Verify staged_update_version exposes prerelease on beta and clears immediately when switched to stable.
	t.Setenv(updateChannelEnvVar, "")
	origVer := buildVersion
	t.Cleanup(func() {
		buildVersion = origVer
		invalidateStagedAPICache()
	})
	buildVersion = "v1.2.0"
	_, _ = setUpdateChannel("beta", "mobile_sync", "", false)
	updDir := updatesDir()
	stagedBin := filepath.Join(updDir, "iflyterm-v1.2.1-beta")
	binPayload := []byte("fake-beta-conv-binary")
	if err := os.WriteFile(stagedBin, binPayload, 0700); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(binPayload)
	metaRaw, _ := json.Marshal(stagedUpdateMeta{
		Version:      "v1.2.1-beta",
		BinaryPath:   stagedBin,
		BinarySHA256: hex.EncodeToString(sum[:]),
		AssetName:    "iFlyTerm-server-v1.2.1-beta-linux-amd64.tar.gz",
		AssetSHA256:  strings.Repeat("f", 64),
		StagedAt:     time.Now().UTC(),
	})
	if err := atomicWriteFile(stagedMetaPath(), metaRaw); err != nil {
		t.Fatal(err)
	}
	invalidateStagedAPICache()

	recBetaStaged := httptest.NewRecorder()
	mux.ServeHTTP(recBetaStaged, httptest.NewRequest(http.MethodGet, "/api/agy/conversations", nil))
	var pBeta map[string]any
	if err := json.Unmarshal(recBetaStaged.Body.Bytes(), &pBeta); err != nil {
		t.Fatal(err)
	}
	if pBeta["staged_update_version"] != "v1.2.1-beta" {
		t.Fatalf("expected staged_update_version=v1.2.1-beta on beta, got %#v", pBeta["staged_update_version"])
	}

	_, _ = setUpdateChannel("stable", "web_ui", "", false)
	recStableCleared := httptest.NewRecorder()
	mux.ServeHTTP(recStableCleared, httptest.NewRequest(http.MethodGet, "/api/agy/conversations", nil))
	var pStable map[string]any
	if err := json.Unmarshal(recStableCleared.Body.Bytes(), &pStable); err != nil {
		t.Fatal(err)
	}
	if v, exists := pStable["staged_update_version"]; exists && v != "" {
		t.Fatalf("expected staged_update_version empty after beta->stable, got %#v", v)
	}
}

func TestSelfUpdateChannelConcurrentRace(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("IFLYTERM_STATE_DIR", tmpDir)
	t.Setenv(updateChannelEnvVar, "")

	t.Cleanup(func() {
		releasesListETagMu.Lock()
		clear(releasesListETagCache)
		releasesListETagMu.Unlock()
		invalidateStagedAPICache()
	})

	client := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.Header.Get("If-None-Match") == `"race-etag"` {
				return newTestHTTPResponse(req, http.StatusNotModified, nil, nil), nil
			}
			return newTestHTTPResponse(req, http.StatusOK, []byte(`[{"tag_name":"v1.2.2-beta","draft":false}]`), map[string]string{
				"ETag": `"race-etag"`,
			}), nil
		}),
	}
	tiers := []updateProxyTier{{Prefix: "", Label: "GitHub 直连", TrustedForMetadata: true}}

	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 15; i++ {
				if (id+i)%2 == 0 {
					_, _ = setUpdateChannel(updateChannelBeta, "mobile_sync", "Phone", false)
				} else {
					_, _ = setUpdateChannel(updateChannelStable, "web_ui", "", false)
				}
				_, _, _, _ = resolveEffectiveUpdateChannel("")
				_ = stagedUpdateVersionForAPI()
				_, _, _ = fetchCandidateTagsViaReleasesListAPI(context.Background(), client, updateReleasesListAPIURL, tiers, "race-test")
			}
		}(g)
	}
	wg.Wait()
}
