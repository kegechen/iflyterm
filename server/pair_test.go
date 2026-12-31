package main

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"
)

func TestFilterAndSortLANCandidates(t *testing.T) {
	raw := []lanCandidate{
		{IP: "127.0.0.1", Interface: "Loopback"},
		{IP: "100.64.12.34", Interface: "Tailscale"},
		{IP: "169.254.10.20", Interface: "WLAN"},
		{IP: "8.8.8.8", Interface: "Ethernet"},
		{IP: "172.24.0.1", Interface: "vEthernet (WSL)"},
		{IP: "172.17.0.1", Interface: "docker0"},
		{IP: "192.168.56.1", Interface: "VirtualBox Host-Only"},
		{IP: "192.168.137.1", Interface: "本地连接* 2"},
		{IP: "10.0.0.8", Interface: "以太网"},
		{IP: "192.168.1.105", Interface: "WLAN"},
		{IP: "::ffff:192.168.1.105", Interface: "WLAN"}, // canonical duplicate
	}
	got := filterAndSortLANCandidates(raw)
	if len(got) != 3 {
		t.Fatalf("expected 3 real LAN candidates, got %d: %+v", len(got), got)
	}
	if got[0].IP != "192.168.1.105" {
		t.Fatalf("expected 192.168.1.105 first (preferred home/office LAN), got %+v", got[0])
	}
	if got[1].IP != "10.0.0.8" {
		t.Fatalf("expected 10.0.0.8 second, got %+v", got[1])
	}
	if got[2].IP != "192.168.137.1" {
		t.Fatalf("expected Windows hotspot 192.168.137.1 last, got %+v", got[2])
	}

	// Hotspot-only host still retains 192.168.137.1 as fallback.
	hotspotOnly := filterAndSortLANCandidates([]lanCandidate{{IP: "192.168.137.1", Interface: "Local Area Connection* 1"}})
	if len(hotspotOnly) != 1 || hotspotOnly[0].IP != "192.168.137.1" {
		t.Fatalf("expected hotspot-only fallback to remain selectable, got %+v", hotspotOnly)
	}

	// Linux systemd / macOS physical prefix priority (and xen0 must NOT get en0 bonus).
	if !isPreferredPhysicalInterfaceName("enp3s0") || !isPreferredPhysicalInterfaceName("wlp2s0") || !isPreferredPhysicalInterfaceName("en0") || !isPreferredPhysicalInterfaceName("en1") {
		t.Fatal("expected enp3s0/wlp2s0/en0/en1 to be preferred physical interfaces")
	}
	if isPreferredPhysicalInterfaceName("xen0") {
		t.Fatal("xen0 must NOT match en0 physical interface prefix")
	}

	// Empty candidate slice serializes as JSON [] rather than null.
	empty := filterAndSortLANCandidates(nil)
	b, _ := json.Marshal(buildDirectPairInfo("", empty, 7681, "http"))
	if !strings.Contains(string(b), `"candidates":[]`) {
		t.Fatalf("expected empty candidates to marshal as [], got %s", string(b))
	}
}

func TestValidateAndNormalizeDirectIP(t *testing.T) {
	if got, err := validateAndNormalizeDirectIP("192.168.1.50", "http"); err != nil || got != "192.168.1.50" {
		t.Fatalf("expected valid RFC1918 http IP, got %q err=%v", got, err)
	}
	if got, err := validateAndNormalizeDirectIP("::ffff:10.0.0.8", "http"); err != nil || got != "10.0.0.8" {
		t.Fatalf("expected IPv4-mapped RFC1918 to normalize to 10.0.0.8, got %q err=%v", got, err)
	}
	for _, bad := range []string{"8.8.8.8", "127.0.0.1", "0.0.0.0", "169.254.1.1", "fd7a:115c:a1e0::1", "not-an-ip"} {
		if _, err := validateAndNormalizeDirectIP(bad, "http"); err == nil {
			t.Fatalf("expected %q to be rejected for http direct mode", bad)
		}
	}
	if got, err := validateAndNormalizeDirectIP("8.8.8.8", "https"); err != nil || got != "8.8.8.8" {
		t.Fatalf("expected public IP allowed under https, got %q err=%v", got, err)
	}
	if _, err := validateAndNormalizeDirectIP("127.0.0.1", "https"); err == nil {
		t.Fatal("expected loopback rejected even under https")
	}
}

