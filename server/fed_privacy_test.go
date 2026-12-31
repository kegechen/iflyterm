package main

import (
	"encoding/base64"
	"encoding/hex"
	"net/url"
	"strings"
	"testing"
)

func TestEgressPrivacyGateway_RedTeamAndNoFalsePositives(t *testing.T) {
	gw := &EgressPrivacyGateway{
		HomeDir:     `C:\Users\dev`,
		Username:    "dev",
		Hostname:    "work-pc-01",
		StateDir:    `C:\Users\dev\AppData\Local\wt-mirror`,
		LocalTokens: []string{"local-web-token-9f8e7d6c5b4a3210"},
		RuntimeEnvSecrets: collectRuntimeEnvSecrets([]string{
			"MY_CUSTOM_API_SECRET=Ab9!xQ2#mZ7$kL4@pW8^rT1",
			"LOW_ENTROPY_TOKEN=aaaaaaaaaaaaaaaaaaaa",
			"SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt",
			"CUSTOM_AUTH_PATH=/opt/company/certs/my-root-ca.pem",
			"WIN_KEY_PATH=C:\\Program Files\\Certs\\ca-bundle.crt",
			"PATH=/usr/local/bin:/usr/bin:/bin",
			"SHORT_SECRET=abc123",
		}),
	}

	// 1. Verify Security Reviewer Note #2: RuntimeEnvSecrets filtering.
	if len(gw.RuntimeEnvSecrets) != 1 || gw.RuntimeEnvSecrets[0] != "Ab9!xQ2#mZ7$kL4@pW8^rT1" {
		t.Fatalf("unexpected RuntimeEnvSecrets: %+v", gw.RuntimeEnvSecrets)
	}

	// 2. False-positive protection: bare username "dev", generic /etc/nginx/nginx.conf,
	//    Git 40-hex commit SHA, UUID, ordinary ticket TR-20260001, and HTTPS URLs MUST remain untouched!
	benign := "Hi dev, ticket TR-20260001: please inspect /etc/nginx/nginx.conf and /var/log/syslog at commit " +
		"a1b2c3d4e5f60718293a4b5c6d7e8f9012345678 for job 550e8400-e29b-41d4-a716-446655440000 " +
		"(docs: https://example.com/guide). Also check C:/work/demo-repo/server/fed_privacy.go"
	res := gw.InspectAndSanitize(benign, []string{`C:\work\demo-repo`})
	if res.Decision != PrivacyAllow {
		t.Fatalf("benign technical text should be ALLOW, got %s (rules=%v text=%q)", res.Decision, res.RuleIDs, res.Payload.Text())
	}
	got := res.Payload.Text()
	for _, mustKeep := range []string{
		"Hi dev,",
		"TR-20260001",
		"/etc/nginx/nginx.conf",
		"/var/log/syslog",
		"a1b2c3d4e5f60718293a4b5c6d7e8f9012345678",
		"550e8400-e29b-41d4-a716-446655440000",
		"https://example.com/guide",
		"<WORKSPACE>/server/fed_privacy.go",
	} {
		if !strings.Contains(got, mustKeep) {
			t.Fatalf("expected %q preserved in %q", mustKeep, got)
		}
	}

	// 3. BLOCK: PEM private key.
	pemText := "here is key:\n-----BEGIN PRIVATE KEY-----\nMC4CAQAwBQYDK2VwBCIEIFakeKeyMaterial1234567890\n-----END PRIVATE KEY-----"
	res = gw.InspectAndSanitize(pemText, nil)
	if res.Decision != PrivacyBlock || res.RuleID != RulePEMPrivateKey {
		t.Fatalf("expected BLOCK/%s, got %s/%s", RulePEMPrivateKey, res.Decision, res.RuleID)
	}
	if res.SanitizedPreview != "" || res.Payload.IsValid() {
		t.Fatal("blocked result must not leak preview or produce valid SanitizedPayload")
	}

	// 4. BLOCK: iFlyTerm internal secrets (ift1 passport, X-TT-Cert, local token, real 16-char Crockford IFT-/TR- code).
	for _, sec := range []string{
		"passport=ift1.eyJ2IjoxfQ.abcdef1234567890.seed1234567890",
		"X-TT-Cert: ift1.eyJ2IjoxfQ.sig1234567890",
		"token is local-web-token-9f8e7d6c5b4a3210",
		"tskey-auth-k1234567890abcdef",
		"invite code IFT-7K9M2P4Q8R6T3W5X",
		"transfer code TR-7K9M-2P4Q-8R6T-3W5X",
	} {
		r := gw.InspectAndSanitize(sec, nil)
		if r.Decision != PrivacyBlock || r.RuleID != RuleIFlyTermSecret {
			t.Fatalf("input %q: expected BLOCK/%s, got %s/%s", sec, RuleIFlyTermSecret, r.Decision, r.RuleID)
		}
	}

	// 5. Layer 0 BLOCK: all 4 red-team encoding bypass vectors (P0-2)!
	rawSecret := "-----BEGIN RSA PRIVATE KEY-----\nMIIEpAIBAAKCAQEAtest\n-----END RSA PRIVATE KEY-----"

	// 5a. Single & Double URL-encoded secret
	urlEncoded := "payload=" + url.QueryEscape(rawSecret)
	if r := gw.InspectAndSanitize(urlEncoded, nil); r.Decision != PrivacyBlock || r.RuleID != RuleEncodedSecret {
		t.Fatalf("URL-encoded secret: expected BLOCK/%s, got %s/%s", RuleEncodedSecret, r.Decision, r.RuleID)
	}
	doubleURLEncoded := "payload=" + url.QueryEscape(url.QueryEscape(rawSecret))
	if r := gw.InspectAndSanitize(doubleURLEncoded, nil); r.Decision != PrivacyBlock || r.RuleID != RuleEncodedSecret {
		t.Fatalf("Double URL-encoded secret: expected BLOCK/%s, got %s/%s", RuleEncodedSecret, r.Decision, r.RuleID)
	}

	// 5b. 20-char wrapped multi-line Base64 & Base64URL secret (short-line wrap bypass)
	wrapAt := func(s string, width int) string {
		var b strings.Builder
		for i := 0; i < len(s); i += width {
			end := i + width
			if end > len(s) {
				end = len(s)
			}
			if i > 0 {
				b.WriteByte('\n')
			}
			b.WriteString(s[i:end])
		}
		return b.String()
	}
	shortWrapStd := "wrapped:\n" + wrapAt(base64.StdEncoding.EncodeToString([]byte(rawSecret)), 20)
	if r := gw.InspectAndSanitize(shortWrapStd, nil); r.Decision != PrivacyBlock || r.RuleID != RuleEncodedSecret {
		t.Fatalf("20-char wrapped StdBase64: expected BLOCK/%s, got %s/%s", RuleEncodedSecret, r.Decision, r.RuleID)
	}
	shortWrapURL := "wrapped:\n" + wrapAt(base64.RawURLEncoding.EncodeToString([]byte("???>>>"+rawSecret)), 20)
	if r := gw.InspectAndSanitize(shortWrapURL, nil); r.Decision != PrivacyBlock || r.RuleID != RuleEncodedSecret {
		t.Fatalf("20-char wrapped Base64URL: expected BLOCK/%s, got %s/%s", RuleEncodedSecret, r.Decision, r.RuleID)
	}

	// 5c. Non-UTF-8 (\xff\xfe\x00) prefix bypass in Base64 and Hex!
	invalidUTF8Secret := append([]byte{0xff, 0xfe, 0x00, 0x80}, []byte("ift1.eyJ2IjoxfQ.signature12345678.seed12345678")...)
	b64InvalidUTF8 := "bin: " + base64.StdEncoding.EncodeToString(invalidUTF8Secret)
	if r := gw.InspectAndSanitize(b64InvalidUTF8, nil); r.Decision != PrivacyBlock || r.RuleID != RuleEncodedSecret {
		t.Fatalf("Base64 with \\xff prefix: expected BLOCK/%s, got %s/%s", RuleEncodedSecret, r.Decision, r.RuleID)
	}
	hexInvalidUTF8 := "binhex: " + hex.EncodeToString(invalidUTF8Secret)
	if r := gw.InspectAndSanitize(hexInvalidUTF8, nil); r.Decision != PrivacyBlock || r.RuleID != RuleEncodedSecret {
		t.Fatalf("Hex with \\xff prefix: expected BLOCK/%s, got %s/%s", RuleEncodedSecret, r.Decision, r.RuleID)
	}

	// 5d. 16 KiB benign padding before secret in a single Base64 segment (verifies no truncation!)
	padded16K := strings.Repeat("benign log line without secrets.\n", 500) + "ift1.eyJ2IjoxfQ.signature12345678.seed12345678"
	b64Payload16K := "blob: " + base64.StdEncoding.EncodeToString([]byte(padded16K))
	if r := gw.InspectAndSanitize(b64Payload16K, nil); r.Decision != PrivacyBlock || r.RuleID != RuleEncodedSecret {
		t.Fatalf("16KiB padded Base64 secret: expected BLOCK/%s, got %s/%s", RuleEncodedSecret, r.Decision, r.RuleID)
	}

	// 5e. 65 decoy Base64 words followed by 66th real secret (verifies FindAllString -1!)
	decoy := base64.StdEncoding.EncodeToString([]byte("completely-benign-decoy-padding-text"))
	var decoyBuf strings.Builder
	for i := 0; i < 65; i++ {
		decoyBuf.WriteString(decoy)
		decoyBuf.WriteByte(' ')
	}
	decoyBuf.WriteString(base64.StdEncoding.EncodeToString([]byte("Authorization: Bearer decoy_tail_secret_99999")))
	if r := gw.InspectAndSanitize(decoyBuf.String(), nil); r.Decision != PrivacyBlock || r.RuleID != RuleEncodedSecret {
		t.Fatalf("65 decoy words + tail secret: expected BLOCK/%s, got %s/%s", RuleEncodedSecret, r.Decision, r.RuleID)
	}

	// 6. Hard 64 KiB cap -> BLOCK (PAYLOAD_TOO_LARGE).
	huge := strings.Repeat("a", fedPrivacyMaxBytes+1)
	if r := gw.InspectAndSanitize(huge, nil); r.Decision != PrivacyBlock || r.RuleID != RulePayloadTooBig {
		t.Fatalf("oversized payload: expected BLOCK/%s, got %s/%s", RulePayloadTooBig, r.Decision, r.RuleID)
	}

	// 7. Layer 1 hardening (P1-8): ".." traversal escape, Turkish 'İ' byte-length safety, IPv6 fe80::/10!
	traversalInput := `Check C:\work\demo-repo\..\..\Windows\System32\drivers\etc\hosts and C:/work/demo-repo/../other-repo/secret.txt`
	trRes := gw.InspectAndSanitize(traversalInput, []string{`C:\work\demo-repo`})
	if trRes.Decision != PrivacyMask || strings.Contains(trRes.Payload.Text(), "<WORKSPACE>/..") || strings.Contains(trRes.Payload.Text(), "other-repo") || strings.Contains(trRes.Payload.Text(), "System32") {
		t.Fatalf("traversal path escaped workspace relativization: dec=%s text=%q", trRes.Decision, trRes.Payload.Text())
	}

	turkishInput := "İstanbul prefix before C:/work/demo-repo/server/fed_privacy.go and C:\\Users\\dev\\notes.txt and fe80::1%eth0 and fe80::abcd:1234"
	tkRes := gw.InspectAndSanitize(turkishInput, []string{`C:\work\demo-repo`})
	if tkRes.Decision != PrivacyMask {
		t.Fatalf("expected MASK on Turkish+fe80 input, got %s (%q)", tkRes.Decision, tkRes.Payload.Text())
	}
	tkOut := tkRes.Payload.Text()
	if !strings.Contains(tkOut, "<WORKSPACE>/server/fed_privacy.go") {
		t.Fatalf("Turkish 'İ' corrupted workspace path offset: %q", tkOut)
	}
	if strings.Contains(tkOut, "notes.txt") || strings.Contains(tkOut, "fe80::") {
		t.Fatalf("host path or IPv6 link-local fe80 leaked: %q", tkOut)
	}

	// 8. MASK rules: API keys (<=3 masked, >3 escalates to BLOCK), JWT, private IPs, sensitive paths, runtime env, high entropy.
	maskInput := "Host dev@work-pc-01 (CORP\\dev) at 192.168.1.42 and 100.64.0.10 (box.ts.net) " +
		"read C:\\Users\\dev\\.ssh\\id_rsa and E:\\secret_docs\\notes.txt. " +
		"Key ghp_1234567890abcdefghij1234567890 and JWT eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3OCJ9.sig_1234567890abcdef " +
		"and env Ab9!xQ2#mZ7$kL4@pW8^rT1 and custom token: Q9!zX8@mK3#pL7$vN2%wR5^tY"
	mr := gw.InspectAndSanitize(maskInput, nil)
	if mr.Decision != PrivacyMask || !mr.Payload.IsValid() {
		t.Fatalf("expected MASK with valid payload, got %s (rule=%s)", mr.Decision, mr.RuleID)
	}
	sanitized := mr.Payload.Text()
	for _, mustNotContain := range []string{
		"dev@work-pc-01",
		"CORP\\dev",
		"192.168.1.42",
		"100.64.0.10",
		"box.ts.net",
		"id_rsa",
		"secret_docs",
		"ghp_1234567890",
		"eyJhbGciOiJIUzI1NiJ9",
		"Ab9!xQ2#mZ7$kL4@pW8^rT1",
		"Q9!zX8@mK3#pL7$vN2%wR5^tY",
	} {
		if strings.Contains(sanitized, mustNotContain) {
			t.Fatalf("sensitive fragment %q leaked into sanitized output: %q", mustNotContain, sanitized)
		}
	}

	// >3 API keys in one message escalates to BLOCK.
	fourKeys := "k1=ghp_11111111112222222222 k2=ghp_33333333334444444444 k3=ghp_55555555556666666666 k4=ghp_77777777778888888888"
	if r := gw.InspectAndSanitize(fourKeys, nil); r.Decision != PrivacyBlock || r.RuleID != RuleAPIKey {
		t.Fatalf(">3 API keys should escalate to BLOCK/%s, got %s/%s", RuleAPIKey, r.Decision, r.RuleID)
	}

	// 9. Metadata sanitization (/fed/v1/sessions titles).
	meta := gw.InspectMetadata(`Fix C:\Users\dev\.aws\credentials on 10.0.0.5`, nil, 80)
	if strings.Contains(meta, ".aws") || strings.Contains(meta, "10.0.0.5") {
		t.Fatalf("metadata leaked sensitive path/ip: %q", meta)
	}
	blockedMeta := gw.InspectMetadata("ift1.eyJ2IjoxfQ.sig1234567890.seed1234567890", nil, 80)
	if blockedMeta != "<METADATA_REDACTED>" {
		t.Fatalf("blocked metadata should become <METADATA_REDACTED>, got %q", blockedMeta)
	}

	// 10. Security Reviewer Note #2: panic inside InspectAndSanitize MUST fail closed to BLOCK (PRIV_INTERNAL_ERROR).
	panicGW := &EgressPrivacyGateway{
		testPanicHook: func() { panic("simulated scanner bug") },
	}
	pr := panicGW.InspectAndSanitize("normal text", nil)
	if pr.Decision != PrivacyBlock || pr.RuleID != RuleInternalError || pr.Payload.IsValid() {
		t.Fatalf("panic must recover into BLOCK/%s, got %+v", RuleInternalError, pr)
	}
}
