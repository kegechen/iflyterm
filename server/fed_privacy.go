package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"math"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
)

// PrivacyDecision is the verdict of EgressPrivacyGateway.
type PrivacyDecision string

const (
	PrivacyAllow PrivacyDecision = "ALLOW"
	PrivacyMask  PrivacyDecision = "MASK"
	PrivacyBlock PrivacyDecision = "BLOCK"
)

// Structured outbound privacy rule IDs (§6.2 + Security Reviewer Note #2).
const (
	RuleIFlyTermSecret = "PRIV_IFLYTERM_SECRET"
	RulePEMPrivateKey  = "PRIV_PEM_PRIVATE_KEY"
	RuleEncodedSecret  = "PRIV_ENCODED_SECRET"
	RuleAPIKey         = "PRIV_API_KEY"
	RuleAuthToken      = "PRIV_AUTH_TOKEN"
	RuleSecretAssign   = "PRIV_SECRET_ASSIGN"
	RuleRuntimeEnv     = "PRIV_RUNTIME_ENV"
	RuleHighEntropy    = "PRIV_HIGH_ENTROPY"
	RuleSensitivePath  = "PRIV_SENSITIVE_PATH"
	RuleHostPath       = "PRIV_HOST_PATH"
	RulePrivateNet     = "PRIV_PRIVATE_NET"
	RulePayloadTooBig  = "PAYLOAD_TOO_LARGE"
	RuleInternalError  = "PRIV_INTERNAL_ERROR"
)

const (
	fedPrivacyMaxBytes          = 64 * 1024  // Hard 64 KiB cap
	fedPrivacyMaxDecodeBudget   = 256 * 1024 // Cumulative Layer 0 decode budget; exceeding fails closed to BLOCK (P0-2)
	fedPrivacyMaxURLDecodeDepth = 2          // Up to 2 layers of URL percent-decoding
	fedPrivacyAPIKeyBlockCount  = 3          // > 3 API keys in one message escalates MASK -> BLOCK
	fedPrivacyMinEnvSecretLen   = 16         // PRIV_RUNTIME_ENV minimum length
	fedPrivacyMinEnvEntropy     = 3.0        // Security Reviewer Note #2: Shannon entropy >= 3.0
	fedPrivacyHighEntropyMinLen = 20
	fedPrivacyHighEntropyThresh = 4.2
	fedPrivacyContextWindow     = 40
)

// SanitizedPayload is a compile-time enforced wrapper that can ONLY be produced by
// EgressPrivacyGateway. Outbound federation transport functions require SanitizedPayload
// so raw unsanitized strings cannot bypass the gateway.
type SanitizedPayload struct {
	text             string
	decision         PrivacyDecision
	redactions       map[string]int
	ruleIDs          []string
	sha256Prefix     string
	sanitizedPreview string
	validated        bool
}

func (p SanitizedPayload) Text() string            { return p.text }
func (p SanitizedPayload) Decision() PrivacyDecision { return p.decision }
func (p SanitizedPayload) SHA256Prefix() string    { return p.sha256Prefix }
func (p SanitizedPayload) SanitizedPreview() string { return p.sanitizedPreview }
func (p SanitizedPayload) IsValid() bool           { return p.validated }

func (p SanitizedPayload) Redactions() map[string]int {
	if len(p.redactions) == 0 {
		return nil
	}
	cp := make(map[string]int, len(p.redactions))
	for k, v := range p.redactions {
		cp[k] = v
	}
	return cp
}

func (p SanitizedPayload) RuleIDs() []string {
	if len(p.ruleIDs) == 0 {
		return nil
	}
	return append([]string(nil), p.ruleIDs...)
}

// PrivacyResult is the full outcome of InspectAndSanitize.
type PrivacyResult struct {
	Decision         PrivacyDecision `json:"decision"`
	RuleID           string          `json:"rule_id,omitempty"`
	RuleIDs          []string        `json:"rule_ids,omitempty"`
	Redactions       map[string]int  `json:"redactions,omitempty"`
	Message          string          `json:"message,omitempty"`
	SHA256Prefix     string          `json:"payload_sha256_prefix,omitempty"`
	SanitizedPreview string          `json:"sanitized_preview,omitempty"`
	Payload          SanitizedPayload `json:"-"`
}