func TestBuildDirectPairInfoMatchesAndroidParser(t *testing.T) {
	cands := []lanCandidate{{IP: "192.168.1.88", Interface: "WLAN"}}
	info := buildDirectPairInfo("", cands, 7681, "http")
	if info.SelectedIP != "192.168.1.88" {
		t.Fatalf("unexpected selected IP: %q", info.SelectedIP)
	}
	if info.DirectURL != "http://192.168.1.88:7681" {
		t.Fatalf("unexpected direct URL: %q", info.DirectURL)
	}
	u, err := url.Parse(info.PairURI)
	if err != nil {
		t.Fatalf("invalid PairURI %q: %v", info.PairURI, err)
	}
	if u.Scheme != "iflyterm" || u.Host != "pair" {
		t.Fatalf("unexpected PairURI scheme/host: %q", info.PairURI)
	}
	q := u.Query()
	// Android AgyChatApp.parsePairUri uses addr.isNotBlank() ? TSNET : DIRECT.
	if q.Get("addr") != "" {
		t.Fatalf("direct LAN PairURI must NOT set addr= (would trigger TSNET mode): %q", info.PairURI)
	}
	if q.Get("direct") != "http://192.168.1.88:7681" {
		t.Fatalf("unexpected direct param: %q", q.Get("direct"))
	}
	if qr, err := renderTerminalQR(info.PairURI); err != nil || len(qr) < 100 {
		t.Fatalf("expected renderTerminalQR to succeed for direct URI, err=%v len=%d", err, len(qr))
	}

	httpsInfo := buildDirectPairInfo("192.168.1.88", cands, 8443, "https")
	if httpsInfo.DirectURL != "https://192.168.1.88:8443" {
		t.Fatalf("unexpected https direct URL: %q", httpsInfo.DirectURL)
	}
}

func TestBuildWebRestartArgsPreservesAllowLAN(t *testing.T) {
	got := buildWebRestartArgs(savedWebDaemonInfo{
		Port:     7681,
		NoAuth:   true,
		AllowLAN: true,
	})
	joined := strings.Join(got, " ")
	if joined != "--port 7681 --no-auth --allow-lan" {
		t.Fatalf("expected fallback restart args to preserve --allow-lan, got %q", joined)
	}
}

