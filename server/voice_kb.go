package main

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

//go:embed assets/kb/iflyterm_help_kb.json
var embeddedHelpKBJSON []byte

const (
	voiceKBMaxOutputRunes = 1500
	voiceKBMinScore       = 1.8
	voiceKBBM25K1         = 1.2
	voiceKBBM25B          = 0.75
	voiceKBMaxEnvFieldLen = 32
)

var (
	voiceKBAllowedCategories = map[string]bool{
		"getting_started": true,
		"pairing_remote":  true,
		"federation":      true,
		"sessions_collab": true,
		"voice_call":      true,
		"composer_input":  true,
		"session_files":   true,
		"upgrade_doctor":  true,
		"troubleshooting": true,
		"platform_faq":    true,
	}
	voiceKBAllowedPlatforms = map[string]bool{
		"android":     true,
		"ios":         true,
		"web_desktop": true,
		"web_mobile":  true,
		"cli":         true,
	}

	reVoiceKBClientVersion = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,31}$`)
	reVoiceKBUAAndroidVer  = regexp.MustCompile(`(?i)iflyterm-android/([0-9]+\.[0-9]+\.[0-9]+(?:-[A-Za-z0-9.-]+)?)`)
	reVoiceKBCompoundTok   = regexp.MustCompile(`[a-z0-9]+(?:[+\-._/][a-z0-9]+)+`)
	reVoiceKBWordTok       = regexp.MustCompile(`[a-z0-9]{2,}`)
	reVoiceKBWebWord       = regexp.MustCompile(`(?:^|[^a-z0-9_/-])web(?:$|[^a-z0-9_.-])`)

	voiceKBStopBigrams = map[string]bool{
		"怎么": true, "如何": true, "什么": true, "一下": true, "哪里": true,
		"在哪": true, "怎样": true, "为什": true, "为啥": true,
		"请问": true, "帮我": true, "可以": true, "能否": true, "不能": true,
		"无法": true, "没有": true, "不是": true, "这个": true, "那个": true,
		"我的": true, "你的": true, "一个": true, "办法": true,
		"么办": true, "办呢": true, "咋办": true, "咋用": true,
	}
	voiceKBStopUnigrams = map[string]bool{
		"吗": true, "呢": true, "啊": true, "的": true, "了": true,
		"在": true, "是": true, "我": true, "你": true, "他": true,
		"它": true, "有": true, "和": true, "与": true, "或": true,
		"也": true, "都": true, "就": true, "要": true, "会": true,
		"能": true, "想": true, "看": true, "用": true, "给": true,
		"把": true, "被": true, "让": true, "到": true, "从": true,
		"对": true, "里": true, "上": true, "下": true, "不": true,
		"这": true, "那": true, "个": true, "写": true, "好": true,
		"吧": true, "呀": true, "啦": true, "咋": true, "怎": true,
		"么": true, "样": true, "请": true, "问": true, "帮": true,
	}
)

type voiceClientEnv struct {
	ServerVersion  string `json:"server_version"`
	ServerOS       string `json:"server_os"`
	ClientPlatform string `json:"client_platform"`
	ClientVersion  string `json:"client_version,omitempty"`
	ClientFlavor   string `json:"client_flavor,omitempty"`
	FlavorInferred bool   `json:"flavor_inferred,omitempty"`
	EnvSource      string `json:"env_source"`
}

type voiceKBQueryArgs struct {
	Query          string `json:"query"`
	Category       string `json:"category,omitempty"`
	TargetPlatform string `json:"target_platform,omitempty"`
}

type voiceKBDocument struct {
	SchemaVersion     int                 `json:"schema_version"`
	KBVersion         string              `json:"kb_version"`
	ASRNormalizations map[string]string   `json:"asr_normalizations"`
	Synonyms          map[string][]string `json:"synonyms"`
	Entries           []voiceKBEntry      `json:"entries"`
}

type voiceKBEntry struct {
	ID                string                     `json:"id"`
	Category          string                     `json:"category"`
	Title             string                     `json:"title"`
	Aliases           []string                   `json:"aliases"`
	Keywords          []string                   `json:"keywords"`
	MinServerVersion  string                     `json:"min_server_version"`
	MinClientVersion  string                     `json:"min_client_version"`
	RequiresFlavor    string                     `json:"requires_flavor"`
	SummarySpoken     string                     `json:"summary_spoken"`
	Platforms         map[string]voiceKBPlatform `json:"platforms"`
	CLIByOS           map[string]string          `json:"cli_by_os"`
	Troubleshoot      []voiceKBTroubleshoot      `json:"troubleshoot"`
	AntiHallucination string                     `json:"anti_hallucination"`
}

type voiceKBPlatform struct {
	Supported   bool   `json:"supported"`
	StepsSpoken string `json:"steps_spoken"`
}

type voiceKBTroubleshoot struct {
	Code      string `json:"code"`
	Symptom   string `json:"symptom"`
	FixSpoken string `json:"fix_spoken"`
}

type voiceKBEnvSummary struct {
	ServerVersion      string `json:"server_version"`
	ServerOS           string `json:"server_os"`
	ClientPlatform     string `json:"client_platform"`
	TargetPlatform     string `json:"target_platform"`
	PlatformOverridden bool   `json:"platform_overridden,omitempty"`
	ClientVersion      string `json:"client_version,omitempty"`
	ClientFlavor       string `json:"client_flavor,omitempty"`
	FlavorInferred     bool   `json:"flavor_inferred,omitempty"`
}

type voiceKBItemOut struct {
	ID                    string                `json:"id"`
	Category              string                `json:"category,omitempty"`
	Title                 string                `json:"title"`
	Supported             bool                  `json:"supported"`
	SummarySpoken         string                `json:"summary_spoken"`
	StepsSpoken           string                `json:"steps_spoken"`
	CLICommand            string                `json:"cli_command,omitempty"`
	ServerUpgradeRequired string                `json:"server_upgrade_required,omitempty"`
	ClientUpgradeRequired string                `json:"client_upgrade_required,omitempty"`
	FlavorAlert           string                `json:"flavor_alert,omitempty"`
	Troubleshoot          []voiceKBTroubleshoot `json:"troubleshoot,omitempty"`
	AntiHallucination     string                `json:"anti_hallucination,omitempty"`
}

type voiceKBResult struct {
	Matched    bool              `json:"matched"`
	EnvSummary voiceKBEnvSummary `json:"env_summary"`
	Items      []voiceKBItemOut  `json:"items,omitempty"`
	Hint       string            `json:"hint,omitempty"`
}

type voiceKBFieldTF struct {
	tf  map[string]int
	len int
}

type voiceKBIndexedDoc struct {
	entry         voiceKBEntry
	aliasesField  voiceKBFieldTF
	titleField    voiceKBFieldTF
	keywordsField voiceKBFieldTF
	bodyField     voiceKBFieldTF
	lowerAliases  []string
	lowerKeywords map[string]bool
	lowerTSCodes  []string
}

type voiceKBIndex struct {
	doc          voiceKBDocument
	docs         []voiceKBIndexedDoc
	asrPairs     [][2]string // sorted longest-key-first for deterministic one-way ASR correction
	idf          map[string]float64
	avgAliasLen  float64
	avgTitleLen  float64
	avgKeyLen    float64
	avgBodyLen   float64
	loadErr      error
}

var (
	voiceKBOnce   sync.Once
	voiceKBGlobal *voiceKBIndex
)

func getVoiceKBIndex() *voiceKBIndex {
	voiceKBOnce.Do(func() {
		voiceKBGlobal = buildVoiceKBIndex(embeddedHelpKBJSON)
	})
	return voiceKBGlobal
}

func buildVoiceKBIndex(raw []byte) *voiceKBIndex {
	idx := &voiceKBIndex{
		idf: make(map[string]float64),
	}
	if err := json.Unmarshal(raw, &idx.doc); err != nil {
		idx.loadErr = err
		return idx
	}

	// Deterministic longest-key-first one-way ASR normalization pairs.
	asrKeys := make([]string, 0, len(idx.doc.ASRNormalizations))
	for k := range idx.doc.ASRNormalizations {
		if strings.TrimSpace(k) != "" {
			asrKeys = append(asrKeys, k)
		}
	}
	sort.Slice(asrKeys, func(i, j int) bool {
		li := utf8.RuneCountInString(asrKeys[i])
		lj := utf8.RuneCountInString(asrKeys[j])
		if li != lj {
			return li > lj
		}
		return asrKeys[i] < asrKeys[j]
	})
	for _, k := range asrKeys {
		idx.asrPairs = append(idx.asrPairs, [2]string{strings.ToLower(k), strings.ToLower(idx.doc.ASRNormalizations[k])})
	}

	n := len(idx.doc.Entries)
	if n == 0 {
		return idx
	}

	df := make(map[string]int)
	idx.docs = make([]voiceKBIndexedDoc, 0, n)
	var sumAlias, sumTitle, sumKey, sumBody int

	for _, e := range idx.doc.Entries {
		aliasText := strings.Join(e.Aliases, " ")
		var keyParts []string
		keyParts = append(keyParts, e.Keywords...)
		var lowerTSCodes []string
		for _, ts := range e.Troubleshoot {
			if c := strings.ToLower(strings.TrimSpace(ts.Code)); c != "" {
				keyParts = append(keyParts, c)
				lowerTSCodes = append(lowerTSCodes, c)
			}
		}
		keyText := strings.Join(keyParts, " ")

		var bodyParts []string
		bodyParts = append(bodyParts, e.SummarySpoken, e.AntiHallucination)
		// Deterministic platform order when building body TF.
		for _, pk := range []string{"android", "web_desktop", "web_mobile", "ios", "cli"} {
			if p, ok := e.Platforms[pk]; ok && p.StepsSpoken != "" {
				bodyParts = append(bodyParts, p.StepsSpoken)
			}
		}
		for _, ts := range e.Troubleshoot {
			bodyParts = append(bodyParts, ts.Symptom, ts.FixSpoken)
		}
		bodyText := strings.Join(bodyParts, " ")

		af := buildVoiceKBFieldTF(aliasText)
		tf := buildVoiceKBFieldTF(e.Title)
		kf := buildVoiceKBFieldTF(keyText)
		bf := buildVoiceKBFieldTF(bodyText)

		sumAlias += af.len
		sumTitle += tf.len
		sumKey += kf.len
		sumBody += bf.len

		docTerms := make(map[string]struct{})
		for t := range af.tf {
			docTerms[t] = struct{}{}
		}
		for t := range tf.tf {
			docTerms[t] = struct{}{}
		}
		for t := range kf.tf {
			docTerms[t] = struct{}{}
		}
		for t := range bf.tf {
			docTerms[t] = struct{}{}
		}
		for t := range docTerms {
			df[t]++
		}

		lowerAliases := make([]string, 0, len(e.Aliases))
		for _, a := range e.Aliases {
			if la := strings.ToLower(strings.TrimSpace(a)); la != "" {
				lowerAliases = append(lowerAliases, la)
			}
		}
		lowerKeywords := make(map[string]bool, len(e.Keywords)+len(lowerTSCodes))
		for _, k := range e.Keywords {
			if lk := strings.ToLower(strings.TrimSpace(k)); lk != "" {
				lowerKeywords[lk] = true
			}
		}
		for _, c := range lowerTSCodes {
			lowerKeywords[c] = true
		}

		idx.docs = append(idx.docs, voiceKBIndexedDoc{
			entry:         e,
			aliasesField:  af,
			titleField:    tf,
			keywordsField: kf,
			bodyField:     bf,
			lowerAliases:  lowerAliases,
			lowerKeywords: lowerKeywords,
			lowerTSCodes:  lowerTSCodes,
		})
	}

	nf := float64(n)
	idx.avgAliasLen = math.Max(1.0, float64(sumAlias)/nf)
	idx.avgTitleLen = math.Max(1.0, float64(sumTitle)/nf)
	idx.avgKeyLen = math.Max(1.0, float64(sumKey)/nf)
	idx.avgBodyLen = math.Max(1.0, float64(sumBody)/nf)

	for term, freq := range df {
		idx.idf[term] = math.Log(1.0 + (nf-float64(freq)+0.5)/(float64(freq)+0.5))
	}
	return idx
}

func buildVoiceKBFieldTF(s string) voiceKBFieldTF {
	toks := tokenizeKBText(s)
	tf := make(map[string]int, len(toks))
	for _, tok := range toks {
		tf[tok]++
	}
	return voiceKBFieldTF{tf: tf, len: len(toks)}
}

func tokenizeKBText(raw string) []string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return nil
	}
	var out []string
	// 1. Preserve compound technical tokens before splitting punctuation (s1-b, m3.5, alt+p, v1.2.1-beta, exposure_closed).
	for _, ct := range reVoiceKBCompoundTok.FindAllString(s, -1) {
		out = append(out, ct)
	}
	// 2. Preserve ASCII alphanumeric words & error codes (ios, 403, 409, 503, p2p, cli, doctor).
	for _, w := range reVoiceKBWordTok.FindAllString(s, -1) {
		out = append(out, w)
	}
	// 3. Special functional symbols frequently asked about ("@" mention, fullwidth/halfwidth slash).
	if strings.Contains(s, "@") {
		out = append(out, "@")
	}
	if strings.Contains(s, "／") {
		out = append(out, "／")
	}
	// 4. CJK runs -> non-stop bigrams (plus unigram only for standalone 1-char non-stop Han).
	var hanRun []rune
	flushHan := func() {
		if len(hanRun) == 0 {
			return
		}
		if len(hanRun) == 1 {
			u := string(hanRun)
			if !voiceKBStopUnigrams[u] {
				out = append(out, u)
			}
		} else {
			for i := 0; i+1 < len(hanRun); i++ {
				bg := string(hanRun[i : i+2])
				if !voiceKBStopBigrams[bg] {
					out = append(out, bg)
				}
			}
		}
		hanRun = hanRun[:0]
	}
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			hanRun = append(hanRun, r)
		} else {
			flushHan()
		}
	}
	flushHan()
	return out
}

func (idx *voiceKBIndex) applyOneWayASR(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	for _, pair := range idx.asrPairs {
		if strings.Contains(s, pair[0]) {
			s = strings.ReplaceAll(s, pair[0], pair[1])
		}
	}
	return s
}

func (idx *voiceKBIndex) buildWeightedQueryTerms(normQuery string) (map[string]float64, map[string]bool) {
	weights := make(map[string]float64)
	origCompounds := make(map[string]bool)
	for _, ct := range reVoiceKBCompoundTok.FindAllString(normQuery, -1) {
		origCompounds[ct] = true
	}
	for _, w := range reVoiceKBWordTok.FindAllString(normQuery, -1) {
		if len(w) >= 3 && (w[0] >= '0' && w[0] <= '9') {
			origCompounds[w] = true
		}
	}
	for _, tok := range tokenizeKBText(normQuery) {
		weights[tok] = 1.0
	}
	// Down-weighted synonym expansion (0.6x) so synonyms boost recall without diluting original IDF.
	for key, vals := range idx.doc.Synonyms {
		lk := strings.ToLower(strings.TrimSpace(key))
		if lk == "" {
			continue
		}
		matchedKey := strings.Contains(normQuery, lk)
		matchedVal := false
		if !matchedKey {
			for _, v := range vals {
				lv := strings.ToLower(strings.TrimSpace(v))
				if utf8.RuneCountInString(lv) >= 2 && strings.Contains(normQuery, lv) {
					matchedVal = true
					break
				}
			}
		}
		if matchedKey {
			for _, v := range vals {
				for _, tok := range tokenizeKBText(v) {
					if _, exists := weights[tok]; !exists {
						weights[tok] = 0.6
					}
				}
			}
		} else if matchedVal {
			for _, tok := range tokenizeKBText(lk) {
				if _, exists := weights[tok]; !exists {
					weights[tok] = 0.6
				}
			}
			for _, v := range vals {
				for _, tok := range tokenizeKBText(v) {
					if _, exists := weights[tok]; !exists {
						weights[tok] = 0.6
					}
				}
			}
		}
	}
	return weights, origCompounds
}

func bm25FieldScore(f voiceKBFieldTF, avgLen float64, qTerms map[string]float64, idf map[string]float64) float64 {
	if f.len == 0 || len(qTerms) == 0 {
		return 0
	}
	var score float64
	denomBase := voiceKBBM25K1 * (1.0 - voiceKBBM25B + voiceKBBM25B*(float64(f.len)/avgLen))
	for term, qw := range qTerms {
		tf := f.tf[term]
		if tf == 0 {
			continue
		}
		termIDF := idf[term]
		if termIDF <= 0 {
			continue
		}
		tfF := float64(tf)
		score += qw * termIDF * (tfF * (voiceKBBM25K1 + 1.0)) / (tfF + denomBase)
	}
	return score
}

// isKBDevVersion treats local dev builds (including X.Y.Z-dev) as non-upgradable development builds
// strictly for KB version-alert suppression, without altering self_update.go's isDevVersion().
func isKBDevVersion(v string) bool {
	if isDevVersion(v) {
		return true
	}
	s := strings.ToLower(strings.TrimSpace(v))
	return strings.HasSuffix(s, "-dev") || strings.Contains(s, "-dev.") || strings.Contains(s, "+dev")
}

func clampVoiceEnvField(raw string) string {
	s := strings.TrimSpace(raw)
	if len(s) > voiceKBMaxEnvFieldLen {
		s = s[:voiceKBMaxEnvFieldLen]
	}
	return strings.TrimSpace(s)
}

func normalizeVoiceClientPlatform(raw string) string {
	s := strings.ToLower(clampVoiceEnvField(raw))
	if voiceKBAllowedPlatforms[s] {
		return s
	}
	return ""
}

func sanitizeVoiceClientVersion(raw string) string {
	s := clampVoiceEnvField(raw)
	if s == "" {
		return ""
	}
	if !reVoiceKBClientVersion.MatchString(s) {
		return ""
	}
	return s
}

func normalizeVoiceClientFlavor(raw string) string {
	switch strings.ToLower(clampVoiceEnvField(raw)) {
	case "standard":
		return "standard"
	case "voicebeta", "voice_beta", "beta":
		return "voiceBeta"
	default:
		return ""
	}
}

func classifyWebPlatformFromUA(ua string) string {
	low := strings.ToLower(ua)
	if strings.Contains(low, "iphone") || strings.Contains(low, "ipad") || strings.Contains(low, "ipod") ||
		(strings.Contains(low, "macintosh") && strings.Contains(low, "mobile")) {
		return "ios"
	}
	if strings.Contains(low, "android") && strings.Contains(low, "mobile") {
		return "web_mobile"
	}
	return "web_desktop"
}

func defaultVoiceClientEnv() voiceClientEnv {
	return voiceClientEnv{
		ServerVersion:  currentVersion(),
		ServerOS:       runtime.GOOS,
		ClientPlatform: "unknown",
		EnvSource:      "unknown",
	}
}

// resolveVoiceClientEnv resolves server and client platform/version/flavor using
// explicit Body > Header > Transport/RelayAuthFromContext > User-Agent priority.
// Never inspects r.TLS directly (Relay/P2P/WebGateway inject RelayAuthContext via ConnContext).
func resolveVoiceClientEnv(r *http.Request, bodyPlatform, bodyVersion, bodyFlavor string) voiceClientEnv {
	env := defaultVoiceClientEnv()

	var hdrPlatform, hdrVersion, hdrFlavor, hdrClient, ua string
	if r != nil {
		hdrPlatform = r.Header.Get("X-IFlyTerm-Client-Platform")
		hdrVersion = r.Header.Get("X-IFlyTerm-Client-Version")
		hdrFlavor = r.Header.Get("X-IFlyTerm-Client-Flavor")
		hdrClient = strings.TrimSpace(r.Header.Get("X-IFlyTerm-Client"))
		ua = strings.TrimSpace(r.Header.Get("User-Agent"))
	}

	// 1. ClientPlatform priority: Body -> Header -> X-IFlyTerm-Client/RelayAuthFromContext -> User-Agent.
	if p := normalizeVoiceClientPlatform(bodyPlatform); p != "" {
		env.ClientPlatform = p
		env.EnvSource = "body"
	} else if p := normalizeVoiceClientPlatform(hdrPlatform); p != "" {
		env.ClientPlatform = p
		env.EnvSource = "header"
	} else if strings.EqualFold(hdrClient, "cli") {
		env.ClientPlatform = "cli"
		env.EnvSource = "header"
	} else if r != nil {
		if ra, ok := RelayAuthFromContext(r.Context()); ok {
			if ra.IsMobileMTLS() {
				env.ClientPlatform = "android"
				env.EnvSource = "transport_ua"
			} else if ra.IsWebGateway() || ra.Transport == RelayTransportWeb {
				env.ClientPlatform = classifyWebPlatformFromUA(ua)
				env.EnvSource = "transport_ua"
			}
		}
		if env.ClientPlatform == "unknown" && ua != "" {
			lowUA := strings.ToLower(ua)
			switch {
			case strings.Contains(lowUA, "iflyterm-android") || strings.Contains(lowUA, "okhttp/"):
				env.ClientPlatform = "android"
				env.EnvSource = "transport_ua"
			case strings.Contains(lowUA, "iphone") || strings.Contains(lowUA, "ipad") || strings.Contains(lowUA, "ipod") ||
				(strings.Contains(lowUA, "macintosh") && strings.Contains(lowUA, "mobile")):
				env.ClientPlatform = "ios"
				env.EnvSource = "transport_ua"
			case strings.Contains(lowUA, "android") && strings.Contains(lowUA, "mobile"):
				env.ClientPlatform = "web_mobile"
				env.EnvSource = "transport_ua"
			case strings.Contains(lowUA, "mozilla/"):
				env.ClientPlatform = "web_desktop"
				env.EnvSource = "transport_ua"
			}
		}
	}

	// 2. ClientVersion priority: Body -> Header -> User-Agent regex -> "".
	if v := sanitizeVoiceClientVersion(bodyVersion); v != "" {
		env.ClientVersion = v
	} else if v := sanitizeVoiceClientVersion(hdrVersion); v != "" {
		env.ClientVersion = v
	} else if ua != "" {
		if m := reVoiceKBUAAndroidVer.FindStringSubmatch(ua); len(m) == 2 {
			env.ClientVersion = sanitizeVoiceClientVersion(m[1])
		}
	}

	// 3. ClientFlavor priority: Body -> Header -> "-beta" version suffix -> legacy Android inference.
	if f := normalizeVoiceClientFlavor(bodyFlavor); f != "" {
		env.ClientFlavor = f
	} else if f := normalizeVoiceClientFlavor(hdrFlavor); f != "" {
		env.ClientFlavor = f
	} else if env.ClientPlatform == "android" && strings.Contains(strings.ToLower(env.ClientVersion), "-beta") {
		env.ClientFlavor = "voiceBeta"
	} else if env.ClientPlatform == "android" {
		env.ClientFlavor = "voiceBeta"
		env.FlavorInferred = true
	}

	return env
}

func detectCrossPlatformOverride(normQuery string) string {
	if normQuery == "" {
		return ""
	}
	// Check iOS first so "iOS Safari 怎么用" routes to ios (explaining no native app + Safari path).
	for _, kw := range []string{"ios", "苹果手机", "iphone", "ipad"} {
		if strings.Contains(normQuery, kw) {
			return "ios"
		}
	}
	for _, kw := range []string{"手机网页", "移动网页", "safari"} {
		if strings.Contains(normQuery, kw) {
			return "web_mobile"
		}
	}
	for _, kw := range []string{"命令行", "cli", "终端命令", "powershell", "bash", "脚本安装"} {
		if strings.Contains(normQuery, kw) {
			return "cli"
		}
	}
	for _, kw := range []string{"电脑网页", "网页端", "网页版", "网页", "浏览器", "web端", "web版"} {
		if strings.Contains(normQuery, kw) {
			return "web_desktop"
		}
	}
	if reVoiceKBWebWord.MatchString(normQuery) && !strings.Contains(normQuery, "web-daemon") {
		return "web_desktop"
	}
	for _, kw := range []string{"安卓", "android", "手机端", "手机app", "手机 app"} {
		if strings.Contains(normQuery, kw) {
			return "android"
		}
	}
	return ""
}

func resolveEffectiveTargetPlatform(explicitTarget, normQuery string, env voiceClientEnv) (string, bool) {
	if explicit := strings.ToLower(strings.TrimSpace(explicitTarget)); explicit != "" && explicit != "auto" {
		if p := normalizeVoiceClientPlatform(explicit); p != "" {
			return p, env.ClientPlatform != "" && env.ClientPlatform != "unknown" && p != env.ClientPlatform
		}
	}
	if detected := detectCrossPlatformOverride(normQuery); detected != "" {
		return detected, env.ClientPlatform != "" && env.ClientPlatform != "unknown" && detected != env.ClientPlatform
	}
	if voiceKBAllowedPlatforms[env.ClientPlatform] {
		return env.ClientPlatform, false
	}
	return "android", false
}

func renderVoiceKBItem(entry voiceKBEntry, targetPlatform string, env voiceClientEnv) voiceKBItemOut {
	plat, ok := entry.Platforms[targetPlatform]
	if !ok {
		plat = entry.Platforms["android"]
	}

	item := voiceKBItemOut{
		ID:                entry.ID,
		Category:          entry.Category,
		Title:             entry.Title,
		Supported:         plat.Supported,
		SummarySpoken:     entry.SummarySpoken,
		StepsSpoken:       plat.StepsSpoken,
		AntiHallucination: entry.AntiHallucination,
	}

	// Attach server_os CLI command whenever cli_by_os is populated (regardless of targetPlatform).
	if len(entry.CLIByOS) > 0 {
		if cmd := strings.TrimSpace(entry.CLIByOS[env.ServerOS]); cmd != "" {
			item.CLICommand = cmd
		} else if cmd := strings.TrimSpace(entry.CLIByOS["common"]); cmd != "" {
			item.CLICommand = cmd
		}
	}

	// Deterministic server version check via compareSemverFull.
	if entry.MinServerVersion != "" && !isKBDevVersion(env.ServerVersion) {
		if cmp, valid := compareSemverFull(entry.MinServerVersion, env.ServerVersion); valid && cmp > 0 {
			item.ServerUpgradeRequired = fmt.Sprintf(
				"当前电脑端版本为 %s，该功能至少需要 %s，请先在电脑运行 iflyterm upgrade（或手机端更多→关于 iFlyTerm→立即远程升级服务端）升级。",
				env.ServerVersion, entry.MinServerVersion,
			)
		}
	}

	// Deterministic client version check for Android when version is known.
	if entry.MinClientVersion != "" &&
		targetPlatform == "android" &&
		env.ClientPlatform == "android" &&
		env.ClientVersion != "" &&
		!isKBDevVersion(env.ClientVersion) {
		if cmp, valid := compareSemverFull(entry.MinClientVersion, env.ClientVersion); valid && cmp > 0 {
			item.ClientUpgradeRequired = fmt.Sprintf(
				"当前手机端版本为 %s，该功能至少需要 %s，请在手机端更多→系统与关于→检查应用更新升级。",
				env.ClientVersion, entry.MinClientVersion,
			)
		}
	}

	// Deterministic flavor check for voiceBeta-only features on Android standard.
	if entry.RequiresFlavor == "voiceBeta" &&
		targetPlatform == "android" &&
		env.ClientPlatform == "android" &&
		env.ClientFlavor == "standard" {
		item.FlavorAlert = "该功能仅 iFlyTerm Beta（体验版）支持，当前为正式版；可在手机端更多→系统与关于→实验功能开启体验版更新通道原地覆盖升级，不丢主机与配置。"
	}

	if len(entry.Troubleshoot) > 0 {
		item.Troubleshoot = append([]voiceKBTroubleshoot(nil), entry.Troubleshoot...)
	}
	return item
}

func isGenericIOSUsageQuery(normQuery string) bool {
	for _, phrase := range []string{"怎么用", "怎么使用", "如何使用", "能用吗", "可以用吗", "支持吗", "有没有app", "客户端"} {
		if strings.Contains(normQuery, phrase) {
			return true
		}
	}
	return false
}

func marshalVoiceKBResultWithBudget(res voiceKBResult, maxRunes int) string {
	encode := func(r voiceKBResult) string {
		b, err := json.Marshal(r)
		if err != nil {
			return `{"matched":false,"hint":"内置知识库序列化失败"}`
		}
		return string(b)
	}
	out := encode(res)
	if utf8.RuneCountInString(out) <= maxRunes {
		return out
	}

	// Stage 2: trim secondary fields on the 2nd item while keeping core spoken guidance & alerts.
	if len(res.Items) >= 2 {
		res.Items[1].Category = ""
		res.Items[1].CLICommand = ""
		res.Items[1].Troubleshoot = nil
		res.Items[1].AntiHallucination = ""
		out = encode(res)
		if utf8.RuneCountInString(out) <= maxRunes {
			return out
		}
		// Stage 3: drop 2nd item and keep Top-1 only.
		res.Items = res.Items[:1]
		out = encode(res)
		if utf8.RuneCountInString(out) <= maxRunes {
			return out
		}
	}

	// Stage 4: field-level rune truncation on Top-1 so JSON always stays 100% valid & <= maxRunes.
	if len(res.Items) == 1 {
		if len(res.Items[0].Troubleshoot) > 1 {
			res.Items[0].Troubleshoot = res.Items[0].Troubleshoot[:1]
			out = encode(res)
			if utf8.RuneCountInString(out) <= maxRunes {
				return out
			}
		}
		if len(res.Items[0].Troubleshoot) > 0 {
			res.Items[0].Troubleshoot = nil
			out = encode(res)
			if utf8.RuneCountInString(out) <= maxRunes {
				return out
			}
		}
		for _, limit := range []int{260, 180, 120, 80} {
			res.Items[0].StepsSpoken = truncateRunes(res.Items[0].StepsSpoken, limit)
			out = encode(res)
			if utf8.RuneCountInString(out) <= maxRunes {
				return out
			}
			res.Items[0].SummarySpoken = truncateRunes(res.Items[0].SummarySpoken, limit/2)
			out = encode(res)
			if utf8.RuneCountInString(out) <= maxRunes {
				return out
			}
		}
	}
	return out
}

func lookupIFlyTermHelp(args voiceKBQueryArgs, env voiceClientEnv) string {
	idx := getVoiceKBIndex()
	if env.ServerVersion == "" {
		env.ServerVersion = currentVersion()
	}
	if env.ServerOS == "" {
		env.ServerOS = runtime.GOOS
	}
	if env.ClientPlatform == "" {
		env.ClientPlatform = "unknown"
	}

	normQuery := idx.applyOneWayASR(args.Query)
	targetPlatform, overridden := resolveEffectiveTargetPlatform(args.TargetPlatform, normQuery, env)

	summary := voiceKBEnvSummary{
		ServerVersion:      env.ServerVersion,
		ServerOS:           env.ServerOS,
		ClientPlatform:     env.ClientPlatform,
		TargetPlatform:     targetPlatform,
		PlatformOverridden: overridden,
		ClientVersion:      env.ClientVersion,
		ClientFlavor:       env.ClientFlavor,
		FlavorInferred:     env.FlavorInferred,
	}

	noMatchResp := func() string {
		return marshalVoiceKBResultWithBudget(voiceKBResult{
			Matched:    false,
			EnvSummary: summary,
			Hint:       "内置知识库暂未收录该问题，请如实告知用户未查到相关功能说明，严禁编造菜单路径或命令。",
		}, voiceKBMaxOutputRunes)
	}

	if idx.loadErr != nil || len(idx.docs) == 0 || normQuery == "" {
		return noMatchResp()
	}

	catFilter := strings.ToLower(strings.TrimSpace(args.Category))
	if !voiceKBAllowedCategories[catFilter] {
		catFilter = ""
	}

	qTerms, origCompounds := idx.buildWeightedQueryTerms(normQuery)
	origTermCount := 0
	for _, qw := range qTerms {
		if qw >= 1.0 {
			origTermCount++
		}
	}

	type scoredDoc struct {
		idx     int
		score   float64
		lexical float64
	}
	scored := make([]scoredDoc, 0, len(idx.docs))

	for i := range idx.docs {
		d := &idx.docs[i]
		sAlias := bm25FieldScore(d.aliasesField, idx.avgAliasLen, qTerms, idx.idf)
		sTitle := bm25FieldScore(d.titleField, idx.avgTitleLen, qTerms, idx.idf)
		sKey := bm25FieldScore(d.keywordsField, idx.avgKeyLen, qTerms, idx.idf)
		sBody := bm25FieldScore(d.bodyField, idx.avgBodyLen, qTerms, idx.idf)

		lexical := 3.5*sAlias + 3.0*sTitle + 2.5*sKey + 1.0*sBody
		boost := 0.0
		hasExactSignal := false

		// Exact troubleshoot error code match (+8.0).
		for _, code := range d.lowerTSCodes {
			if len(code) >= 3 && strings.Contains(normQuery, code) {
				boost += 8.0
				hasExactSignal = true
				break
			}
		}
		// Full alias substring match (+5.0).
		for _, al := range d.lowerAliases {
			if utf8.RuneCountInString(al) >= 2 && strings.Contains(normQuery, al) {
				boost += 5.0
				hasExactSignal = true
				break
			}
		}
		// Exact compound technical token or numeric error code keyword match (+3.5).
		for ct := range origCompounds {
			if d.lowerKeywords[ct] {
				boost += 3.5
				hasExactSignal = true
				break
			}
		}
		// Generic iOS usage question fallback when target platform is ios.
		if d.entry.ID == "ios_platform_support" && targetPlatform == "ios" && isGenericIOSUsageQuery(normQuery) {
			boost += 6.0
			hasExactSignal = true
		}

		// Prevent single stray generic bigram hits inside unrelated multi-token queries
		// (e.g. "帮我写个快速排序" matching only "排序" in "@提及怎么排序").
		if !hasExactSignal && origTermCount >= 3 {
			matchedOrig := 0
			for term, qw := range qTerms {
				if qw < 1.0 {
					continue
				}
				if d.aliasesField.tf[term] > 0 || d.titleField.tf[term] > 0 || d.keywordsField.tf[term] > 0 || d.bodyField.tf[term] > 0 {
					matchedOrig++
				}
			}
			if matchedOrig <= 1 {
				lexical *= 0.1
			}
		}

		total := lexical + boost
		// Category boost only applies when there is genuine lexical/exact signal so unrelated queries never false-match.
		if catFilter != "" && d.entry.Category == catFilter && total >= 0.8 {
			total += 4.0
		}

		if total >= voiceKBMinScore {
			scored = append(scored, scoredDoc{idx: i, score: total, lexical: lexical})
		}
	}

	if len(scored) == 0 {
		return noMatchResp()
	}

	sort.Slice(scored, func(i, j int) bool {
		if scored[i].score != scored[j].score {
			return scored[i].score > scored[j].score
		}
		return idx.docs[scored[i].idx].entry.ID < idx.docs[scored[j].idx].entry.ID
	})

	items := make([]voiceKBItemOut, 0, 2)
	items = append(items, renderVoiceKBItem(idx.docs[scored[0].idx].entry, targetPlatform, env))
	if len(scored) >= 2 && scored[1].score >= voiceKBMinScore && scored[1].score >= 0.45*scored[0].score {
		items = append(items, renderVoiceKBItem(idx.docs[scored[1].idx].entry, targetPlatform, env))
	}

	return marshalVoiceKBResultWithBudget(voiceKBResult{
		Matched:    true,
		EnvSummary: summary,
		Items:      items,
	}, voiceKBMaxOutputRunes)
}

var voiceKBExplicitHelpPhrases = []string{
	"怎么开", "怎么用", "怎么升", "怎么换",
	"如何使用", "怎么使用", "怎么设置", "怎么开启", "怎么关闭", "怎么发起",
	"快捷键", "圆桌", "配对", "中转", "语音怎么", "声纹", "防打断",
	"跨机", "体验版", "beta版", "iflyterm", "支持ios", "支持 ios", "ios怎么", "ios 怎么",
}

// voiceKBPrecheckMatch performs a 0ms in-memory check (explicit product-help phrases or BM25 score >= voiceKBMinScore)
// to decide whether lookup_iflyterm_help should be dynamically attached in gated tool mode.
func voiceKBPrecheckMatch(query string) bool {
	q := strings.TrimSpace(query)
	if q == "" {
		return false
	}
	idx := getVoiceKBIndex()
	normQuery := idx.applyOneWayASR(q)
	if normQuery == "" {
		return false
	}
	for _, phrase := range voiceKBExplicitHelpPhrases {
		if strings.Contains(normQuery, phrase) {
			return true
		}
	}
	if idx.loadErr != nil || len(idx.docs) == 0 {
		return false
	}

	targetPlatform, _ := resolveEffectiveTargetPlatform("auto", normQuery, voiceClientEnv{ClientPlatform: "android"})
	qTerms, origCompounds := idx.buildWeightedQueryTerms(normQuery)
	origTermCount := 0
	for _, qw := range qTerms {
		if qw >= 1.0 {
			origTermCount++
		}
	}

	for i := range idx.docs {
		d := &idx.docs[i]
		sAlias := bm25FieldScore(d.aliasesField, idx.avgAliasLen, qTerms, idx.idf)
		sTitle := bm25FieldScore(d.titleField, idx.avgTitleLen, qTerms, idx.idf)
		sKey := bm25FieldScore(d.keywordsField, idx.avgKeyLen, qTerms, idx.idf)
		sBody := bm25FieldScore(d.bodyField, idx.avgBodyLen, qTerms, idx.idf)

		lexical := 3.5*sAlias + 3.0*sTitle + 2.5*sKey + 1.0*sBody
		boost := 0.0
		hasExactSignal := false

		for _, code := range d.lowerTSCodes {
			if len(code) >= 3 && strings.Contains(normQuery, code) {
				boost += 8.0
				hasExactSignal = true
				break
			}
		}
		if !hasExactSignal {
			for _, al := range d.lowerAliases {
				if utf8.RuneCountInString(al) >= 2 && strings.Contains(normQuery, al) {
					boost += 5.0
					hasExactSignal = true
					break
				}
			}
		}
		if !hasExactSignal {
			for ct := range origCompounds {
				if d.lowerKeywords[ct] {
					boost += 3.5
					hasExactSignal = true
					break
				}
			}
		}
		if d.entry.ID == "ios_platform_support" && targetPlatform == "ios" && isGenericIOSUsageQuery(normQuery) {
			boost += 6.0
			hasExactSignal = true
		}
		if !hasExactSignal {
			matchedOrig := 0
			matchedTitleOrKey := false
			for term, qw := range qTerms {
				if qw < 1.0 || strings.HasPrefix(term, "么") {
					continue
				}
				inTK := d.titleField.tf[term] > 0 || d.keywordsField.tf[term] > 0
				if inTK {
					matchedTitleOrKey = true
				}
				if inTK || d.aliasesField.tf[term] > 0 || d.bodyField.tf[term] > 0 {
					matchedOrig++
				}
			}
			// Skip incidental single-term hits on raw conversational speech (e.g. "挂了吧" hitting
			// one bigram inside alias "后台服务挂了怎么办", or "连接池怎么配" hitting only "连接")
			// unless at least 2 substantive original terms matched (or 1 for very short title/keyword queries).
			if (origTermCount >= 3 && matchedOrig <= 1) || (matchedOrig <= 1 && !matchedTitleOrKey) {
				continue
			}
		}
		if lexical+boost >= voiceKBMinScore {
			return true
		}
	}
	return false
}