// All regexes use Go standard library RE2 (strict O(n) linear time, zero backtracking ReDoS).
var (
	// Layer 0 encoding candidates (full-scan across 64 KiB payload; supports short-line >=16 Base64/Base64URL).
	rePrivURLEncodedSeg = regexp.MustCompile(`(?:%[0-9A-Fa-f]{2}|[A-Za-z0-9._~:/?#\[\]@!$&'()*+,;=-]){16,}`)
	rePrivURLPctPair    = regexp.MustCompile(`%[0-9A-Fa-f]{2}`)
	rePrivBase64Seg     = regexp.MustCompile(`[A-Za-z0-9+/_-]{32,}={0,2}`)
	rePrivBase64Multiln = regexp.MustCompile(`(?:[ \t]*[A-Za-z0-9+/_-]{16,}[ \t]*\r?\n){1,}[ \t]*[A-Za-z0-9+/_=-]{2,}`)
	rePrivHexSeg        = regexp.MustCompile(`\b[0-9A-Fa-f]{64,}\b`)

	// Layer 2 BLOCK rules.
	rePrivPEMBlock   = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z0-9 ]*PRIVATE KEY-----`)
	rePrivPEMHeader  = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`)
	rePrivIFTPasport = regexp.MustCompile(`(?i)\bift1\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}(?:\.[A-Za-z0-9_-]{8,})?`)
	rePrivXTTHeaders = regexp.MustCompile(`(?i)\bX-TT-(?:Cert|Sig)\s*:\s*[^\s\r\n]{8,}`)
	rePrivTSKey      = regexp.MustCompile(`\btskey-(?:auth|api|client)-[A-Za-z0-9_-]{12,}`)
	// Exact 80-bit Crockford Base32 invite/transfer code format (16 chars or 4x4 grouped), preventing false positives on ticket IDs like TR-20260001 (P2-3).
	rePrivIFTCodes = regexp.MustCompile(`(?i)\b(?:IFT|TR)-(?:[0-9A-HJKMNP-TV-Z]{16}|[0-9A-HJKMNP-TV-Z]{4}(?:-[0-9A-HJKMNP-TV-Z]{4}){3})\b`)

	// Layer 1 paths & private network (includes IPv6 ULA fc00::/7 and Link-Local fe80::/10, P1-8).
	rePrivWinHomePath   = regexp.MustCompile(`(?i)[A-Za-z]:[\\/]+Users[\\/]+[^\\/\s'"<>|]+[\\/]+[^\s'"<>|]*`)
	rePrivUnixHomePath  = regexp.MustCompile(`/(?:home|Users)/[^/\s'"<>|]+(?:/[^\s'"<>|]*)?`)
	rePrivWinDrivePath  = regexp.MustCompile(`[A-Za-z]:[\\/][^\s'"<>|]+`)
	rePrivUNCPath       = regexp.MustCompile(`\\\\[A-Za-z0-9._-]+\\[^\s'"<>|]+`)
	rePrivSensitivePath = regexp.MustCompile(`(?i)(?:~|[A-Za-z]:[\\/][^ \t\r\n'"<>|]*|/(?:home|Users|root)/[^ \t\r\n'"<>|]*)[\\/](?:\.ssh|\.aws|\.kube|\.gnupg|\.claude|\.gemini|\.wt-mirror|\.iflyterm)(?:[\\/][^\s'"<>|]*)?|/etc/(?:shadow|passwd|sudoers)|(?i)(?:[A-Za-z]:[\\/]|/|~[\\/])[^\s'"<>|]*?(?:\.env(?:\.[A-Za-z0-9_-]+)?|id_rsa|id_ed25519|wt-mirror[\\/](?:web|admin)\.json|wt-mirror[\\/](?:web-token|hook-token|relay-identity\.key|paired_hosts\.json|authorized_devices\.json)|[^\s'"<>|/\\]+\.(?:pem|key|jks|p12|pfx))\b`)
	rePrivPasswdExcerpt = regexp.MustCompile(`(?m)^root:[x*!]:0:0:`)
	rePrivIPv4          = regexp.MustCompile(`\b(?:(?:25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)\.){3}(?:25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)\b`)
	rePrivIPv6ULA       = regexp.MustCompile(`(?i)\b(?:f[cd][0-9a-f]{2}|fe[89ab][0-9a-f])(?::[0-9a-f]{0,4}){2,7}(?:%[A-Za-z0-9._-]+)?\b`)
	rePrivPrivateDomain = regexp.MustCompile(`(?i)\b[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)*\.(?:local|internal|ts\.net)\b`)

	// Layer 2 MASK rules.
	rePrivAPIKey       = regexp.MustCompile(`\b(?:ghp_[A-Za-z0-9]{20,}|gho_[A-Za-z0-9]{20,}|ghs_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|sk-(?:ant-|proj-)?[A-Za-z0-9_-]{20,}|AIza[0-9A-Za-z_-]{35}|AKIA[0-9A-Z]{16}|xox[baprs]-[0-9A-Za-z-]{10,})\b`)
	rePrivJWT          = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\b`)
	rePrivAuthHeader   = regexp.MustCompile(`(?i)\bAuthorization\s*:\s*(?:Bearer|Basic)\s+[A-Za-z0-9._~+/=-]{8,}`)
	rePrivCredURL      = regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.-]*://[^:\s/@"'<>]+:[^@\s/"'<>]+@[^\s"'<>]+`)
	rePrivSecretAssign = regexp.MustCompile(`(?i)\b(password|passwd|secret|token|api[_-]?key|app[_-]?secret|artifact_auth|dsn|private[_-]?key)\b(\s*[:=]\s*)("[^"\r\n]{6,}"|'[^'\r\n]{6,}'|[^\s,;'"<>]{6,})`)

	// Layer 3 high-entropy & exemptions.
	rePrivTokenWord      = regexp.MustCompile(`[A-Za-z0-9+/_=-]{20,}`)
	rePrivPureHexHash    = regexp.MustCompile(`^(?i)[0-9a-f]{32}$|^(?i)[0-9a-f]{40}$|^(?i)[0-9a-f]{64}$`)
	rePrivUUID           = regexp.MustCompile(`^(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	rePrivRedactedMarker = regexp.MustCompile(`^<[A-Z0-9_]+_REDACTED>$`)
	rePrivContextKeyword = regexp.MustCompile(`(?i)\b(?:key|secret|token|pass|password|passwd|auth|cred|credential|bearer|cookie|apikey|api_key|sig|signature|hmac|jwt|private)\b`)
	rePrivPurePath       = regexp.MustCompile(`^(?:[A-Za-z]:[\\/]|~?[\\/]|\\\\)[^\r\n]+$`)
)

var nonSecretEnvKeys = map[string]bool{
	"PATH":                           true,
	"GOPATH":                         true,
	"PATHEXT":                        true,
	"PSMODULEPATH":                   true,
	"PWD":                            true,
	"OLDPWD":                         true,
	"HOME":                           true,
	"USERPROFILE":                    true,
	"APPDATA":                        true,
	"LOCALAPPDATA":                   true,
	"TEMP":                           true,
	"TMP":                            true,
	"TMPDIR":                         true,
	"SSH_AUTH_SOCK":                  true,
	"SSL_CERT_FILE":                  true,
	"SSL_CERT_DIR":                   true,
	"REQUESTS_CA_BUNDLE":             true,
	"NODE_EXTRA_CA_CERTS":            true,
	"CURL_CA_BUNDLE":                 true,
	"KUBECONFIG":                     true,
	"GOOGLE_APPLICATION_CREDENTIALS": true,
	"GPG_AGENT_INFO":                 true,
	"XAUTHORITY":                     true,
}

// EgressPrivacyGateway enforces unified strict 4-layer Fail-Closed outbound sanitization (§6).
type EgressPrivacyGateway struct {
	HomeDir           string
	Username          string
	Hostname          string
	StateDir          string
	localTokensMu     sync.RWMutex
	LocalTokens       []string // Exact local tokens (web-token/admin-token/hook-token) -> BLOCK
	RuntimeEnvSecrets []string // Qualifying env secrets (len>=16, H>=3.0, non-pure-path) -> MASK

	// Precompiled structured host-identity regexes (P2-3).
	identityReOnce sync.Once
	reUserHost     *regexp.Regexp
	reDomainUser   *regexp.Regexp

	// testPanicHook is nil in production; used by unit tests to verify defer recover() -> BLOCK.
	testPanicHook func()
}

// NewEgressPrivacyGateway creates a gateway initialized with current host metadata and filtered runtime env secrets.
func NewEgressPrivacyGateway(localTokens ...string) *EgressPrivacyGateway {
	home, _ := os.UserHomeDir()
	host, _ := os.Hostname()
	user := strings.TrimSpace(os.Getenv("USERNAME"))
	if user == "" {
		user = strings.TrimSpace(os.Getenv("USER"))
	}
	gw := &EgressPrivacyGateway{
		HomeDir:           filepath.Clean(home),
		Username:          user,
		Hostname:          strings.TrimSpace(host),
		StateDir:          filepath.Clean(stateRootDir()),
		RuntimeEnvSecrets: collectRuntimeEnvSecrets(os.Environ()),
	}
	for _, tok := range localTokens {
		if t := strings.TrimSpace(tok); len(t) >= 12 {
			gw.LocalTokens = append(gw.LocalTokens, t)
		}
	}
	return gw
}

// AddLocalTokens safely registers additional local secrets (e.g. adminSrv.token) under lock (P1-4).
func (g *EgressPrivacyGateway) AddLocalTokens(tokens ...string) {
	if g == nil || len(tokens) == 0 {
		return
	}
	g.localTokensMu.Lock()
	defer g.localTokensMu.Unlock()
	for _, tok := range tokens {
		if t := strings.TrimSpace(tok); len(t) >= 12 {
			g.LocalTokens = append(g.LocalTokens, t)
		}
	}
}

// collectRuntimeEnvSecrets extracts sensitive env values meeting Security Reviewer Note #2:
// key matches KEY|TOKEN|SECRET|PASS|AUTH|COOKIE|CRED, not in excluded system keys,
// len(val) >= 16, Shannon entropy H >= 3.0, and NOT a pure filesystem path or path list.
func collectRuntimeEnvSecrets(environ []string) []string {
	seen := make(map[string]bool)
	var out []string
	for _, kv := range environ {
		idx := strings.IndexByte(kv, '=')
		if idx <= 0 {
			continue
		}
		k := strings.ToUpper(strings.TrimSpace(kv[:idx]))
		v := strings.TrimSpace(kv[idx+1:])
		if nonSecretEnvKeys[k] {
			continue
		}
		if !isSensitiveEnvKeyName(k) {
			continue
		}
		if len(v) < fedPrivacyMinEnvSecretLen {
			continue
		}
		if isPureFilesystemPath(v) {
			continue
		}
		if shannonEntropy(v) < fedPrivacyMinEnvEntropy {
			continue
		}
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	// Replace longer secrets first.
	sort.Slice(out, func(i, j int) bool {
		if len(out[i]) != len(out[j]) {
			return len(out[i]) > len(out[j])
		}
		return out[i] < out[j]
	})
	return out
}

func isSensitiveEnvKeyName(upperKey string) bool {
	for _, kw := range []string{"KEY", "TOKEN", "SECRET", "PASS", "AUTH", "COOKIE", "CRED"} {
		if strings.Contains(upperKey, kw) {
			return true
		}
	}
	return false
}

// isPureFilesystemPath filters out single paths (e.g. /etc/ssl/certs/ca.crt, C:\Users\foo\bar)
// and path lists (e.g. /a/b:/c/d or C:\a;D:\b) to prevent PRIV_RUNTIME_ENV false positives.
func isPureFilesystemPath(v string) bool {
	v = strings.TrimSpace(v)
	if v == "" {
		return false
	}
	if rePrivPurePath.MatchString(v) {
		return true
	}
	// Check path list separated by ';' (Windows) or ':' (Unix) where every part looks like a path.
	for _, sep := range []string{";", ":"} {
		if !strings.Contains(v, sep) {
			continue
		}
		// Avoid splitting URLs like https://...
		if strings.Contains(v, "://") {
			continue
		}
		parts := strings.Split(v, sep)
		if len(parts) < 2 {
			continue
		}
		allPaths := true
		nonEmpty := 0
		for _, p := range parts {
			p = strings.TrimSpace(p)
			if p == "" {
				continue
			}
			nonEmpty++
			if !rePrivPurePath.MatchString(p) {
				allPaths = false
				break
			}
		}
		if allPaths && nonEmpty >= 2 {
			return true
		}
	}
	return false
}

func shannonEntropy(s string) float64 {
	if len(s) == 0 {
		return 0
	}
	var counts [256]int
	for i := 0; i < len(s); i++ {
		counts[s[i]]++
	}
	n := float64(len(s))
	var h float64
	for _, c := range counts {
		if c == 0 {
			continue
		}
		p := float64(c) / n
		h -= p * math.Log2(p)
	}
	return h
}

func charClassCount(s string) int {
	var hasLower, hasUpper, hasDigit, hasSymbol bool
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z':
			hasLower = true
		case r >= 'A' && r <= 'Z':
			hasUpper = true
		case r >= '0' && r <= '9':
			hasDigit = true
		default:
			hasSymbol = true
		}
	}
	n := 0
	if hasLower {
		n++
	}
	if hasUpper {
		n++
	}
	if hasDigit {
		n++
	}
	if hasSymbol {
		n++
	}
	return n
}

func sha256Prefix16(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:8])
}

func (g *EgressPrivacyGateway) blockResult(raw, ruleID, msg string) PrivacyResult {
	return PrivacyResult{
		Decision:     PrivacyBlock,
		RuleID:       ruleID,
		RuleIDs:      []string{ruleID},
		Message:      msg,
		SHA256Prefix: sha256Prefix16(raw),
		// Never echo blocked content in preview.
		SanitizedPreview: "",
	}
}

// InspectAndSanitize runs the unified strict 4-layer Fail-Closed pipeline (§6.2).
// Any panic is caught via defer recover() and converted to BLOCK (Security Reviewer Note #2).
func (g *EgressPrivacyGateway) InspectAndSanitize(raw string, allowedRoots []string) (res PrivacyResult) {
	defer func() {
		if r := recover(); r != nil {
			res = PrivacyResult{
				Decision:     PrivacyBlock,
				RuleID:       RuleInternalError,
				RuleIDs:      []string{RuleInternalError},
				Message:      "出站脱敏网关内部异常，已按 Fail-Closed 策略阻断发送",
				SHA256Prefix: sha256Prefix16(raw),
			}
		}
	}()

	if g == nil {
		return PrivacyResult{
			Decision: PrivacyBlock,
			RuleID:   RuleInternalError,
			RuleIDs:  []string{RuleInternalError},
			Message:  "出站脱敏网关未初始化，已阻断发送",
		}
	}
	if g.testPanicHook != nil {
		g.testPanicHook()
	}

	// Hard 64 KiB cap (linear RE2 bound + DoS guard).
	if len(raw) > fedPrivacyMaxBytes {
		return g.blockResult(raw, RulePayloadTooBig, "出站脱敏网关拦截：正文超出 64 KiB 硬上限，请精简后重试")
	}

	// --- Layer 0: Encoding bypass detection (URL / Base64 up to 8 KiB / Hex up to 8 KiB) ---
	if g.detectEncodedSecret(raw) {
		return g.blockResult(raw, RuleEncodedSecret, "出站脱敏网关拦截：编码段（URL/Base64/Hex）解码后命中高危凭证规则，请移除敏感片段后重试")
	}

	// --- Layer 2 pre-check: immediate BLOCK rules on raw text ---
	if rePrivPEMBlock.MatchString(raw) || rePrivPEMHeader.MatchString(raw) {
		return g.blockResult(raw, RulePEMPrivateKey, "出站脱敏网关拦截：命中高危私钥块规则（PRIV_PEM_PRIVATE_KEY），请移除敏感片段后重试")
	}
	if g.matchesIFlyTermSecret(raw) {
		return g.blockResult(raw, RuleIFlyTermSecret, "出站脱敏网关拦截：命中 iFlyTerm 内部凭证规则（PRIV_IFLYTERM_SECRET），请移除敏感片段后重试")
	}

	redactions := make(map[string]int)
	ruleSet := make(map[string]bool)
	record := func(ruleID string, n int) {
		if n <= 0 {
			return
		}
		redactions[ruleID] += n
		ruleSet[ruleID] = true
	}

	text := raw

	// --- Layer 1: Precise path, host identity & private network redaction ---
	// 1a. Relativize paths inside AllowedRoots to <WORKSPACE>/<rel> first.
	text = relativizeAllowedRoots(text, allowedRoots)

	// 1b. Sensitive paths (block if accompanied by raw passwd/shadow excerpt).
	if rePrivSensitivePath.MatchString(text) || (g.StateDir != "" && containsPathIgnoreCase(text, g.StateDir)) {
		if rePrivPasswdExcerpt.MatchString(text) {
			return g.blockResult(raw, RuleSensitivePath, "出站脱敏网关拦截：检测到敏感系统文件内容摘录（PRIV_SENSITIVE_PATH），已阻断外发")
		}
		if g.StateDir != "" {
			var n int
			text, n = replacePathPrefix(text, g.StateDir, "<SENSITIVE_PATH_REDACTED>")
			record(RuleSensitivePath, n)
		}
		{
			var n int
			text, n = replaceAllCount(rePrivSensitivePath, text, "<SENSITIVE_PATH_REDACTED>")
			record(RuleSensitivePath, n)
		}
	}

	// 1c. Real HOME dir, Windows/Unix user home paths, Windows drive & UNC paths (generic /etc/nginx preserved).
	if g.HomeDir != "" && g.HomeDir != "." && g.HomeDir != string(filepath.Separator) {
		var n int
		text, n = replacePathPrefix(text, g.HomeDir, "<HOST_PATH_REDACTED>")
		record(RuleHostPath, n)
	}
	{
		var n int
		text, n = replaceAllCount(rePrivWinHomePath, text, "<HOST_PATH_REDACTED>")
		record(RuleHostPath, n)
		text, n = replaceAllCount(rePrivUnixHomePath, text, "<HOST_PATH_REDACTED>")
		record(RuleHostPath, n)
		text, n = replaceAllCount(rePrivUNCPath, text, "<HOST_PATH_REDACTED>")
		record(RuleHostPath, n)
		text, n = replaceWinDrivePathsOutsideWorkspace(text)
		record(RuleHostPath, n)
	}

	// 1d. Host identity ONLY in structured user@host / DOMAIN\USER contexts (NEVER bare words like "dev").
	{
		var n int
		text, n = g.redactStructuredHostIdentity(text)
		record(RuleHostPath, n)
	}

	// 1e. Private networks (RFC1918, Tailscale 100.64/10, Link-Local, IPv6 ULA, *.local/*.internal/*.ts.net).
	{
		var n int
		text, n = redactPrivateIPv4(text)
		record(RulePrivateNet, n)
		text, n = replaceAllCount(rePrivIPv6ULA, text, "<PRIVATE_NET_REDACTED>")
		record(RulePrivateNet, n)
		text, n = replaceAllCount(rePrivPrivateDomain, text, "<PRIVATE_NET_REDACTED>")
		record(RulePrivateNet, n)
	}

	// --- Layer 2 MASK rules ---
	// 2a. Cloud/AI API keys (> 3 matches escalates to BLOCK).
	{
		apiMatches := rePrivAPIKey.FindAllStringIndex(text, -1)
		if len(apiMatches) > fedPrivacyAPIKeyBlockCount {
			return g.blockResult(raw, RuleAPIKey, "出站脱敏网关拦截：单条消息命中超过 3 处 API Key（PRIV_API_KEY），已升级阻断")
		}
		if len(apiMatches) > 0 {
			text = rePrivAPIKey.ReplaceAllString(text, "<API_KEY_REDACTED>")
			record(RuleAPIKey, len(apiMatches))
		}
	}

	// 2b. JWT, Authorization headers, credentialed URLs.
	{
		var n int
		text, n = replaceAllCount(rePrivJWT, text, "<AUTH_TOKEN_REDACTED>")
		record(RuleAuthToken, n)
		text, n = replaceAllCount(rePrivAuthHeader, text, "<AUTH_TOKEN_REDACTED>")
		record(RuleAuthToken, n)
		text, n = replaceAllCount(rePrivCredURL, text, "<AUTH_TOKEN_REDACTED>")
		record(RuleAuthToken, n)
	}

	// 2c. Sensitive config assignments.
	{
		var n int
		text, n = redactSecretAssignments(text)
		record(RuleSecretAssign, n)
	}

	// 2d. Runtime sensitive env values (len>=16, H>=3.0, non-pure-path).
	for _, secret := range g.RuntimeEnvSecrets {
		if secret != "" && strings.Contains(text, secret) {
			c := strings.Count(text, secret)
			text = strings.ReplaceAll(text, secret, "<ENV_SECRET_REDACTED>")
			record(RuleRuntimeEnv, c)
		}
	}

	// --- Layer 3: Contextual high-entropy masking (exempts 32/40/64 hex hashes & UUIDs) ---
	{
		var n int
		text, n = redactContextualHighEntropy(text)
		record(RuleHighEntropy, n)
	}

	decision := PrivacyAllow
	var ruleIDs []string
	if len(ruleSet) > 0 {
		decision = PrivacyMask
		for rid := range ruleSet {
			ruleIDs = append(ruleIDs, rid)
		}
		sort.Strings(ruleIDs)
	}

	preview := buildDoubleRedactedPreview(text, fedAuditPreviewMaxRunes)
	shaPfx := sha256Prefix16(text)
	payload := SanitizedPayload{
		text:             text,
		decision:         decision,
		redactions:       redactions,
		ruleIDs:          ruleIDs,
		sha256Prefix:     shaPfx,
		sanitizedPreview: preview,
		validated:        true,
	}

	primaryRule := ""
	if len(ruleIDs) > 0 {
		primaryRule = ruleIDs[0]
	}
	return PrivacyResult{
		Decision:         decision,
		RuleID:           primaryRule,
		RuleIDs:          ruleIDs,
		Redactions:       payload.Redactions(),
		SHA256Prefix:     shaPfx,
		SanitizedPreview: preview,
		Payload:          payload,
	}
}

// InspectMetadata sanitizes short metadata fields (session title, alias, workspace_name, role_badge)
// for /fed/v1/sessions so sensitive paths or secrets never leak via metadata (§6.1).
// If metadata triggers BLOCK, returns a safe placeholder instead of leaking raw content.
func (g *EgressPrivacyGateway) InspectMetadata(raw string, allowedRoots []string, maxRunes int) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	res := g.InspectAndSanitize(trimmed, allowedRoots)
	if res.Decision == PrivacyBlock {
		return "<METADATA_REDACTED>"
	}
	out := res.Payload.Text()
	if maxRunes > 0 {
		out = fedTruncateRunes(out, maxRunes)
	}
	return out
}

// SanitizeErrorForRemote maps raw internal Go/OS errors to safe protocol error codes
// so local filesystem paths or environment details never leak to remote hosts.
func SanitizeErrorForRemote(err error, defaultCode string) (code string, safeMsg string) {
	if defaultCode == "" {
		defaultCode = "internal_error"
	}
	if err == nil {
		return "", ""
	}
	if pe, ok := err.(*FedProtoError); ok {
		return pe.Code, pe.Message
	}
	if se, ok := err.(*FedStoreError); ok {
		return se.Code, se.Message
	}
	return defaultCode, "远端处理失败 (" + defaultCode + ")"
}

// --- Internal Layer 0..3 helpers ---

func (g *EgressPrivacyGateway) matchesIFlyTermSecret(s string) bool {
	if rePrivIFTPasport.MatchString(s) ||
		rePrivXTTHeaders.MatchString(s) ||
		rePrivTSKey.MatchString(s) ||
		rePrivIFTCodes.MatchString(s) {
		return true
	}
	g.localTokensMu.RLock()
	defer g.localTokensMu.RUnlock()
	for _, tok := range g.LocalTokens {
		if len(tok) >= 12 && strings.Contains(s, tok) {
			return true
		}
	}
	return false
}

func (g *EgressPrivacyGateway) matchesIFlyTermSecretBytes(b []byte) bool {
	if rePrivIFTPasport.Match(b) ||
		rePrivXTTHeaders.Match(b) ||
		rePrivTSKey.Match(b) ||
		rePrivIFTCodes.Match(b) {
		return true
	}
	g.localTokensMu.RLock()
	defer g.localTokensMu.RUnlock()
	for _, tok := range g.LocalTokens {
		if len(tok) >= 12 && strings.Contains(string(b), tok) {
			return true
		}
	}
	return false
}

// matchesDecodedHighRiskBytes scans raw decoded bytes directly WITHOUT requiring utf8.Valid
// so prepending non-UTF-8 bytes (e.g. \xff\xfe) can never bypass Layer 0 detection (P0-2).
func (g *EgressPrivacyGateway) matchesDecodedHighRiskBytes(decoded []byte) bool {
	if len(decoded) == 0 {
		return false
	}
	if rePrivPEMBlock.Match(decoded) || rePrivPEMHeader.Match(decoded) {
		return true
	}
	if g.matchesIFlyTermSecretBytes(decoded) {
		return true
	}
	if rePrivAPIKey.Match(decoded) || rePrivJWT.Match(decoded) ||
		rePrivAuthHeader.Match(decoded) || rePrivCredURL.Match(decoded) {
		return true
	}
	if rePrivSecretAssign.Match(decoded) {
		return true
	}
	for _, secret := range g.RuntimeEnvSecrets {
		if secret != "" && strings.Contains(string(decoded), secret) {
			return true
		}
	}
	return false
}

// detectEncodedSecret performs exhaustive Layer 0 scanning across the full 64 KiB payload
// with a strict 256 KiB cumulative decode budget (exceeding fails closed to BLOCK, P0-2).
func (g *EgressPrivacyGateway) detectEncodedSecret(raw string) bool {
	budget := fedPrivacyMaxDecodeBudget
	consume := func(n int) bool {
		budget -= n
		return budget < 0
	}

	// 1. URL percent-encoded segments: full-scan (-1), up to 2 decoding layers.
	for _, seg := range rePrivURLEncodedSeg.FindAllString(raw, -1) {
		if len(rePrivURLPctPair.FindAllStringIndex(seg, 2)) < 2 {
			continue
		}
		curQ := seg
		curP := seg
		for depth := 0; depth < fedPrivacyMaxURLDecodeDepth; depth++ {
			changed := false
			if dec, err := url.QueryUnescape(curQ); err == nil && dec != curQ {
				if consume(len(dec)) || g.matchesDecodedHighRiskBytes([]byte(dec)) {
					return true
				}
				curQ = dec
				changed = true
			}
			if dec, err := url.PathUnescape(curP); err == nil && dec != curP {
				if dec != curQ {
					if consume(len(dec)) || g.matchesDecodedHighRiskBytes([]byte(dec)) {
						return true
					}
				}
				curP = dec
				changed = true
			}
			if !changed {
				break
			}
		}
	}

	// 2. Multi-line Base64 / Base64URL blocks (lines >= 16 chars, full block, no truncation).
	for _, blk := range rePrivBase64Multiln.FindAllString(raw, -1) {
		compact := strings.Map(func(r rune) rune {
			if r == '\r' || r == '\n' || r == ' ' || r == '\t' {
				return -1
			}
			return r
		}, blk)
		if g.checkBase64Candidate(compact, &budget) {
			return true
		}
	}

	// 3. Single-line Base64 / Base64URL segments (full-scan -1, full segment decode without truncation).
	for _, seg := range rePrivBase64Seg.FindAllString(raw, -1) {
		if g.checkBase64Candidate(seg, &budget) {
			return true
		}
	}

	// 4. Even-length Hex strings (>= 64 hex chars, full-scan -1, full segment decode, no utf8 pre-gate).
	for _, seg := range rePrivHexSeg.FindAllString(raw, -1) {
		if len(seg)%2 != 0 {
			continue
		}
		if len(seg)/2 > budget {
			return true // Fail-Closed on decode budget exhaustion
		}
		decoded, err := hex.DecodeString(seg)
		if err != nil || len(decoded) < 16 {
			continue
		}
		if consume(len(decoded)) || g.matchesDecodedHighRiskBytes(decoded) {
			return true
		}
	}
	return false
}

func (g *EgressPrivacyGateway) checkBase64Candidate(seg string, budget *int) bool {
	if len(seg) < 32 {
		return false
	}
	hasStdChars := strings.ContainsAny(seg, "+/")
	hasURLChars := strings.ContainsAny(seg, "-_")
	if hasStdChars && hasURLChars {
		return false
	}
	trimmed := strings.TrimRight(seg, "=")
	if len(trimmed)%4 == 1 {
		return false
	}

	var enc *base64.Encoding
	in := seg
	if hasURLChars {
		if strings.HasSuffix(seg, "=") {
			enc = base64.URLEncoding
		} else {
			enc = base64.RawURLEncoding
			in = trimmed
		}
	} else {
		if strings.HasSuffix(seg, "=") {
			enc = base64.StdEncoding
		} else {
			enc = base64.RawStdEncoding
			in = trimmed
		}
	}

	estLen := enc.DecodedLen(len(in))
	if estLen > *budget {
		*budget = -1
		return true // Fail-Closed on decode budget exhaustion
	}
	decoded, err := enc.DecodeString(in)
	if err != nil || len(decoded) < 16 {
		return false
	}
	*budget -= len(decoded)
	if *budget < 0 {
		return true
	}
	return g.matchesDecodedHighRiskBytes(decoded)
}

// asciiLowerSameLen lowercases ASCII 'A'-'Z' ONLY, preserving exact 1:1 byte lengths and
// offsets for all Unicode inputs (prevents Turkish 'İ' byte-length expansion panic, P1-8).
func asciiLowerSameLen(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		b.WriteByte(c)
	}
	return b.String()
}

func hasParentDirSegment(rel string) bool {
	norm := strings.ReplaceAll(rel, `\`, "/")
	for _, seg := range strings.Split(norm, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

func relativizeAllowedRoots(text string, allowedRoots []string) string {
	if len(allowedRoots) == 0 {
		return text
	}
	type rootVariant struct {
		prefix string
		fold   bool
	}
	var variants []rootVariant
	seen := make(map[string]bool)
	for _, r := range allowedRoots {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		cleaned := filepath.Clean(r)
		slash := strings.ReplaceAll(filepath.ToSlash(cleaned), `\`, "/")
		backslash := strings.ReplaceAll(slash, "/", `\`)
		isWin := len(slash) >= 2 && slash[1] == ':'
		for _, v := range []string{slash, backslash} {
			v = strings.TrimRight(v, `/\`)
			if v == "" || seen[v] {
				continue
			}
			seen[v] = true
			variants = append(variants, rootVariant{prefix: v, fold: isWin})
		}
	}
	// Longest prefix first so nested roots match accurately.
	sort.Slice(variants, func(i, j int) bool {
		return len(variants[i].prefix) > len(variants[j].prefix)
	})

	for _, rv := range variants {
		text = replaceRootWithWorkspace(text, rv.prefix, rv.fold)
	}
	return text
}

func replaceRootWithWorkspace(text, prefix string, fold bool) string {
	if prefix == "" {
		return text
	}
	pLen := len(prefix)
	var b strings.Builder
	b.Grow(len(text))
	searchText := text
	searchPrefix := prefix
	if fold {
		searchText = asciiLowerSameLen(text)
		searchPrefix = asciiLowerSameLen(prefix)
	}

	i := 0
	for i < len(text) {
		idx := strings.Index(searchText[i:], searchPrefix)
		if idx < 0 {
			b.WriteString(text[i:])
			break
		}
		pos := i + idx
		end := pos + pLen
		// Ensure boundary after prefix is end-of-string, slash, backslash, whitespace, or punctuation.
		if end < len(text) {
			next := text[end]
			if next != '/' && next != '\\' && !isPathTerminator(next) {
				b.WriteString(text[i : pos+1])
				i = pos + 1
				continue
			}
		}
		if end < len(text) && (text[end] == '/' || text[end] == '\\') {
			j := end
			for j < len(text) && !isPathTerminator(text[j]) {
				j++
			}
			rel := strings.ReplaceAll(text[end:j], `\`, "/")
			// P1-8: if path contains a ".." traversal segment, skip relativization so Layer 1c
			// redacts the entire escaping host path as <HOST_PATH_REDACTED>.
			if hasParentDirSegment(rel) {
				b.WriteString(text[i:j])
				i = j
				continue
			}
			b.WriteString(text[i:pos])
			b.WriteString("<WORKSPACE>")
			b.WriteString(rel)
			i = j
		} else {
			b.WriteString(text[i:pos])
			b.WriteString("<WORKSPACE>")
			i = end
		}
	}
	return b.String()
}

func isPathTerminator(c byte) bool {
	switch c {
	case ' ', '\t', '\r', '\n', '"', '\'', '<', '>', '|', ',', ';', ')', ']', '}':
		return true
	default:
		return false
	}
}

func containsPathIgnoreCase(text, dir string) bool {
	if dir == "" || dir == "." || dir == string(filepath.Separator) {
		return false
	}
	low := asciiLowerSameLen(text)
	slash := asciiLowerSameLen(strings.TrimRight(filepath.ToSlash(filepath.Clean(dir)), "/"))
	back := strings.ReplaceAll(slash, "/", `\`)
	return (slash != "" && strings.Contains(low, slash)) || (back != "" && strings.Contains(low, back))
}

func replacePathPrefix(text, dir, placeholder string) (string, int) {
	if dir == "" || dir == "." || dir == string(filepath.Separator) {
		return text, 0
	}
	slash := strings.TrimRight(filepath.ToSlash(filepath.Clean(dir)), "/")
	back := strings.ReplaceAll(slash, "/", `\`)
	total := 0
	for _, pfx := range []string{slash, back} {
		if pfx == "" {
			continue
		}
		lowText := asciiLowerSameLen(text)
		lowPfx := asciiLowerSameLen(pfx)
		if !strings.Contains(lowText, lowPfx) {
			continue
		}
		var b strings.Builder
		b.Grow(len(text))
		i := 0
		for i < len(text) {
			idx := strings.Index(lowText[i:], lowPfx)
			if idx < 0 {
				b.WriteString(text[i:])
				break
			}
			pos := i + idx
			end := pos + len(pfx)
			if end < len(text) && text[end] != '/' && text[end] != '\\' && !isPathTerminator(text[end]) {
				b.WriteString(text[i : pos+1])
				i = pos + 1
				continue
			}
			j := end
			for j < len(text) && !isPathTerminator(text[j]) {
				j++
			}
			b.WriteString(text[i:pos])
			b.WriteString(placeholder)
			total++
			i = j
		}
		text = b.String()
	}
	return text, total
}

func replaceAllCount(re *regexp.Regexp, text, replacement string) (string, int) {
	matches := re.FindAllStringIndex(text, -1)
	if len(matches) == 0 {
		return text, 0
	}
	return re.ReplaceAllString(text, replacement), len(matches)
}

func replaceWinDrivePathsOutsideWorkspace(text string) (string, int) {
	locs := rePrivWinDrivePath.FindAllStringIndex(text, -1)
	if len(locs) == 0 {
		return text, 0
	}
	var b strings.Builder
	b.Grow(len(text))
	last := 0
	count := 0
	for _, loc := range locs {
		start, end := loc[0], loc[1]
		// Skip URL schemes like http://, https://, file:/// where the letter before ':' is preceded
		// by another identifier char or followed by "://".
		if start > 0 {
			prev := text[start-1]
			if (prev >= 'a' && prev <= 'z') || (prev >= 'A' && prev <= 'Z') || (prev >= '0' && prev <= '9') || prev == '_' || prev == '+' || prev == '-' || prev == '.' {
				continue
			}
		}
		if start+3 <= len(text) && text[start+1:start+3] == ":/" && start+4 <= len(text) && text[start+3] == '/' {
			continue
		}
		b.WriteString(text[last:start])
		b.WriteString("<HOST_PATH_REDACTED>")
		last = end
		count++
	}
	if count == 0 {
		return text, 0
	}
	b.WriteString(text[last:])
	return b.String(), count
}

func (g *EgressPrivacyGateway) initIdentityRegexes() {
	g.identityReOnce.Do(func() {
		user := strings.TrimSpace(g.Username)
		host := strings.TrimSpace(g.Hostname)
		if user != "" && host != "" {
			g.reUserHost = regexp.MustCompile(`(?i)\b` + regexp.QuoteMeta(user) + `@` + regexp.QuoteMeta(host) + `\b`)
		}
		if user != "" {
			// Match DOMAIN\<user> explicitly (e.g. CORP\alice).
			g.reDomainUser = regexp.MustCompile(`(?i)\b[A-Za-z0-9._-]{2,32}\\` + regexp.QuoteMeta(user) + `\b`)
		}
	})
}

func (g *EgressPrivacyGateway) redactStructuredHostIdentity(text string) (string, int) {
	g.initIdentityRegexes()
	count := 0
	if g.reUserHost != nil {
		var n int
		text, n = replaceAllCount(g.reUserHost, text, "<HOST_IDENTITY_REDACTED>")
		count += n
	}
	if g.reDomainUser != nil {
		var n int
		text, n = replaceAllCount(g.reDomainUser, text, "<HOST_IDENTITY_REDACTED>")
		count += n
	}
	return text, count
}

func isPrivateOrInternalIPv4(ipStr string) bool {
	addr, err := netip.ParseAddr(ipStr)
	if err != nil || !addr.Is4() {
		return false
	}
	b := addr.As4()
	// RFC1918: 10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16
	if b[0] == 10 {
		return true
	}
	if b[0] == 172 && b[1] >= 16 && b[1] <= 31 {
		return true
	}
	if b[0] == 192 && b[1] == 168 {
		return true
	}
	// Tailscale / CGNAT: 100.64.0.0/10
	if b[0] == 100 && b[1] >= 64 && b[1] <= 127 {
		return true
	}
	// Link-Local: 169.254.0.0/16
	if b[0] == 169 && b[1] == 254 {
		return true
	}
	return false
}

func redactPrivateIPv4(text string) (string, int) {
	count := 0
	out := rePrivIPv4.ReplaceAllStringFunc(text, func(m string) string {
		if isPrivateOrInternalIPv4(m) {
			count++
			return "<PRIVATE_NET_REDACTED>"
		}
		return m
	})
	return out, count
}

func redactSecretAssignments(text string) (string, int) {
	count := 0
	out := rePrivSecretAssign.ReplaceAllStringFunc(text, func(m string) string {
		sub := rePrivSecretAssign.FindStringSubmatch(m)
		if len(sub) < 4 {
			return m
		}
		val := strings.Trim(sub[3], `"'`)
		// Do not re-mask already redacted placeholders or trivial boolean/null keywords.
		if rePrivRedactedMarker.MatchString(val) || strings.HasPrefix(val, "<") && strings.HasSuffix(val, "_REDACTED>") {
			return m
		}
		low := strings.ToLower(val)
		if low == "true" || low == "false" || low == "null" || low == "none" || low == "empty" || low == "redacted" {
			return m
		}
		count++
		return sub[1] + sub[2] + "<SECRET_REDACTED>"
	})
	return out, count
}