func TestParsePairArgsStrictValidation(t *testing.T) {
	// Misspelled flag like --derect must fail immediately instead of silently falling back to Tailscale.
	if _, err := parsePairArgs([]string{"--derect", "--ip", "192.168.10.9"}); err == nil {
		t.Fatal("expected unknown flag --derect to return an error")
	}
	if _, err := parsePairArgs([]string{"unexpected-positional"}); err == nil {
		t.Fatal("expected unexpected positional argument to return an error")
	}
	if _, err := parsePairArgs([]string{"--direct=true"}); err == nil {
		t.Fatal("expected --direct=true boolean assignment to return an error")
	}
	if _, err := parsePairArgs([]string{"--ip"}); err == nil {
		t.Fatal("expected missing --ip value to return an error")
	}
	if _, err := parsePairArgs([]string{"--port", "99999"}); err == nil {
		t.Fatal("expected out-of-range --port to return an error")
	}

	// Passing --ip implies direct mode automatically, and --ip=value / --port=value work.
	opts, err := parsePairArgs([]string{"--ip=192.168.10.9", "--port=8080", "--no-qr"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !opts.DirectMode || opts.ExplicitIP != "192.168.10.9" || opts.Port != 8080 || !opts.NoQR || opts.qrMode() != qrModeNone {
		t.Fatalf("unexpected parsed opts: %+v", opts)
	}

	// QR display mode flags (--browser-qr / --web-qr / --term-qr) and conflict validation.
	if bOpts, err := parsePairArgs([]string{"--direct", "--browser-qr"}); err != nil || bOpts.qrMode() != qrModeBrowser {
		t.Fatalf("expected --browser-qr to set qrModeBrowser, got %+v err=%v", bOpts, err)
	}
	if wOpts, err := parsePairArgs([]string{"--web-qr"}); err != nil || wOpts.qrMode() != qrModeBrowser {
		t.Fatalf("expected --web-qr alias to set qrModeBrowser, got %+v err=%v", wOpts, err)
	}
	if tOpts, err := parsePairArgs([]string{"--term-qr"}); err != nil || tOpts.qrMode() != qrModeTerm {
		t.Fatalf("expected --term-qr to set qrModeTerm, got %+v err=%v", tOpts, err)
	}
	for _, conflict := range [][]string{
		{"--no-qr", "--browser-qr"},
		{"--no-qr", "--term-qr"},
		{"--browser-qr", "--term-qr"},
		{"--browser-qr=true"},
		{"--term-qr=1"},
	} {
		if _, err := parsePairArgs(conflict); err == nil {
			t.Fatalf("expected parsePairArgs(%v) to fail", conflict)
		}
	}

	// Strict rejection in relay pair CLI too.
	if rc := runRelayPairCLI([]string{"--relay", "--waitt"}); rc != 2 {
		t.Fatalf("expected runRelayPairCLI unknown flag --waitt to exit 2, got %d", rc)
	}
	if rc := runRelayPairCLI([]string{"--relay", "--ttl", "5s"}); rc != 2 {
		t.Fatalf("expected runRelayPairCLI invalid --ttl to exit 2, got %d", rc)
	}
	for _, bad := range [][]string{
		{"--relay", "--invite="},
		{"--relay", "--invite", ""},
		{"--relay", "--ttl="},
		{"--relay", "--relay-url", "   "},
		{"--relay", "--help=foo"},
		{"--relay=true"},
		{"--help=foo"},
		{"--relay", "--no-qr", "--browser-qr"},
		{"--relay", "--browser-qr", "--term-qr"},
		{"--relay", "--no-qr=true"},
		{"--relay", "--browser-qr=1"},
		{"--relay", "--web-qr=1"},
	} {
		if rc := runPairInfo(bad); rc != 2 {
			t.Fatalf("expected runPairInfo(%v) to exit 2, got %d", bad, rc)
		}
	}
	if rOpts, rc := parseRelayPairArgs([]string{"--relay", "--browser-qr"}, nil); rc != 0 || rOpts.qrMode() != qrModeBrowser {
		t.Fatalf("expected relay --browser-qr to set qrModeBrowser, got %+v rc=%d", rOpts, rc)
	}
	if rOpts, rc := parseRelayPairArgs([]string{"--relay", "--web-qr"}, nil); rc != 0 || rOpts.qrMode() != qrModeBrowser {
		t.Fatalf("expected relay --web-qr to set qrModeBrowser, got %+v rc=%d", rOpts, rc)
	}
	if rOpts, rc := parseRelayPairArgs([]string{"--relay", "--term-qr"}, nil); rc != 0 || rOpts.qrMode() != qrModeTerm {
		t.Fatalf("expected relay --term-qr to set qrModeTerm, got %+v rc=%d", rOpts, rc)
	}
	if rOpts, rc := parseRelayPairArgs([]string{"--relay", "--no-qr"}, nil); rc != 0 || rOpts.qrMode() != qrModeNone {
		t.Fatalf("expected relay --no-qr to set qrModeNone, got %+v rc=%d", rOpts, rc)
	}
	if rc := runPairInfo([]string{"--help"}); rc != 0 {
		t.Fatalf("expected runPairInfo(--help) to exit 0, got %d", rc)
	}
	if rc := runPairInfo([]string{"--relay", "--help"}); rc != 0 {
		t.Fatalf("expected runPairInfo(--relay --help) to exit 0, got %d", rc)
	}
	if rc := runPairInfo([]string{"--derect", "--ip", "192.168.10.9"}); rc != 2 {
		t.Fatalf("expected runPairInfo unknown flag --derect to exit 2, got %d", rc)
	}
}

func TestDirectAndTailscalePairGuidanceNoAuthDeprecated(t *testing.T) {
	info := directPairInfo{
		Port:       7681,
		Scheme:     "http",
		SelectedIP: "192.168.1.88",
		DirectURL:  "http://192.168.1.88:7681",
	}

	cases := []struct {
		name string
		ws   runningWebStatus
		want string
	}{
		{
			name: "not_running",
			ws:   runningWebStatus{Running: false},
			want: "iflyterm web-daemon start --bind 192.168.1.88 --port 7681 --allow-lan",
		},
		{
			name: "loopback_only_with_token_auth",
			ws:   runningWebStatus{Running: true, Addrs: []string{"127.0.0.1:7681"}, NoAuth: false, AllowLAN: false},
			want: "iflyterm web-daemon stop && iflyterm web-daemon start --bind 192.168.1.88 --port 7681 --allow-lan",
		},
		{
			name: "lan_bound_without_allow_lan_warns_to_enable_allow_lan",
			ws:   runningWebStatus{Running: true, Addrs: []string{"192.168.1.88:7681"}, NoAuth: false, AllowLAN: false},
			want: "iflyterm web-daemon stop && iflyterm web-daemon start --bind 192.168.1.88 --port 7681 --allow-lan",
		},
		{
			name: "running_with_no_auth_warns_to_switch_back",
			ws:   runningWebStatus{Running: true, Addrs: []string{"0.0.0.0:7681"}, NoAuth: true, AllowLAN: true},
			want: "Token 鉴权",
		},
	}
	for _, tc := range cases {
		warns := formatDirectPairWarnings(info, tc.ws)
		joined := strings.Join(warns, "\n")
		if strings.Contains(joined, "--no-auth") {
			t.Fatalf("%s: direct pair guidance must NOT recommend --no-auth, got:\n%s", tc.name, joined)
		}
		if !strings.Contains(joined, "--allow-lan") {
			t.Fatalf("%s: direct pair guidance MUST include --allow-lan (with default Token auth), got:\n%s", tc.name, joined)
		}
		if !strings.Contains(joined, tc.want) {
			t.Fatalf("%s: expected guidance to contain %q, got:\n%s", tc.name, tc.want, joined)
		}
	}

	// Token-authenticated LAN server with --allow-lan should produce zero warnings!
	secureWarns := formatDirectPairWarnings(info, runningWebStatus{
		Running:  true,
		Addrs:    []string{"192.168.1.88:7681"},
		NoAuth:   false,
		AllowLAN: true,
	})
	if len(secureWarns) != 0 {
		t.Fatalf("expected zero warnings for Token-authenticated direct server with --allow-lan, got: %v", secureWarns)
	}

	// Tailscale pairing guidance must also never recommend --no-auth.
	for _, ws := range []runningWebStatus{
		{Running: false},
		{Running: true, Addrs: []string{"127.0.0.1:7681"}},
		{Running: true, Addrs: []string{"100.64.0.1:7681"}, NoAuth: true},
	} {
		joined := strings.Join(formatTailscalePairWarnings(7681, ws), "\n")
		if strings.Contains(joined, "--no-auth") {
			t.Fatalf("tailscale pair guidance must NOT recommend --no-auth, got:\n%s", joined)
		}
	}
}