func redactContextualHighEntropy(text string) (string, int) {
	locs := rePrivTokenWord.FindAllStringIndex(text, -1)
	if len(locs) == 0 {
		return text, 0
	}
	var b strings.Builder
	b.Grow(len(text))
	last := 0
	count := 0
	for _, loc := range locs {
		start, end := loc[0], loc[1]
		tok := text[start:end]
		// Exempt placeholders, paths, UUIDs, and standard 32/40/64-char pure hex hashes (Git SHAs, MD5, SHA-256).
		if shouldExemptHighEntropyToken(text, start, end, tok) {
			continue
		}
		// Check sensitivity context within ±40 bytes.
		winStart := start - fedPrivacyContextWindow
		if winStart < 0 {
			winStart = 0
		}
		winEnd := end + fedPrivacyContextWindow
		if winEnd > len(text) {
			winEnd = len(text)
		}
		ctxWindow := text[winStart:start] + " " + text[end:winEnd]
		if !rePrivContextKeyword.MatchString(ctxWindow) {
			continue
		}
		if len(tok) >= fedPrivacyHighEntropyMinLen &&
			shannonEntropy(tok) >= fedPrivacyHighEntropyThresh &&
			charClassCount(tok) >= 3 {
			b.WriteString(text[last:start])
			b.WriteString("<HIGH_ENTROPY_REDACTED>")
			last = end
			count++
		}
	}
	if count == 0 {
		return text, 0
	}
	b.WriteString(text[last:])
	return b.String(), count
}

func shouldExemptHighEntropyToken(fullText string, start, end int, tok string) bool {
	if strings.Contains(tok, "_REDACTED") {
		return true
	}
	// Check if token is wrapped inside <...>.
	if start > 0 && end < len(fullText) && fullText[start-1] == '<' && fullText[end] == '>' {
		return true
	}
	if rePrivPureHexHash.MatchString(tok) || rePrivUUID.MatchString(tok) {
		return true
	}
	// Exempt filesystem paths and <WORKSPACE>/... relative paths.
	if strings.Contains(tok, "/") && (strings.HasPrefix(tok, "/") || (start >= len("<WORKSPACE>") && fullText[start-len("<WORKSPACE>"):start] == "<WORKSPACE>")) {
		return true
	}
	return false
}

func buildDoubleRedactedPreview(sanitized string, maxRunes int) string {
	// Collapse whitespace and apply a second pass of high-risk secret scrub just in case.
	s := strings.Join(strings.Fields(sanitized), " ")
	s = rePrivIFTPasport.ReplaceAllString(s, "<IFLYTERM_SECRET_REDACTED>")
	s = rePrivAPIKey.ReplaceAllString(s, "<API_KEY_REDACTED>")
	s = rePrivJWT.ReplaceAllString(s, "<AUTH_TOKEN_REDACTED>")
	return fedTruncateRunes(s, maxRunes)
}
