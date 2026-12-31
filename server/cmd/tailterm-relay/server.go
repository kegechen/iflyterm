package main

import (
	"container/list"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"wt-mirror/internal/relaydir"
	"wt-mirror/internal/relayproto"
)

const (
	defaultStaticVIPSub      = "static:vip"
	defaultCertCacheSize     = 2048
	defaultSubLimiterMax     = 10000
	defaultFreeSubMaxNonces  = 60
	defaultFreeSubRatePerSec = 3.0
	defaultFreeSubRateBurst  = 15.0
	defaultAdminSubRate      = 0.2 // 1 req / 5s
	defaultAdminSubBurst     = 5.0
	defaultAdminSubMaxPerMin = 10
	defaultMode2CPURate      = 400.0
	defaultMode2CPUBurst     = 400.0
)

// ServerConfig holds all runtime parameters and resource guardrails for iflyterm-relay.
type ServerConfig struct {
	PublicHost               string
	WebPublicHost            string
	AllowAnonymous           bool // immutable after startup
	Tokens                   []string
	StaticVIPOwnerSub        string
	StateDir                 string
	DirectoryURL             string
	RevocationsURL           string
	Roots                    relaydir.Roots
	IssuerPubKeys            map[string]ed25519.PublicKey
	RevocationPubKeys        map[string]ed25519.PublicKey
	LocalRevocations         LocalRevocations
	TrustedProxyCIDRs        []netip.Prefix
	ClientIPHeader           string // optional e.g. "CF-Connecting-IP" (only used when direct peer hits TrustedProxyCIDRs)
	MaxNodes                 int
	PublicMaxNodes           int
	MaxNodesPerIP            int
	MaxSessions              int
	PublicMaxSessions        int
	MaxSessionsPerNode       int
	PublicMaxSessionsPerNode int
	MaxSessionsPerUser       int
	MaxPendingPerNode        int
	MaxPendingPerIP          int
	MaxWebSessions            int
	PublicMaxWebSessions      int
	MaxWebSessionsPerFreeUser int
	MaxWebSessionsPerVIPUser  int
	MaxWebTunnelsPerFreeUser  int
	MaxPendingLogins          int
	MaxPendingLoginsPerIP     int
	MaxStreamsPerWebSession   int
	MaxWSPerWebSession        int
	WebProxyRatePerSec        float64
	WebProxyRateBurst         float64
	WebProxyWSRatePerSec      float64
	WebProxyWSRateBurst       float64
	FreeBandwidthBytesPerSec  int64 // 0 -> default 2 MiB/s; < 0 disables
	FreeBandwidthBurstBytes   int64 // 0 -> default 2 * rate
	VIPBandwidthBytesPerSec   int64 // 0 -> default 20 MiB/s; < 0 disables
	VIPBandwidthBurstBytes    int64 // 0 -> default 2 * rate
	WebTunnelIdleTimeout      time.Duration
	WebLoginTTL              time.Duration
	PendingTimeout           time.Duration
	IdleTimeout              time.Duration
	HandshakeTimeout         time.Duration
	BindingTTL               time.Duration
	MaxFreeUsers             int
	RatePerSec               float64
	RateBurst                float64
	MaxAuthFails             int
	BanDuration              time.Duration
	MaxNonceEntries          int
	MaxVIPNonceEntries       int
	MaxIPEntries             int
	HTTPClient               *http.Client
	Logger                   *log.Logger
	NowFn                    func() time.Time
}

func (c *ServerConfig) applyDefaults() {
	if c.MaxNodes <= 0 {
		c.MaxNodes = 64
	}
	if c.PublicMaxNodes <= 0 {
		if c.MaxNodes >= 64 {
			c.PublicMaxNodes = 48
		} else if c.MaxNodes > 1 {
			c.PublicMaxNodes = c.MaxNodes * 3 / 4
			if c.PublicMaxNodes <= 0 {
				c.PublicMaxNodes = 1
			}
		} else {
			c.PublicMaxNodes = c.MaxNodes
		}
	}
	if c.PublicMaxNodes > c.MaxNodes {
		c.PublicMaxNodes = c.MaxNodes
	}
	if c.MaxNodesPerIP <= 0 {
		c.MaxNodesPerIP = 12
	}
	if c.MaxSessions <= 0 {
		c.MaxSessions = 128
	}
	if c.PublicMaxSessions <= 0 {
		if c.MaxSessions >= 128 {
			c.PublicMaxSessions = 96
		} else if c.MaxSessions > 1 {
			c.PublicMaxSessions = c.MaxSessions * 3 / 4
			if c.PublicMaxSessions <= 0 {
				c.PublicMaxSessions = 1
			}
		} else {
			c.PublicMaxSessions = c.MaxSessions
		}
	}
	if c.PublicMaxSessions > c.MaxSessions {
		c.PublicMaxSessions = c.MaxSessions
	}
	if c.MaxSessionsPerNode <= 0 {
		c.MaxSessionsPerNode = 8
	}
	if c.PublicMaxSessionsPerNode <= 0 {
		if c.MaxSessionsPerNode >= 4 {
			c.PublicMaxSessionsPerNode = 4
		} else {
			c.PublicMaxSessionsPerNode = c.MaxSessionsPerNode
		}
	}
	if c.MaxSessionsPerUser <= 0 {
		c.MaxSessionsPerUser = 6
	}
	if c.MaxPendingPerNode <= 0 {
		c.MaxPendingPerNode = 4
	}
	if c.MaxPendingPerIP <= 0 {
		c.MaxPendingPerIP = 2
	}
	if c.MaxWebSessions <= 0 {
		c.MaxWebSessions = 16
	}
	if c.PublicMaxWebSessions <= 0 {
		if c.MaxWebSessions >= 16 {
			c.PublicMaxWebSessions = 10
		} else {
			c.PublicMaxWebSessions = c.MaxWebSessions
		}
	}
	if c.PublicMaxWebSessions > c.MaxWebSessions {
		c.PublicMaxWebSessions = c.MaxWebSessions
	}
	if c.MaxWebSessionsPerFreeUser <= 0 {
		c.MaxWebSessionsPerFreeUser = 2
	}
	if c.MaxWebSessionsPerVIPUser <= 0 {
		c.MaxWebSessionsPerVIPUser = 10
	}
	if c.MaxWebTunnelsPerFreeUser <= 0 {
		c.MaxWebTunnelsPerFreeUser = 2
	}
	if c.MaxPendingLogins <= 0 {
		c.MaxPendingLogins = 128
	}
	if c.MaxPendingLoginsPerIP <= 0 {
		c.MaxPendingLoginsPerIP = 4
	}
	if c.MaxStreamsPerWebSession <= 0 {
		c.MaxStreamsPerWebSession = 32
	}
	if c.MaxWSPerWebSession <= 0 {
		c.MaxWSPerWebSession = 8
	}
	if c.WebProxyRatePerSec <= 0 {
		c.WebProxyRatePerSec = 30.0
	}
	if c.WebProxyRateBurst <= 0 {
		c.WebProxyRateBurst = 60.0
	}
	if c.WebProxyWSRatePerSec <= 0 {
		c.WebProxyWSRatePerSec = 5.0
	}
	if c.WebProxyWSRateBurst <= 0 {
		c.WebProxyWSRateBurst = 15.0
	}
	if c.FreeBandwidthBytesPerSec == 0 {
		c.FreeBandwidthBytesPerSec = 2 << 20 // 2 MiB/s default for Free tier
	}
	if c.FreeBandwidthBurstBytes <= 0 && c.FreeBandwidthBytesPerSec > 0 {
		c.FreeBandwidthBurstBytes = c.FreeBandwidthBytesPerSec * 2
		if c.FreeBandwidthBurstBytes < 32*1024 {
			c.FreeBandwidthBurstBytes = 32 * 1024
		}
	}
	if c.VIPBandwidthBytesPerSec == 0 {
		c.VIPBandwidthBytesPerSec = 20 << 20 // 20 MiB/s default for VIP tier
	}
	if c.VIPBandwidthBurstBytes <= 0 && c.VIPBandwidthBytesPerSec > 0 {
		c.VIPBandwidthBurstBytes = c.VIPBandwidthBytesPerSec * 2
		if c.VIPBandwidthBurstBytes < 64*1024 {
			c.VIPBandwidthBurstBytes = 64 * 1024
		}
	}
	if c.WebTunnelIdleTimeout <= 0 {
		c.WebTunnelIdleTimeout = 90 * time.Second
	}
	if c.WebLoginTTL <= 0 {
		c.WebLoginTTL = 120 * time.Second
	}
	if c.PendingTimeout <= 0 {
		c.PendingTimeout = 6 * time.Second
	}
	if c.IdleTimeout <= 0 {
		c.IdleTimeout = 90 * time.Second
	}
	if c.HandshakeTimeout <= 0 {
		c.HandshakeTimeout = 10 * time.Second
	}
	if c.BindingTTL <= 0 {
		c.BindingTTL = DefaultBindingTTL
	}
	if c.MaxFreeUsers <= 0 {
		c.MaxFreeUsers = DefaultMaxFreeUsers
	}
	if c.RatePerSec <= 0 {
		c.RatePerSec = 15
	}
	if c.RateBurst <= 0 {
		c.RateBurst = 30
	}
	if c.MaxAuthFails <= 0 {
		c.MaxAuthFails = 10
	}
	if c.BanDuration <= 0 {
		c.BanDuration = 60 * time.Second
	}
	if c.MaxNonceEntries <= 0 {
		c.MaxNonceEntries = 10000
	}
	if c.MaxVIPNonceEntries <= 0 {
		if c.MaxNonceEntries < 2000 {
			c.MaxVIPNonceEntries = c.MaxNonceEntries
		} else {
			c.MaxVIPNonceEntries = 2000
		}
	}
	if c.MaxIPEntries <= 0 {
		c.MaxIPEntries = 10000
	}
	if c.Logger == nil {
		c.Logger = log.New(io.Discard, "", 0)
	}
	if c.NowFn == nil {
		c.NowFn = time.Now
	}
}

type authIdentity struct {
	Sub      string
	Tier     string // "vip" | "free"
	Scope    string // "full" | "pair_only"
	BindNode string
	MaxHosts int
	Kid      string
	JTI      string
	CertIAT  int64
	CertEXP  int64
	IsStatic bool
}

type ipBucket struct {
	tokens    float64
	lastRef   time.Time
	lastSeen  time.Time
	authFails int
	bannedTil time.Time
}

type subLimiter struct {
	tokens      float64
	lastRef     time.Time
	adminTokens float64
	adminRef    time.Time
	adminMinWin time.Time
	adminMinCnt int
	lastSeen    time.Time
}

type nonceTable struct {
	mu          sync.Mutex
	maxEntries  int
	entries     map[string]nonceEntry
	perSubCount map[string]int
}

type nonceEntry struct {
	exp time.Time
	sub string
}

func newNonceTable(maxEntries int) *nonceTable {
	return &nonceTable{
		maxEntries:  maxEntries,
		entries:     make(map[string]nonceEntry),
		perSubCount: make(map[string]int),
	}
}

type nonceResult int

const (
	nonceOK nonceResult = iota
	nonceReplay
	nonceSubCapped
	nonceTableFull
)

const nonceTTL = 130 * time.Second // covers full [-60s, +60s] 121s timestamp window with margin

// checkAndInsert atomically enforces replay guard, per-sub active nonce cap (if maxPerSub > 0),
// and fail-closed table cap without leaking perSubCount when overwriting expired nonces.
func (nt *nonceTable) checkAndInsert(nonce, sub string, maxPerSub int, now time.Time) nonceResult {
	nt.mu.Lock()
	defer nt.mu.Unlock()
	if ent, exists := nt.entries[nonce]; exists {
		if now.Before(ent.exp) {
			return nonceReplay
		}
		// Expired entry being replaced: decrement old sub's active count first!
		delete(nt.entries, nonce)
		if ent.sub != "" {
			if n := nt.perSubCount[ent.sub]; n <= 1 {
				delete(nt.perSubCount, ent.sub)
			} else {
				nt.perSubCount[ent.sub] = n - 1
			}
		}
	}
	if maxPerSub > 0 && sub != "" && nt.perSubCount[sub] >= maxPerSub {
		nt.pruneExpiredLocked(now)
		if nt.perSubCount[sub] >= maxPerSub {
			return nonceSubCapped
		}
	}
	if len(nt.entries) >= nt.maxEntries {
		nt.pruneExpiredLocked(now)
		if len(nt.entries) >= nt.maxEntries {
			// Fail-closed when full of unexpired nonces.
			return nonceTableFull
		}
	}
	nt.entries[nonce] = nonceEntry{exp: now.Add(nonceTTL), sub: sub}
	if sub != "" {
		nt.perSubCount[sub]++
	}
	return nonceOK
}

func (nt *nonceTable) pruneExpiredLocked(now time.Time) {
	for k, ent := range nt.entries {
		if !now.Before(ent.exp) {
			delete(nt.entries, k)
			if ent.sub != "" {
				if n := nt.perSubCount[ent.sub]; n <= 1 {
					delete(nt.perSubCount, ent.sub)
				} else {
					nt.perSubCount[ent.sub] = n - 1
				}
			}
		}
	}
}

type certCacheEntry struct {
	key   [32]byte
	epoch uint64
	cert  *relayproto.ParsedCert
}

type certLRUCache struct {
	mu      sync.Mutex
	maxSize int
	ll      *list.List
	items   map[[32]byte]*list.Element
}

func newCertLRUCache(maxSize int) *certLRUCache {
	return &certLRUCache{
		maxSize: maxSize,
		ll:      list.New(),
		items:   make(map[[32]byte]*list.Element, maxSize),
	}
}

func (c *certLRUCache) Get(key [32]byte, epoch uint64) (*relayproto.ParsedCert, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[key]; ok {
		ent := el.Value.(*certCacheEntry)
		if ent.epoch != epoch {
			delete(c.items, key)
			c.ll.Remove(el)
			return nil, false
		}
		c.ll.MoveToFront(el)
		return ent.cert, true
	}
	return nil, false
}

func (c *certLRUCache) Put(key [32]byte, epoch uint64, pc *relayproto.ParsedCert) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[key]; ok {
		c.ll.MoveToFront(el)
		ent := el.Value.(*certCacheEntry)
		ent.epoch = epoch
		ent.cert = pc
		return
	}
	el := c.ll.PushFront(&certCacheEntry{key: key, epoch: epoch, cert: pc})
	c.items[key] = el
	for c.ll.Len() > c.maxSize {
		back := c.ll.Back()
		if back == nil {
			break
		}
		ent := back.Value.(*certCacheEntry)
		delete(c.items, ent.key)
		c.ll.Remove(back)
	}
}

func (c *certLRUCache) Clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ll.Init()
	c.items = make(map[[32]byte]*list.Element, c.maxSize)
}

type pcControlNode struct {
	nodeID    string
	pubKey    ed25519.PublicKey
	clientIP  string
	ownerSub  string
	ownerTier string
	certKid   string
	jti       string
	certIAT   int64
	certExp   int64
	hostLabel string
	ws        *websocket.Conn
	sendCh    chan []byte
	ctx       context.Context
	cancel    context.CancelFunc
	createdAt time.Time
}

type activeBridge struct {
	sessionID   string
	nodeID      string
	ownerSub    string
	poolTier    string // strictly ps.ownerTier for accurate publicActive accounting
	pcKid       string
	pcJTI       string
	pcIAT       int64
	mobileKid   string
	mobileJTI   string
	mobileIAT   int64
	minCertExp  int64 // min(pcExp, mobileExp), 0 means no expiry (static VIP)
	ctx         context.Context
	cancel      context.CancelFunc
	mobileWS    *websocket.Conn
	pcWS        *websocket.Conn
	cleanupOnce sync.Once
}

type pendingReady struct {
	pcWS   *websocket.Conn
	bridge *activeBridge
}

type pendingSession struct {
	sessionID    string
	nodeID       string
	clientIP     string
	ownerSub     string
	ownerTier    string
	mobileKid    string
	mobileJTI    string
	mobileIAT    int64
	mobileExp    int64
	mobileWS     *websocket.Conn
	readyCh      chan pendingReady
	isWeb        bool
	webSessionID string
	webReadyCh   chan webPendingReady
	timer        *time.Timer
	claimed      bool
	done         bool
}

type proxyRateBucket struct {
	tokens   float64
	lastRef  time.Time
	lastSeen time.Time
}

type bwTokenBucket struct {
	mu       sync.Mutex
	rate     float64 // bytes/sec
	burst    float64 // max burst bytes
	tokens   float64
	lastRef  time.Time
	lastSeen time.Time
}

const (
	bwDirUp   = "up"
	bwDirDown = "down"
)

func (b *bwTokenBucket) wait(ctx context.Context, n int, nowFn func() time.Time) error {
	if n <= 0 || b == nil || b.rate <= 0 {
		return nil
	}
	b.mu.Lock()
	now := nowFn()
	elapsed := now.Sub(b.lastRef).Seconds()
	if elapsed > 0 {
		b.tokens += elapsed * b.rate
		if b.tokens > b.burst {
			b.tokens = b.burst
		}
		b.lastRef = now
	}
	b.lastSeen = now
	b.tokens -= float64(n)
	var waitDur time.Duration
	if b.tokens < 0 {
		waitDur = time.Duration((-b.tokens / b.rate) * float64(time.Second))
	}
	b.mu.Unlock()
	if waitDur <= 0 {
		return nil
	}
	timer := time.NewTimer(waitDur)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		// Refund unconsumed pre-deducted debt so a canceled request does not penalize
		// other live connections sharing the same OwnerSub bucket.
		b.mu.Lock()
		spentSec := nowFn().Sub(now).Seconds()
		if spentSec < 0 {
			spentSec = 0
		}
		refund := float64(n) - spentSec*b.rate
		if refund > 0 {
			b.tokens += refund
			if b.tokens > b.burst {
				b.tokens = b.burst
			}
		}
		b.mu.Unlock()
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// RelayServer implements the zero-trust iFlyTerm Rendezvous relay with dual-mode edge auth,
// VIP/Free pool isolation, 3-host quota enforcement, active unbind kick, and revocation sync.
type RelayServer struct {
	cfg ServerConfig

	tokenMu sync.RWMutex
	tokens  []string

	trust *TrustManager

	// Physically isolated VIP and Free nonce tables (bounded, fail-closed)
	vipNonces  *nonceTable
	freeNonces *nonceTable

	// Mode 2 independent Pre-Auth Ed25519 CPU limiter + verified cert LRU cache
	mode2CPUMu    sync.Mutex
	mode2CPUBkt   ipBucket
	verifiedCerts *certLRUCache

	// Per-IP token bucket & ban guard (bounded, never evicts active bans)
	ipMu           sync.Mutex
	ipBuckets      map[string]*ipBucket
	globalFallback ipBucket

	// Per-free-sub rate limiter (bounded, never penalizes IP on excess)
	subMu       sync.Mutex
	subLimiters map[string]*subLimiter

	// Per-session / per-IP Web proxy QPS & WS handshake limiters (bounded LRU eviction)
	webProxyRateMu      sync.Mutex
	webProxyHTTPBuckets map[string]*proxyRateBucket
	webProxyWSBuckets   map[string]*proxyRateBucket

	// Per-OwnerSub egress bandwidth token buckets for bridgePair (bounded)
	bwMu       sync.Mutex
	bwLimiters map[string]*bwTokenBucket

	// Node registry + session quota state + BindingStore (all mutated under stateMu)
	stateMu          sync.Mutex
	bindings         *LocalFileBindingStore
	nodes            map[string]*pcControlNode
	freeIPNodes      map[string]int
	publicNodes      int
	nodeActive       map[string]int
	nodePending      map[string]int
	userSessions     map[string]int // active + pending per sub
	pending          map[string]*pendingSession
	activeBridges    map[string]map[string]*activeBridge
	activeWebTunnels map[string]map[string]*activeWebTunnel
	webSessions      map[string]*WebGatewaySession // webSID -> session
	webSessionsByID  map[string]*WebGatewaySession // webSessionID -> session
	userWebTunnels   map[string]int                // active + pending web tunnels per sub
	ipPending        map[string]int
	totalActive      int
	totalPending     int
	publicActive     int
	publicPending    int
	webActive        int
	webPending       int
	publicWebActive  int
	publicWebPending int
	peakNodes        int
	peakSessions     int
	seenDayKey       string
	seenToday        map[string]struct{}
	seen7d           map[string]time.Time

	webGateway *WebGateway

	// Background GC lifecycle
	bgCancel context.CancelFunc
	bgWg     sync.WaitGroup

	// Lock-free telemetry counters for private admin dashboard
	startedAt        time.Time
	totalSessions    atomic.Int64
	totalBytes       atomic.Int64
	totalAuthFails   atomic.Int64
	totalRateLimited atomic.Int64

	bufPool sync.Pool

	nowFn func() time.Time
}

func NewRelayServer(cfg ServerConfig) *RelayServer {
	cfg.applyDefaults()
	tokensCopy := append([]string(nil), cfg.Tokens...)
	now := cfg.NowFn()

	bindingsPath := ""
	if strings.TrimSpace(cfg.StateDir) != "" {
		bindingsPath = filepath.Join(strings.TrimSpace(cfg.StateDir), "bindings.json")
	}
	bStore, err := NewLocalFileBindingStore(bindingsPath, cfg.MaxFreeUsers, cfg.BindingTTL)
	if err != nil {
		cfg.Logger.Printf("[WARN] load bindings store failed (%s): %v; backing up corrupt file and recreating store", bindingsPath, err)
		if bindingsPath != "" {
			backupPath := fmt.Sprintf("%s.corrupt-%d", bindingsPath, now.Unix())
			if rerr := os.Rename(bindingsPath, backupPath); rerr != nil && !os.IsNotExist(rerr) {
				cfg.Logger.Printf("[WARN] failed to backup corrupt bindings file %s -> %s: %v", bindingsPath, backupPath, rerr)
			}
			bStore, err = NewLocalFileBindingStore(bindingsPath, cfg.MaxFreeUsers, cfg.BindingTTL)
		}
		if err != nil || bStore == nil {
			cfg.Logger.Printf("[WARN] recreate bindings store failed (%s): %v; falling back to empty in-memory store", bindingsPath, err)
			bStore, _ = NewLocalFileBindingStore("", cfg.MaxFreeUsers, cfg.BindingTTL)
		}
	}

	s := &RelayServer{
		cfg:        cfg,
		tokens:     tokensCopy,
		vipNonces:  newNonceTable(cfg.MaxVIPNonceEntries),
		freeNonces: newNonceTable(cfg.MaxNonceEntries),
		mode2CPUBkt: ipBucket{
			tokens:   defaultMode2CPUBurst,
			lastRef:  now,
			lastSeen: now,
		},
		verifiedCerts:       newCertLRUCache(defaultCertCacheSize),
		ipBuckets:           make(map[string]*ipBucket),
		subLimiters:         make(map[string]*subLimiter),
		webProxyHTTPBuckets: make(map[string]*proxyRateBucket),
		webProxyWSBuckets:   make(map[string]*proxyRateBucket),
		bwLimiters:          make(map[string]*bwTokenBucket),
		globalFallback: ipBucket{
			tokens:   cfg.RateBurst * 4,
			lastRef:  now,
			lastSeen: now,
		},
		bindings:         bStore,
		nodes:            make(map[string]*pcControlNode),
		freeIPNodes:      make(map[string]int),
		nodeActive:       make(map[string]int),
		nodePending:      make(map[string]int),
		userSessions:     make(map[string]int),
		pending:          make(map[string]*pendingSession),
		activeBridges:    make(map[string]map[string]*activeBridge),
		activeWebTunnels: make(map[string]map[string]*activeWebTunnel),
		webSessions:      make(map[string]*WebGatewaySession),
		webSessionsByID:  make(map[string]*WebGatewaySession),
		userWebTunnels:   make(map[string]int),
		ipPending:        make(map[string]int),
		seenDayKey:    now.Format("2006-01-02"),
		seenToday:     make(map[string]struct{}),
		seen7d:        make(map[string]time.Time),
		startedAt:     now,
		bufPool: sync.Pool{
			New: func() any {
				b := make([]byte, 16*1024)
				return &b
			},
		},
		nowFn: cfg.NowFn,
	}

	bStore.SetSnapshotFunc(func() (uint64, *bindingsDiskFile) {
		s.stateMu.Lock()
		defer s.stateMu.Unlock()
		return s.bindings.SnapshotLocked()
	})

	s.trust = NewTrustManager(TrustConfig{
		Roots:             cfg.Roots,
		StateDir:          cfg.StateDir,
		DirectoryURL:      cfg.DirectoryURL,
		RevocationsURL:    cfg.RevocationsURL,
		IssuerPubKeys:     cfg.IssuerPubKeys,
		RevocationPubKeys: cfg.RevocationPubKeys,
		LocalRevocations:  cfg.LocalRevocations,
		HTTPClient:        cfg.HTTPClient,
		Logger:            cfg.Logger,
		NowFn:             cfg.NowFn,
		OnRevocationChg:   s.onTrustUpdated,
	})

	s.webGateway = newWebGateway(s)
	return s
}

// WebGateway returns the in-process Web gateway HTTP handler sharing stateMu with RelayServer.
func (s *RelayServer) WebGateway() *WebGateway {
	return s.webGateway
}

// StartBackground starts TrustManager sync and hourly binding GC.
func (s *RelayServer) StartBackground() {
	s.trust.Start()
	ctx, cancel := context.WithCancel(context.Background())
	s.bgCancel = cancel
	s.bgWg.Add(1)
	go func() {
		defer s.bgWg.Done()
		tk := time.NewTicker(1 * time.Hour)
		defer tk.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tk.C:
				s.stateMu.Lock()
				changed := s.bindings.GC(s.nowFn())
				s.stateMu.Unlock()
				if changed {
					s.bindings.ScheduleFlush()
				}
			}
		}
	}()
}

// FlushState stops background loops and synchronously flushes persisted bindings to disk.
func (s *RelayServer) FlushState() {
	if s.bgCancel != nil {
		s.bgCancel()
		s.bgWg.Wait()
	}
	if s.webGateway != nil {
		s.webGateway.Close()
	}
	s.trust.Stop()
	if err := s.bindings.Close(); err != nil {
		s.cfg.Logger.Printf("[WARN] flush bindings failed: %v", err)
	}
}

func (s *RelayServer) onTrustUpdated() {
	s.verifiedCerts.Clear()
	s.kickRevoked()
}

// Trust returns the server's TrustManager (for tests and SIGHUP reloads).
func (s *RelayServer) Trust() *TrustManager {
	return s.trust
}

// SetTokens atomically replaces active static VIP tokens (never downgrades to anonymous mode).
func (s *RelayServer) SetTokens(tokens []string) error {
	var valid []string
	for _, t := range tokens {
		t = strings.TrimSpace(t)
		if len(t) >= 16 {
			valid = append(valid, t)
		}
	}
	if len(valid) == 0 {
		return errors.New("no valid tokens (>=16 chars) found")
	}
	s.tokenMu.Lock()
	s.tokens = valid
	s.tokenMu.Unlock()
	return nil
}

func (s *RelayServer) getTokens() []string {
	s.tokenMu.RLock()
	defer s.tokenMu.RUnlock()
	return s.tokens
}

// checkAndInsertNonce preserves backward compatibility with existing unit tests (uses VIP nonce table).
func (s *RelayServer) checkAndInsertNonce(nonce string, now time.Time) bool {
	return s.vipNonces.checkAndInsert(nonce, "", 0, now) == nonceOK
}

// Stats returns current relay counts for monitoring/tests.
func (s *RelayServer) Stats() (nodes, pending, active int) {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	return len(s.nodes), s.totalPending, s.totalActive
}

func (s *RelayServer) effectiveStaticVIPSub() string {
	if sub := strings.TrimSpace(s.cfg.StaticVIPOwnerSub); sub != "" {
		return sub
	}
	return defaultStaticVIPSub
}

func (s *RelayServer) sameOwner(subA, subB string) bool {
	if subA == "" || subB == "" {
		return false
	}
	return subA == subB
}

func (s *RelayServer) rolloverSeenLocked(now time.Time) {
	dayKey := now.Format("2006-01-02")
	if dayKey != s.seenDayKey {
		s.seenDayKey = dayKey
		s.seenToday = make(map[string]struct{})
		for id := range s.nodes {
			if len(s.seenToday) >= 4096 {
				break
			}
			s.seenToday[id] = struct{}{}
		}
	}
	cutoff7d := now.Add(-7 * 24 * time.Hour)
	for k, ts := range s.seen7d {
		if ts.Before(cutoff7d) {
			if _, online := s.nodes[k]; !online {
				delete(s.seen7d, k)
			}
		}
	}
}

func (s *RelayServer) recordNodeSeenLocked(nodeID string, now time.Time) {
	s.rolloverSeenLocked(now)
	if _, exists := s.seenToday[nodeID]; exists || len(s.seenToday) < 4096 {
		s.seenToday[nodeID] = struct{}{}
	}
	if _, exists := s.seen7d[nodeID]; exists || len(s.seen7d) < 8192 {
		s.seen7d[nodeID] = now
	}
}

// RelayOnlineNode describes a currently connected PC control node for the private admin dashboard.
type RelayOnlineNode struct {
	NodeID         string `json:"node_id"`
	NodeShort      string `json:"node_short"`
	HostLabel      string `json:"host_label,omitempty"`
	Tier           string `json:"tier,omitempty"`
	ClientIP       string `json:"client_ip"`
	ActiveSessions int    `json:"active_sessions"`
	Pending        int    `json:"pending_sessions"`
	OnlineSince    string `json:"online_since"`
	UptimeSec      int64  `json:"uptime_sec"`
}

// RelayDashboardSnapshot holds runtime & usage metrics exposed exclusively on the private admin port.
type RelayDashboardSnapshot struct {
	PublicHost        string              `json:"public_host"`
	AnonymousMode     bool                `json:"anonymous_mode"`
	StartedAt         string              `json:"started_at"`
	UptimeSec         int64               `json:"uptime_sec"`
	ServerTime        string              `json:"server_time"`
	OnlineNodes       int                 `json:"online_nodes"`
	PublicOnlineNodes int                 `json:"public_online_nodes"`
	VIPOnlineNodes    int                 `json:"vip_online_nodes"`
	MaxNodes          int                 `json:"max_nodes"`
	PublicMaxNodes    int                 `json:"public_max_nodes"`
	PeakNodes         int                 `json:"peak_nodes"`
	ActiveSessions    int                 `json:"active_sessions"`
	WebSessions       int                 `json:"web_sessions,omitempty"`
	WebActiveTunnels  int                 `json:"web_active_tunnels,omitempty"`
	PublicSessions    int                 `json:"public_sessions"`
	PendingSessions   int                 `json:"pending_sessions"`
	MaxSessions       int                 `json:"max_sessions"`
	PublicMaxSessions int                 `json:"public_max_sessions"`
	PeakSessions      int                 `json:"peak_sessions"`
	BoundFreeUsers    int                 `json:"bound_free_users"`
	DAUNodes          int                 `json:"dau_nodes"`
	WAUNodes          int                 `json:"wau_nodes"`
	TotalSessions     int64               `json:"total_sessions"`
	TotalBytesRelayed int64               `json:"total_bytes_relayed"`
	TotalAuthFails    int64               `json:"total_auth_fails"`
	TotalRateLimited  int64               `json:"total_rate_limited"`
	BannedIPs         int                 `json:"banned_ips"`
	Goroutines        int                 `json:"goroutines"`
	HeapAllocMB       float64             `json:"heap_alloc_mb"`
	SysMemMB          float64             `json:"sys_mem_mb"`
	NumGC             uint32              `json:"num_gc"`
	Trust             TrustStatusSnapshot `json:"trust"`
	Nodes             []RelayOnlineNode   `json:"nodes"`
}

// DashboardSnapshot gathers a thread-safe usage snapshot without nested locks.
func (s *RelayServer) DashboardSnapshot() RelayDashboardSnapshot {
	now := s.nowFn()

	s.stateMu.Lock()
	s.rolloverSeenLocked(now)
	onlineList := make([]RelayOnlineNode, 0, len(s.nodes))
	for id, n := range s.nodes {
		up := int64(now.Sub(n.createdAt).Seconds())
		if up < 0 {
			up = 0
		}
		short := id
		if len(short) > 12 {
			short = short[:12]
		}
		onlineList = append(onlineList, RelayOnlineNode{
			NodeID:         id,
			NodeShort:      short,
			HostLabel:      n.hostLabel,
			Tier:           n.ownerTier,
			ClientIP:       n.clientIP,
			ActiveSessions: s.nodeActive[id],
			Pending:        s.nodePending[id],
			OnlineSince:    n.createdAt.UTC().Format(time.RFC3339),
			UptimeSec:      up,
		})
	}
	vipOnline := len(s.nodes) - s.publicNodes
	if vipOnline < 0 {
		vipOnline = 0
	}
	snap := RelayDashboardSnapshot{
		PublicHost:        s.cfg.PublicHost,
		AnonymousMode:     s.cfg.AllowAnonymous,
		StartedAt:         s.startedAt.UTC().Format(time.RFC3339),
		UptimeSec:         int64(now.Sub(s.startedAt).Seconds()),
		ServerTime:        now.UTC().Format(time.RFC3339),
		OnlineNodes:       len(s.nodes),
		PublicOnlineNodes: s.publicNodes,
		VIPOnlineNodes:    vipOnline,
		MaxNodes:          s.cfg.MaxNodes,
		PublicMaxNodes:    s.cfg.PublicMaxNodes,
		PeakNodes:         s.peakNodes,
		ActiveSessions:    s.totalActive,
		WebSessions:       len(s.webSessions),
		WebActiveTunnels:  s.webActive,
		PublicSessions:    s.publicActive + s.publicPending,
		PendingSessions:   s.totalPending,
		MaxSessions:       s.cfg.MaxSessions,
		PublicMaxSessions: s.cfg.PublicMaxSessions,
		PeakSessions:      s.peakSessions,
		BoundFreeUsers:    s.bindings.UserCount(),
		DAUNodes:          len(s.seenToday),
		WAUNodes:          len(s.seen7d),
		TotalSessions:     s.totalSessions.Load(),
		TotalBytesRelayed: s.totalBytes.Load(),
		TotalAuthFails:    s.totalAuthFails.Load(),
		TotalRateLimited:  s.totalRateLimited.Load(),
		Nodes:             onlineList,
	}
	s.stateMu.Unlock()

	snap.Trust = s.trust.StatusSnapshot()

	sort.Slice(snap.Nodes, func(i, j int) bool {
		if snap.Nodes[i].ActiveSessions != snap.Nodes[j].ActiveSessions {
			return snap.Nodes[i].ActiveSessions > snap.Nodes[j].ActiveSessions
		}
		return snap.Nodes[i].UptimeSec > snap.Nodes[j].UptimeSec
	})

	s.ipMu.Lock()
	banned := 0
	for _, b := range s.ipBuckets {
		if now.Before(b.bannedTil) {
			banned++
		}
	}
	s.ipMu.Unlock()
	snap.BannedIPs = banned

	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	snap.Goroutines = runtime.NumGoroutine()
	snap.HeapAllocMB = float64(ms.HeapAlloc) / (1024 * 1024)
	snap.SysMemMB = float64(ms.Sys) / (1024 * 1024)
	snap.NumGC = ms.NumGC
	return snap
}

func silent404(w http.ResponseWriter) {
	w.Header().Set("Connection", "close")
	w.Header().Set("Content-Length", "0")
	w.WriteHeader(http.StatusNotFound)
}

func (s *RelayServer) isTrustedProxyIP(ip netip.Addr) bool {
	if !ip.IsValid() || len(s.cfg.TrustedProxyCIDRs) == 0 {
		return false
	}
	ip = ip.Unmap()
	for _, pfx := range s.cfg.TrustedProxyCIDRs {
		if pfx.Contains(ip) {
			return true
		}
	}
	return false
}

func parseRemoteIP(remoteAddr string) netip.Addr {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	addr, err := netip.ParseAddr(strings.TrimSpace(host))
	if err != nil {
		return netip.Addr{}
	}
	return addr.Unmap()
}

// extractClientIP implements right-most untrusted XFF / explicit CF-Connecting-IP extraction.
func (s *RelayServer) extractClientIP(r *http.Request) string {
	direct := parseRemoteIP(r.RemoteAddr)
	if !direct.IsValid() {
		return r.RemoteAddr
	}
	if !s.isTrustedProxyIP(direct) {
		return direct.String()
	}
	if hdr := strings.TrimSpace(s.cfg.ClientIPHeader); hdr != "" {
		if raw := strings.TrimSpace(r.Header.Get(hdr)); raw != "" {
			if addr, err := netip.ParseAddr(raw); err == nil {
				return addr.Unmap().String()
			}
		}
		return direct.String()
	}
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		parts := strings.Split(xff, ",")
		for i := len(parts) - 1; i >= 0; i-- {
			cand := strings.TrimSpace(parts[i])
			addr, err := netip.ParseAddr(cand)
			if err != nil {
				continue
			}
			addr = addr.Unmap()
			if !s.isTrustedProxyIP(addr) {
				return addr.String()
			}
		}
	}
	return direct.String()
}

func (s *RelayServer) checkIPRate(ip string, now time.Time) bool {
	s.ipMu.Lock()
	defer s.ipMu.Unlock()

	b, ok := s.ipBuckets[ip]
	if ok {
		if now.Before(b.bannedTil) {
			return false
		}
		elapsed := now.Sub(b.lastRef).Seconds()
		if elapsed > 0 {
			b.tokens += elapsed * s.cfg.RatePerSec
			if b.tokens > s.cfg.RateBurst {
				b.tokens = s.cfg.RateBurst
			}
			b.lastRef = now
		}
		b.lastSeen = now
		if b.tokens < 1 {
			return false
		}
		b.tokens -= 1
		return true
	}

	if len(s.ipBuckets) >= s.cfg.MaxIPEntries {
		evicted := false
		var oldestKey string
		var oldestTime time.Time
		for k, v := range s.ipBuckets {
			if now.Before(v.bannedTil) {
				continue
			}
			if now.Sub(v.lastSeen) > 2*time.Minute {
				delete(s.ipBuckets, k)
				evicted = true
				continue
			}
			if oldestKey == "" || v.lastSeen.Before(oldestTime) {
				oldestKey = k
				oldestTime = v.lastSeen
			}
		}
		if !evicted && oldestKey != "" {
			delete(s.ipBuckets, oldestKey)
			evicted = true
		}
		if !evicted {
			if now.Before(s.globalFallback.bannedTil) {
				return false
			}
			elapsed := now.Sub(s.globalFallback.lastRef).Seconds()
			if elapsed > 0 {
				s.globalFallback.tokens += elapsed * (s.cfg.RatePerSec * 0.5)
				if s.globalFallback.tokens > s.cfg.RateBurst {
					s.globalFallback.tokens = s.cfg.RateBurst
				}
				s.globalFallback.lastRef = now
			}
			if s.globalFallback.tokens < 1 {
				return false
			}
			s.globalFallback.tokens -= 1
			return true
		}
	}

	s.ipBuckets[ip] = &ipBucket{
		tokens:   s.cfg.RateBurst - 1,
		lastRef:  now,
		lastSeen: now,
	}
	return true
}

func (s *RelayServer) checkMode2CPURate(now time.Time) bool {
	s.mode2CPUMu.Lock()
	defer s.mode2CPUMu.Unlock()
	elapsed := now.Sub(s.mode2CPUBkt.lastRef).Seconds()
	if elapsed > 0 {
		s.mode2CPUBkt.tokens += elapsed * defaultMode2CPURate
		if s.mode2CPUBkt.tokens > defaultMode2CPUBurst {
			s.mode2CPUBkt.tokens = defaultMode2CPUBurst
		}
		s.mode2CPUBkt.lastRef = now
	}
	if s.mode2CPUBkt.tokens < 1 {
		return false
	}
	s.mode2CPUBkt.tokens -= 1
	return true
}

// checkFreeSubRate enforces per-free-sub rate limits (bounded map, never penalizes IP).
func (s *RelayServer) checkFreeSubRate(sub string, isAdminEndpoint bool, now time.Time) bool {
	s.subMu.Lock()
	defer s.subMu.Unlock()

	lim, ok := s.subLimiters[sub]
	if !ok {
		if len(s.subLimiters) >= defaultSubLimiterMax {
			var oldestKey string
			var oldestTime time.Time
			evicted := false
			for k, v := range s.subLimiters {
				if now.Sub(v.lastSeen) > 2*time.Minute {
					delete(s.subLimiters, k)
					evicted = true
					continue
				}
				if oldestKey == "" || v.lastSeen.Before(oldestTime) {
					oldestKey = k
					oldestTime = v.lastSeen
				}
			}
			if !evicted && oldestKey != "" {
				delete(s.subLimiters, oldestKey)
			}
		}
		lim = &subLimiter{
			tokens:      defaultFreeSubRateBurst,
			lastRef:     now,
			adminTokens: defaultAdminSubBurst,
			adminRef:    now,
			adminMinWin: now,
			lastSeen:    now,
		}
		s.subLimiters[sub] = lim
	}
	lim.lastSeen = now

	elapsed := now.Sub(lim.lastRef).Seconds()
	if elapsed > 0 {
		lim.tokens += elapsed * defaultFreeSubRatePerSec
		if lim.tokens > defaultFreeSubRateBurst {
			lim.tokens = defaultFreeSubRateBurst
		}
		lim.lastRef = now
	}
	if lim.tokens < 1 {
		return false
	}

	if isAdminEndpoint {
		aElapsed := now.Sub(lim.adminRef).Seconds()
		if aElapsed > 0 {
			lim.adminTokens += aElapsed * defaultAdminSubRate
			if lim.adminTokens > defaultAdminSubBurst {
				lim.adminTokens = defaultAdminSubBurst
			}
			lim.adminRef = now
		}
		if now.Sub(lim.adminMinWin) >= time.Minute {
			lim.adminMinWin = now
			lim.adminMinCnt = 0
		}
		if lim.adminTokens < 1 || lim.adminMinCnt >= defaultAdminSubMaxPerMin {
			return false
		}
		lim.adminTokens -= 1
		lim.adminMinCnt++
	}

	lim.tokens -= 1
	return true
}

func (s *RelayServer) recordAuthFail(ip string, now time.Time) {
	s.totalAuthFails.Add(1)
	s.ipMu.Lock()
	defer s.ipMu.Unlock()
	b, ok := s.ipBuckets[ip]
	if !ok {
		if len(s.ipBuckets) >= s.cfg.MaxIPEntries {
			s.globalFallback.authFails++
			s.globalFallback.tokens = 0
			if s.globalFallback.authFails >= s.cfg.MaxAuthFails {
				s.globalFallback.bannedTil = now.Add(10 * time.Second)
				s.globalFallback.authFails = 0
			}
			return
		}
		b = &ipBucket{
			tokens:   s.cfg.RateBurst,
			lastRef:  now,
			lastSeen: now,
		}
		s.ipBuckets[ip] = b
	}
	b.lastSeen = now
	b.authFails++
	if b.authFails >= s.cfg.MaxAuthFails {
		b.bannedTil = now.Add(s.cfg.BanDuration)
		b.authFails = 0
	}
}

func singleHeader(r *http.Request, name string) (string, bool) {
	vals := r.Header.Values(name)
	if len(vals) != 1 {
		return "", false
	}
	return strings.TrimSpace(vals[0]), true
}

func parseStrictQuery(r *http.Request, path string) (actionParam string, sessionID string, purpose string, ok bool) {
	switch path {
	case relayproto.PathPC, relayproto.PathUnbind, relayproto.PathBindings:
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			return "", "", "", false
		}
		return "", "", "", true
	case relayproto.PathConnect:
		if r.URL.RawQuery == "" {
			if r.URL.ForceQuery {
				return "", "", "", false
			}
			return "purpose=mux", "", "mux", true
		}
		q, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil {
			return "", "", "", false
		}
		for k, vals := range q {
			if k != "purpose" || len(vals) != 1 {
				return "", "", "", false
			}
		}
		p := strings.TrimSpace(q.Get("purpose"))
		if p == "" {
			p = "mux"
		}
		if p != "mux" && p != "pair" {
			return "", "", "", false
		}
		return "purpose=" + p, "", p, true
	case relayproto.PathData:
		q, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil || len(q) != 1 {
			return "", "", "", false
		}
		vals := q["session"]
		if len(vals) != 1 {
			return "", "", "", false
		}
		sid := strings.TrimSpace(vals[0])
		if !relayproto.IsLowerHex(sid, 32) {
			return "", "", "", false
		}
		return "session=" + sid, sid, "", true
	default:
		return "", "", "", false
	}
}

// ServeHTTP enforces strict edge checks before dispatching to Relay endpoints.
func (s *RelayServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	now := s.nowFn()
	path := r.URL.Path

	// 1. Method, path, Origin, Content-Length, Host, Query whitelist.
	isWSPath := false
	isAdminPath := false
	switch path {
	case relayproto.PathPC, relayproto.PathConnect, relayproto.PathData:
		if r.Method != http.MethodGet {
			silent404(w)
			return
		}
		isWSPath = true
	case relayproto.PathUnbind:
		if r.Method != http.MethodPost {
			silent404(w)
			return
		}
		if r.ContentLength != 0 || len(r.TransferEncoding) > 0 {
			silent404(w)
			return
		}
		isAdminPath = true
	case relayproto.PathBindings:
		if r.Method != http.MethodGet {
			silent404(w)
			return
		}
		isAdminPath = true
	default:
		silent404(w)
		return
	}

	// Native clients never send browser Origin headers.
	if r.Header.Get("Origin") != "" {
		silent404(w)
		return
	}

	if s.cfg.PublicHost != "" {
		if relayproto.CanonicalHost(r.Host) != relayproto.CanonicalHost(s.cfg.PublicHost) {
			silent404(w)
			return
		}
	}

	actionParam, sessionID, purpose, qOK := parseStrictQuery(r, path)
	if !qOK {
		silent404(w)
		return
	}

	// 2. Source IP rate limit & ban check.
	clientIP := s.extractClientIP(r)
	if !s.checkIPRate(clientIP, now) {
		s.totalRateLimited.Add(1)
		silent404(w)
		return
	}

	// 3. Single-valued X-TT-Node format validation.
	nodeID, okNode := singleHeader(r, relayproto.HeaderNode)
	if !okNode || !relayproto.IsLowerHex(nodeID, 32) {
		s.recordAuthFail(clientIP, now)
		silent404(w)
		return
	}
	if path == relayproto.PathBindings && nodeID != relayproto.ZeroNodeID {
		s.recordAuthFail(clientIP, now)
		silent404(w)
		return
	}

	// 4. Dual-mode Edge Auth (Mode 1 Legacy Static VIP HMAC | Mode 2 ift1 Ed25519 Passport).
	var caller authIdentity
	if s.cfg.AllowAnonymous {
		caller = authIdentity{
			Sub:      "anon:" + nodeID,
			Tier:     relayproto.TierVIP,
			Scope:    relayproto.ScopeFull,
			MaxHosts: 0,
			IsStatic: true,
		}
	} else {
		tsStr, okTs := singleHeader(r, relayproto.HeaderTs)
		nonce, okNonce := singleHeader(r, relayproto.HeaderNonce)
		sig, okSig := singleHeader(r, relayproto.HeaderSig)
		if !okTs || !okNonce || !okSig || len(tsStr) == 0 || len(tsStr) > 20 || !relayproto.IsLowerHex(nonce, 32) {
			s.recordAuthFail(clientIP, now)
			silent404(w)
			return
		}
		ts, err := parseStrictInt64(tsStr)
		if err != nil {
			s.recordAuthFail(clientIP, now)
			silent404(w)
			return
		}
		diff := now.Unix() - ts
		if diff < -60 || diff > 60 {
			s.recordAuthFail(clientIP, now)
			silent404(w)
			return
		}

		certVals := r.Header.Values(relayproto.HeaderCert)
		if len(certVals) == 0 {
			// Mode 1: Legacy static VIP HMAC token
			toks := s.getTokens()
			if len(toks) == 0 || !relayproto.IsLowerHex(sig, 64) {
				s.recordAuthFail(clientIP, now)
				silent404(w)
				return
			}
			if !relayproto.VerifyEdgeSig(toks, sig, r.Method, path, nodeID, sessionID, ts, nonce) {
				s.recordAuthFail(clientIP, now)
				silent404(w)
				return
			}
			if res := s.vipNonces.checkAndInsert(nonce, "", 0, now); res != nonceOK {
				if res == nonceReplay {
					s.recordAuthFail(clientIP, now)
				} else {
					s.totalRateLimited.Add(1)
				}
				silent404(w)
				return
			}
			caller = authIdentity{
				Sub:      s.effectiveStaticVIPSub(),
				Tier:     relayproto.TierVIP,
				Scope:    relayproto.ScopeFull,
				MaxHosts: 0,
				IsStatic: true,
			}
		} else {
			// Mode 2: Stateless ift1 Ed25519 Passport
			if len(certVals) != 1 || !relayproto.IsLowerHex(sig, 128) || !s.trust.HasIssuerKeys() {
				s.recordAuthFail(clientIP, now)
				silent404(w)
				return
			}
			if isWSPath && !strings.EqualFold(strings.TrimSpace(r.Header.Get("Upgrade")), "websocket") {
				silent404(w)
				return
			}
			certHdr := strings.TrimSpace(certVals[0])
			// Cheap metadata + expiry + revocation + scope pre-checks BEFORE Ed25519 verify!
			pc, perr := relayproto.ParsePassportCertHeader(certHdr)
			if perr != nil {
				s.recordAuthFail(clientIP, now)
				silent404(w)
				return
			}
			if err := relayproto.CheckCertTimeWindow(&pc.Payload, now); err != nil {
				// Zero Ed25519 CPU spent on expired certs; client checks payload.exp locally!
				s.recordAuthFail(clientIP, now)
				silent404(w)
				return
			}
			trustEpoch := s.trust.Epoch()
			issuerPub, okKid := s.trust.GetIssuerKey(pc.Payload.Kid)
			if !okKid {
				s.recordAuthFail(clientIP, now)
				silent404(w)
				return
			}
			if s.trust.IsRevoked(pc.Payload.Sub, pc.Payload.JTI, pc.Payload.IAT) {
				s.recordAuthFail(clientIP, now)
				silent404(w)
				return
			}
			if pc.Payload.Scope == relayproto.ScopePairOnly {
				if path != relayproto.PathConnect || purpose != "pair" || nodeID != pc.Payload.BindNode {
					s.recordAuthFail(clientIP, now)
					silent404(w)
					return
				}
			}
			if pc.Payload.Tier == relayproto.TierFree && s.trust.IsRevocationsHardExpired(now) {
				s.totalRateLimited.Add(1)
				silent404(w)
				return
			}

			// Independent Mode 2 Pre-Auth Ed25519 CPU guardrail.
			if !s.checkMode2CPURate(now) {
				s.totalRateLimited.Add(1)
				silent404(w)
				return
			}

			// Issuer signature verification (with epoch-tagged bounded verified-cert LRU cache).
			certHash := sha256.Sum256([]byte(certHdr))
			if _, cached := s.verifiedCerts.Get(certHash, trustEpoch); !cached {
				if !ed25519.Verify(issuerPub, relayproto.PassportIssuerSignMessage(pc.PayloadRaw), pc.IssuerSig) {
					s.recordAuthFail(clientIP, now)
					silent404(w)
					return
				}
				if s.trust.Epoch() == trustEpoch {
					s.verifiedCerts.Put(certHash, trustEpoch, pc)
				}
			}

			// User Ed25519 edge signature verification bound to canonicalHost + actionParam.
			canonHost := s.canonicalHostForReg(r)
			if !relayproto.VerifyEdgeV2Sig(pc.UserPub, sig, canonHost, r.Method, path, nodeID, actionParam, ts, nonce) {
				s.recordAuthFail(clientIP, now)
				silent404(w)
				return
			}

			// Isolated VIP / Free Nonce tables & per-free-sub limiter (never penalizes IP on sub cap or table full!).
			if pc.Payload.Tier == relayproto.TierVIP {
				if res := s.vipNonces.checkAndInsert(nonce, "", 0, now); res != nonceOK {
					if res == nonceReplay {
						s.recordAuthFail(clientIP, now)
					} else {
						s.totalRateLimited.Add(1)
					}
					silent404(w)
					return
				}
			} else {
				if !s.checkFreeSubRate(pc.Payload.Sub, isAdminPath, now) {
					s.totalRateLimited.Add(1)
					silent404(w)
					return
				}
				if res := s.freeNonces.checkAndInsert(nonce, pc.Payload.Sub, defaultFreeSubMaxNonces, now); res != nonceOK {
					if res == nonceReplay {
						s.recordAuthFail(clientIP, now)
					} else {
						// Do NOT penalize source IP for per-sub cap or free table full (protects shared NAT VIPs).
						s.totalRateLimited.Add(1)
					}
					silent404(w)
					return
				}
			}

			caller = authIdentity{
				Sub:      pc.Payload.Sub,
				Tier:     pc.Payload.Tier,
				Scope:    pc.Payload.Scope,
				BindNode: pc.Payload.BindNode,
				MaxHosts: pc.Payload.MaxHosts,
				Kid:      pc.Payload.Kid,
				JTI:      pc.Payload.JTI,
				CertIAT:  pc.Payload.IAT,
				CertEXP:  pc.Payload.EXP,
			}
		}
	}

	switch path {
	case relayproto.PathPC:
		s.handlePCControl(w, r, nodeID, clientIP, caller)
	case relayproto.PathConnect:
		s.handleMobileConnect(w, r, nodeID, clientIP, purpose, caller)
	case relayproto.PathData:
		s.handlePCData(w, r, nodeID, sessionID, caller)
	case relayproto.PathUnbind:
		s.handleUnbind(w, nodeID, caller)
	case relayproto.PathBindings:
		s.handleListBindings(w, caller)
	}
}

func parseStrictInt64(s string) (int64, error) {
	if len(s) == 0 || len(s) > 19 {
		return 0, errors.New("invalid length")
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, errors.New("non-digit")
		}
	}
	return strconv.ParseInt(s, 10, 64)
}

func acceptWS(w http.ResponseWriter, r *http.Request) (*websocket.Conn, error) {
	return websocket.Accept(w, r, &websocket.AcceptOptions{
		CompressionMode:    websocket.CompressionDisabled,
		InsecureSkipVerify: true, // Non-browser native clients; edge auth + Origin + Host already verified
	})
}

func (s *RelayServer) canonicalHostForReg(r *http.Request) string {
	if s.cfg.PublicHost != "" {
		return relayproto.CanonicalHost(s.cfg.PublicHost)
	}
	return relayproto.CanonicalHost(r.Host)
}

func (s *RelayServer) handlePCControl(w http.ResponseWriter, r *http.Request, headerNodeID, clientIP string, caller authIdentity) {
	ws, err := acceptWS(w, r)
	if err != nil {
		return
	}
	ws.SetReadLimit(relayproto.MaxControlReadLimit)

	regCtx, regCancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer regCancel()

	nonce, err := relayproto.RandomHex(32)
	if err != nil {
		_ = ws.Close(websocket.StatusInternalError, "rand")
		return
	}
	serverTS := s.nowFn().Unix()
	chalBytes, _ := json.Marshal(relayproto.ControlMsg{
		Type:     "challenge",
		Nonce:    nonce,
		ServerTS: serverTS,
	})
	if err := ws.Write(regCtx, websocket.MessageText, chalBytes); err != nil {
		_ = ws.CloseNow()
		return
	}

	typ, raw, err := ws.Read(regCtx)
	if err != nil || typ != websocket.MessageText {
		_ = ws.Close(websocket.StatusPolicyViolation, "auth_timeout")
		return
	}
	var reg relayproto.ControlMsg
	if err := json.Unmarshal(raw, &reg); err != nil || reg.Type != "register" {
		_ = ws.Close(websocket.StatusPolicyViolation, "bad_register")
		return
	}
	if reg.NodeID != headerNodeID {
		s.recordAuthFail(clientIP, s.nowFn())
		_ = ws.Close(websocket.StatusPolicyViolation, "node_mismatch")
		return
	}
	pubRaw, err := base64.StdEncoding.DecodeString(reg.PubKey)
	if err != nil || len(pubRaw) != ed25519.PublicKeySize {
		s.recordAuthFail(clientIP, s.nowFn())
		_ = ws.Close(websocket.StatusPolicyViolation, "bad_pubkey")
		return
	}
	sigRaw, err := base64.StdEncoding.DecodeString(reg.Sig)
	if err != nil || len(sigRaw) != ed25519.SignatureSize {
		s.recordAuthFail(clientIP, s.nowFn())
		_ = ws.Close(websocket.StatusPolicyViolation, "bad_sig")
		return
	}
	if relayproto.DeriveNodeID(ed25519.PublicKey(pubRaw)) != headerNodeID {
		s.recordAuthFail(clientIP, s.nowFn())
		_ = ws.Close(websocket.StatusPolicyViolation, "node_id_mismatch")
		return
	}

	canonHost := s.canonicalHostForReg(r)
	rebind := false
	var regMsg []byte
	if reg.RegVer == 2 {
		rebind = reg.Rebind
		regMsg = relayproto.BuildRegSignMessageV2(canonHost, headerNodeID, nonce, serverTS, rebind)
	} else {
		// v1 register frame cannot claim rebind=true (unsigned in v1)
		regMsg = relayproto.BuildRegSignMessage(canonHost, headerNodeID, nonce, serverTS)
	}
	if !ed25519.Verify(ed25519.PublicKey(pubRaw), regMsg, sigRaw) {
		s.recordAuthFail(clientIP, s.nowFn())
		_ = ws.Close(websocket.StatusPolicyViolation, "sig_invalid")
		return
	}

	hostLabel := relayproto.SanitizeMetadata(reg.HostLabel, 32)
	now := s.nowFn()
	connCtx, connCancel := context.WithCancel(context.Background())
	node := &pcControlNode{
		nodeID:    headerNodeID,
		pubKey:    append(ed25519.PublicKey(nil), pubRaw...),
		clientIP:  clientIP,
		ownerSub:  caller.Sub,
		ownerTier: caller.Tier,
		certKid:   caller.Kid,
		jti:       caller.JTI,
		certIAT:   caller.CertIAT,
		certExp:   caller.CertEXP,
		hostLabel: hostLabel,
		ws:        ws,
		sendCh:    make(chan []byte, 16),
		ctx:       connCtx,
		cancel:    connCancel,
		createdAt: now,
	}

	// Atomic admission checks FIRST, then evict old owner / commit node & binding under stateMu.
	var replaced *pcControlNode
	var oldOwnerBridges []*activeBridge
	var oldOwnerWebTunnels []*activeWebTunnel
	var oldOwnerWebSessions []*WebGatewaySession
	var flushNewVersion uint64
	var scheduleFlush bool

	s.stateMu.Lock()
	if s.isCallerRevokedLocked(&caller) {
		s.stateMu.Unlock()
		connCancel()
		sendCtrlAndClose(ws, relayproto.ControlMsg{Type: "error", Code: "revoked"}, websocket.StatusPolicyViolation, "revoked")
		return
	}
	existing, hasExisting := s.nodes[headerNodeID]

	// 1. Capacity & Free-pool / IP admission checks (BEFORE mutating existing state).
	if !hasExisting {
		if len(s.nodes) >= s.cfg.MaxNodes {
			s.stateMu.Unlock()
			connCancel()
			_ = ws.Close(relayproto.CloseBusy, "max_nodes")
			return
		}
		if caller.Tier == relayproto.TierFree {
			if s.publicNodes >= s.cfg.PublicMaxNodes {
				s.stateMu.Unlock()
				connCancel()
				sendCtrlAndClose(ws, relayproto.ControlMsg{Type: "error", Code: "busy"}, relayproto.CloseBusy, "public_max_nodes")
				return
			}
			if s.freeIPNodes[clientIP] >= s.cfg.MaxNodesPerIP {
				s.stateMu.Unlock()
				connCancel()
				sendCtrlAndClose(ws, relayproto.ControlMsg{Type: "error", Code: "busy"}, relayproto.CloseBusy, "max_nodes_per_ip")
				return
			}
		}
	} else {
		// Replacing an existing online node: check free pool/IP deltas if tier or IP changes.
		willAddPublic := caller.Tier == relayproto.TierFree && existing.ownerTier != relayproto.TierFree
		if willAddPublic && s.publicNodes >= s.cfg.PublicMaxNodes {
			s.stateMu.Unlock()
			connCancel()
			sendCtrlAndClose(ws, relayproto.ControlMsg{Type: "error", Code: "busy"}, relayproto.CloseBusy, "public_max_nodes")
			return
		}
		willAddFreeIP := caller.Tier == relayproto.TierFree && (existing.ownerTier != relayproto.TierFree || existing.clientIP != clientIP)
		if willAddFreeIP && s.freeIPNodes[clientIP] >= s.cfg.MaxNodesPerIP {
			s.stateMu.Unlock()
			connCancel()
			sendCtrlAndClose(ws, relayproto.ControlMsg{Type: "error", Code: "busy"}, relayproto.CloseBusy, "max_nodes_per_ip")
			return
		}
	}

	// 2. Free-tier binding quota & tombstone checks (BEFORE touching existing node!).
	if caller.Tier == relayproto.TierFree {
		boundCnt, newBinding, tombstoned, limitReached, berr := s.bindings.UpsertNode(
			caller.Sub, headerNodeID, hostLabel, caller.JTI, caller.MaxHosts, rebind, now,
		)
		if berr != nil {
			s.stateMu.Unlock()
			connCancel()
			sendCtrlAndClose(ws, relayproto.ControlMsg{Type: "error", Code: "busy"}, relayproto.CloseBusy, "binding_store_full")
			return
		}
		if tombstoned {
			s.stateMu.Unlock()
			connCancel()
			sendCtrlAndClose(ws, relayproto.ControlMsg{
				Type:    "error",
				Code:    "unbound",
				Message: "该主机已解绑，请重新运行 iflyterm pair --relay 绑定",
			}, relayproto.CloseUnbound, "unbound")
			return
		}
		if limitReached {
			s.stateMu.Unlock()
			connCancel()
			sendCtrlAndClose(ws, relayproto.ControlMsg{
				Type:       "error",
				Code:       "host_limit_reached",
				MaxHosts:   caller.MaxHosts,
				BoundCount: boundCnt,
				Message:    "已达免费主机上限，请在手机端移除不用的主机后再试",
			}, relayproto.CloseHostLimit, "host_limit_reached")
			return
		}
		if newBinding {
			flushNewVersion = s.bindings.DirtyVersion()
		} else {
			scheduleFlush = true
		}
	}

	// 3. All admission checks passed! Now safely replace existing node & kick old owner if owner changed.
	if hasExisting {
		replaced = existing
		if existing.ownerTier == relayproto.TierFree {
			if s.publicNodes > 0 {
				s.publicNodes--
			}
			s.decFreeIPNodeLocked(existing.clientIP)
		}
		if !s.sameOwner(existing.ownerSub, caller.Sub) {
			s.cfg.Logger.Printf("[AUDIT] node %s owner changed from %s to %s", headerNodeID[:12], existing.ownerSub, caller.Sub)
			oldOwnerBridges, oldOwnerWebTunnels, oldOwnerWebSessions = s.detachSessionsForNodeLocked(headerNodeID, existing.ownerSub)
		}
	}
	s.nodes[headerNodeID] = node
	if caller.Tier == relayproto.TierFree {
		s.publicNodes++
		s.freeIPNodes[clientIP]++
	}
	s.recordNodeSeenLocked(headerNodeID, now)
	if len(s.nodes) > s.peakNodes {
		s.peakNodes = len(s.nodes)
	}
	s.stateMu.Unlock()

	if flushNewVersion > 0 {
		_ = s.bindings.FlushSync(flushNewVersion)
	} else if scheduleFlush {
		s.bindings.ScheduleFlush()
	}
	for _, ab := range oldOwnerBridges {
		s.releaseBridge(ab)
	}
	for _, wt := range oldOwnerWebTunnels {
		s.releaseWebTunnel(wt)
	}
	for _, wsess := range oldOwnerWebSessions {
		wsess.closeAll()
	}
	if replaced != nil {
		closeControlAsync(replaced, relayproto.ControlMsg{}, relayproto.CloseReplaced, "replaced")
	}

	defer func() {
		connCancel()
		var dirty bool
		s.stateMu.Lock()
		if s.nodes[headerNodeID] == node {
			delete(s.nodes, headerNodeID)
			if node.ownerTier == relayproto.TierFree {
				if s.publicNodes > 0 {
					s.publicNodes--
				}
				s.decFreeIPNodeLocked(node.clientIP)
				dirty = s.bindings.TouchLastSeen(node.ownerSub, headerNodeID, s.nowFn())
			}
		}
		s.stateMu.Unlock()
		if dirty {
			s.bindings.ScheduleFlush()
		}
		_ = ws.CloseNow()
	}()

	// Single-writer goroutine for this PC control connection.
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		for {
			select {
			case <-connCtx.Done():
				return
			case payload := <-node.sendCh:
				wctx, wcancel := context.WithTimeout(connCtx, 5*time.Second)
				werr := ws.Write(wctx, websocket.MessageText, payload)
				wcancel()
				if werr != nil {
					connCancel()
					return
				}
			}
		}
	}()

	regOK, _ := json.Marshal(relayproto.ControlMsg{
		Type:         "registered",
		NodeID:       headerNodeID,
		HeartbeatSec: 25,
	})
	select {
	case node.sendCh <- regOK:
	default:
		return
	}

	// Control read loop: expect application-layer JSON ping every 25s (75s read timeout).
	// Also enforces live certificate expiry on long-running control connections.
	expired := false
	for {
		if node.certExp > 0 && s.nowFn().Unix() >= node.certExp {
			expired = true
			break
		}
		rctx, rcancel := context.WithTimeout(connCtx, 75*time.Second)
		mtyp, data, rerr := ws.Read(rctx)
		rcancel()
		if rerr != nil {
			break
		}
		if node.certExp > 0 && s.nowFn().Unix() >= node.certExp {
			expired = true
			break
		}
		if mtyp != websocket.MessageText {
			continue
		}
		var msg relayproto.ControlMsg
		if json.Unmarshal(data, &msg) != nil {
			continue
		}
		if msg.Type == "ping" {
			pong, _ := json.Marshal(relayproto.ControlMsg{Type: "pong", TS: msg.TS})
			select {
			case node.sendCh <- pong:
			default:
				connCancel()
				<-writerDone
				return
			}
		}
	}
	if expired {
		s.detachExpiredNode(node)
	}
	connCancel()
	<-writerDone
	if expired {
		// Safe to write directly to node.ws ONLY after single-writer goroutine has exited!
		sendCtrlAndClose(node.ws, relayproto.ControlMsg{
			Type:    "error",
			Code:    "token_expired",
			Message: "中转通行证已过期，请续期",
		}, relayproto.CloseTokenExpired, "token_expired")
	}
}

func (s *RelayServer) detachExpiredNode(node *pcControlNode) {
	s.stateMu.Lock()
	if s.nodes[node.nodeID] == node {
		delete(s.nodes, node.nodeID)
		if node.ownerTier == relayproto.TierFree {
			if s.publicNodes > 0 {
				s.publicNodes--
			}
			s.decFreeIPNodeLocked(node.clientIP)
		}
	}
	bridges, webTunnels, webSessions := s.detachSessionsForNodeLocked(node.nodeID, node.ownerSub)
	s.stateMu.Unlock()
	for _, ab := range bridges {
		s.releaseBridge(ab)
	}
	for _, wt := range webTunnels {
		s.releaseWebTunnel(wt)
	}
	for _, wsess := range webSessions {
		wsess.closeAll()
	}
}

func (s *RelayServer) decFreeIPNodeLocked(ip string) {
	if ip == "" {
		return
	}
	if n := s.freeIPNodes[ip]; n <= 1 {
		delete(s.freeIPNodes, ip)
	} else {
		s.freeIPNodes[ip] = n - 1
	}
}

func (s *RelayServer) decUserSessionLocked(sub string) {
	if sub == "" {
		return
	}
	if n := s.userSessions[sub]; n <= 1 {
		delete(s.userSessions, sub)
	} else {
		s.userSessions[sub] = n - 1
	}
}

func (s *RelayServer) handleMobileConnect(w http.ResponseWriter, r *http.Request, nodeID, clientIP, purpose string, caller authIdentity) {
	ws, err := acceptWS(w, r)
	if err != nil {
		return
	}
	ws.SetReadLimit(relayproto.MaxControlReadLimit)

	sessionID, err := relayproto.RandomHex(16)
	if err != nil {
		_ = ws.Close(websocket.StatusInternalError, "rand")
		return
	}

	now := s.nowFn()
	var scheduleFlush bool

	// Strict ownership check order to eliminate cross-account online presence Oracle!
	s.stateMu.Lock()
	if s.isCallerRevokedLocked(&caller) {
		s.stateMu.Unlock()
		sendCtrlAndClose(ws, relayproto.ControlMsg{Type: "error", Code: "revoked"}, websocket.StatusPolicyViolation, "revoked")
		return
	}
	if caller.Tier == relayproto.TierFree {
		// 1. Check user's own binding table FIRST (before touching global s.nodes!).
		if !s.bindings.HasNode(caller.Sub, nodeID, now) {
			s.stateMu.Unlock()
			sendCtrlAndClose(ws, relayproto.ControlMsg{Type: "error", Code: "not_bound"}, relayproto.CloseNotBound, "not_bound")
			return
		}
		// 2. Only if bound under caller.Sub, inspect online status & owner match.
		node := s.nodes[nodeID]
		if node == nil || !s.sameOwner(node.ownerSub, caller.Sub) {
			s.stateMu.Unlock()
			sendCtrlAndClose(ws, relayproto.ControlMsg{Type: "error", Code: "pc_offline"}, relayproto.ClosePCOffline, "pc_offline")
			return
		}
		// 3. Enforce Free-tier quotas (public pool, per-user, per-node, per-ip).
		if s.nodeActive[nodeID]+s.nodePending[nodeID] >= s.cfg.PublicMaxSessionsPerNode ||
			s.userSessions[caller.Sub] >= s.cfg.MaxSessionsPerUser ||
			s.publicActive+s.publicPending >= s.cfg.PublicMaxSessions ||
			s.nodePending[nodeID] >= s.cfg.MaxPendingPerNode ||
			s.ipPending[clientIP] >= s.cfg.MaxPendingPerIP ||
			s.totalActive+s.totalPending >= s.cfg.MaxSessions {
			s.stateMu.Unlock()
			sendCtrlAndClose(ws, relayproto.ControlMsg{Type: "error", Code: "busy"}, relayproto.CloseBusy, "busy")
			return
		}
		scheduleFlush = s.bindings.TouchLastSeen(caller.Sub, nodeID, now)
	} else {
		// VIP / anonymous path
		node := s.nodes[nodeID]
		if node == nil || (!s.cfg.AllowAnonymous && !s.sameOwner(node.ownerSub, caller.Sub)) {
			s.stateMu.Unlock()
			sendCtrlAndClose(ws, relayproto.ControlMsg{Type: "error", Code: "pc_offline"}, relayproto.ClosePCOffline, "pc_offline")
			return
		}
		if s.nodeActive[nodeID]+s.nodePending[nodeID] >= s.cfg.MaxSessionsPerNode ||
			s.nodePending[nodeID] >= s.cfg.MaxPendingPerNode ||
			s.ipPending[clientIP] >= s.cfg.MaxPendingPerIP ||
			s.totalActive+s.totalPending >= s.cfg.MaxSessions {
			s.stateMu.Unlock()
			sendCtrlAndClose(ws, relayproto.ControlMsg{Type: "error", Code: "busy"}, relayproto.CloseBusy, "busy")
			return
		}
	}

	node := s.nodes[nodeID]
	ps := &pendingSession{
		sessionID: sessionID,
		nodeID:    nodeID,
		clientIP:  clientIP,
		ownerSub:  caller.Sub,
		ownerTier: caller.Tier,
		mobileKid: caller.Kid,
		mobileJTI: caller.JTI,
		mobileIAT: caller.CertIAT,
		mobileExp: caller.CertEXP,
		mobileWS:  ws,
		readyCh:   make(chan pendingReady, 1),
	}
	s.nodePending[nodeID]++
	s.totalPending++
	s.ipPending[clientIP]++
	if caller.Tier == relayproto.TierFree {
		s.publicPending++
		s.userSessions[caller.Sub]++
	}
	s.pending[sessionID] = ps

	incBytes, _ := json.Marshal(relayproto.ControlMsg{
		Type:      "incoming",
		SessionID: sessionID,
		Purpose:   purpose,
	})
	enqueued := false
	select {
	case node.sendCh <- incBytes:
		enqueued = true
	default:
	}
	if !enqueued {
		delete(s.pending, sessionID)
		s.decNodePendingLocked(nodeID)
		s.totalPending--
		s.decIPPendingLocked(clientIP)
		if caller.Tier == relayproto.TierFree {
			if s.publicPending > 0 {
				s.publicPending--
			}
			s.decUserSessionLocked(caller.Sub)
		}
		s.stateMu.Unlock()
		sendCtrlAndClose(ws, relayproto.ControlMsg{Type: "error", Code: "busy"}, relayproto.CloseBusy, "busy")
		return
	}

	ps.timer = time.AfterFunc(s.cfg.PendingTimeout, func() {
		s.expirePending(ps)
	})
	s.stateMu.Unlock()

	if scheduleFlush {
		s.bindings.ScheduleFlush()
	}

	// Wait for PC to connect on /v1/data (NEVER start a cancellable Read on mobileWS here!).
	pr, ok := <-ps.readyCh
	if !ok || pr.pcWS == nil || pr.bridge == nil {
		sendCtrlAndClose(ws, relayproto.ControlMsg{Type: "error", Code: "pc_timeout"}, relayproto.ClosePCOffline, "pc_timeout")
		return
	}

	// Ownership transferred to bridge; active slot & activeBridge already registered atomically in handlePCData.
	s.bridgePair(pr.bridge)
}

func (s *RelayServer) decIPPendingLocked(ip string) {
	if n := s.ipPending[ip]; n <= 1 {
		delete(s.ipPending, ip)
	} else {
		s.ipPending[ip] = n - 1
	}
}

func (s *RelayServer) decNodePendingLocked(nodeID string) {
	if n := s.nodePending[nodeID]; n <= 1 {
		delete(s.nodePending, nodeID)
	} else {
		s.nodePending[nodeID] = n - 1
	}
}

func (s *RelayServer) decNodeActiveLocked(nodeID string) {
	if n := s.nodeActive[nodeID]; n <= 1 {
		delete(s.nodeActive, nodeID)
	} else {
		s.nodeActive[nodeID] = n - 1
	}
}

func (s *RelayServer) decUserWebTunnelLocked(sub string) {
	if sub == "" {
		return
	}
	if n := s.userWebTunnels[sub]; n <= 1 {
		delete(s.userWebTunnels, sub)
	} else {
		s.userWebTunnels[sub] = n - 1
	}
}

func (s *RelayServer) expirePendingLocked(ps *pendingSession) {
	if ps.claimed || ps.done {
		return
	}
	ps.done = true
	if ps.timer != nil {
		ps.timer.Stop()
	}
	delete(s.pending, ps.sessionID)
	s.decNodePendingLocked(ps.nodeID)
	if s.totalPending > 0 {
		s.totalPending--
	}
	if ps.ownerTier == relayproto.TierFree {
		if s.publicPending > 0 {
			s.publicPending--
		}
		s.decUserSessionLocked(ps.ownerSub)
	}
	if ps.isWeb {
		if s.webPending > 0 {
			s.webPending--
		}
		if ps.ownerTier == relayproto.TierFree {
			if s.publicWebPending > 0 {
				s.publicWebPending--
			}
			s.decUserWebTunnelLocked(ps.ownerSub)
		}
		if ps.webReadyCh != nil {
			close(ps.webReadyCh)
		}
		return
	}
	s.decIPPendingLocked(ps.clientIP)
	close(ps.readyCh)
}

func (s *RelayServer) expirePending(ps *pendingSession) {
	s.stateMu.Lock()
	s.expirePendingLocked(ps)
	s.stateMu.Unlock()
}

func minPositiveInt64(a, b int64) int64 {
	if a <= 0 {
		return b
	}
	if b <= 0 {
		return a
	}
	if a < b {
		return a
	}
	return b
}

func (s *RelayServer) handlePCData(w http.ResponseWriter, r *http.Request, headerNodeID, sessionID string, caller authIdentity) {
	ws, err := acceptWS(w, r)
	if err != nil {
		return
	}
	ws.SetReadLimit(relayproto.MaxControlReadLimit)

	now := s.nowFn()
	// Atomically verify ownership, live node & free binding, and transition pending -> activeBridge inside stateMu.
	s.stateMu.Lock()
	if s.isCallerRevokedLocked(&caller) {
		s.stateMu.Unlock()
		_ = ws.Close(websocket.StatusPolicyViolation, "revoked")
		return
	}
	ps := s.pending[sessionID]
	if ps == nil || ps.claimed || ps.done || ps.nodeID != headerNodeID {
		s.stateMu.Unlock()
		_ = ws.Close(websocket.StatusPolicyViolation, "invalid_session")
		return
	}
	if s.trust != nil && ps.mobileJTI != "" && (s.trust.IsKidRevoked(ps.mobileKid) || s.trust.IsRevoked(ps.ownerSub, ps.mobileJTI, ps.mobileIAT)) {
		s.expirePendingLocked(ps)
		s.stateMu.Unlock()
		_ = ws.Close(websocket.StatusPolicyViolation, "revoked")
		return
	}
	if !s.cfg.AllowAnonymous && !s.sameOwner(caller.Sub, ps.ownerSub) {
		s.stateMu.Unlock()
		_ = ws.Close(websocket.StatusPolicyViolation, "owner_mismatch")
		return
	}
	onlineNode := s.nodes[headerNodeID]
	if onlineNode == nil || (!s.cfg.AllowAnonymous && !s.sameOwner(onlineNode.ownerSub, ps.ownerSub)) {
		s.stateMu.Unlock()
		_ = ws.Close(websocket.StatusPolicyViolation, "node_offline")
		return
	}
	if ps.ownerTier == relayproto.TierFree && !s.bindings.HasNode(ps.ownerSub, headerNodeID, now) {
		s.stateMu.Unlock()
		_ = ws.Close(relayproto.CloseUnbound, "unbound")
		return
	}

	ps.claimed = true
	ps.done = true
	if ps.timer != nil {
		ps.timer.Stop()
	}
	delete(s.pending, sessionID)
	s.decNodePendingLocked(ps.nodeID)
	s.nodeActive[ps.nodeID]++
	if s.totalPending > 0 {
		s.totalPending--
	}
	s.totalActive++
	// Strictly track public pool by ps.ownerTier (prevents counter drift on mid-flight tier changes).
	if ps.ownerTier == relayproto.TierFree {
		if s.publicPending > 0 {
			s.publicPending--
		}
		s.publicActive++
	}
	s.totalSessions.Add(1)
	if s.totalActive > s.peakSessions {
		s.peakSessions = s.totalActive
	}
	if ps.isWeb {
		if s.webPending > 0 {
			s.webPending--
		}
		s.webActive++
		if ps.ownerTier == relayproto.TierFree {
			if s.publicWebPending > 0 {
				s.publicWebPending--
			}
			s.publicWebActive++
		}
		tunnelCtx, tunnelCancel := context.WithCancel(context.Background())
		wt := &activeWebTunnel{
			tunnelID:     sessionID,
			webSessionID: ps.webSessionID,
			nodeID:       headerNodeID,
			ownerSub:     ps.ownerSub,
			poolTier:     ps.ownerTier,
			pcKid:        caller.Kid,
			pcJTI:        caller.JTI,
			pcIAT:        caller.CertIAT,
			mobileKid:    ps.mobileKid,
			mobileJTI:    ps.mobileJTI,
			mobileIAT:    ps.mobileIAT,
			minCertExp:   minPositiveInt64(caller.CertEXP, ps.mobileExp),
			ctx:          tunnelCtx,
			cancel:       tunnelCancel,
			pcWS:         ws,
		}
		wt.lastStreamClosedAt.Store(now.UnixNano())
		wm := s.activeWebTunnels[headerNodeID]
		if wm == nil {
			wm = make(map[string]*activeWebTunnel)
			s.activeWebTunnels[headerNodeID] = wm
		}
		wm[sessionID] = wt
		s.stateMu.Unlock()

		ps.webReadyCh <- webPendingReady{pcWS: ws, tunnel: wt}
		return
	}

	s.decIPPendingLocked(ps.clientIP)

	sessionCtx, sessionCancel := context.WithCancel(context.Background())
	ab := &activeBridge{
		sessionID:  sessionID,
		nodeID:     headerNodeID,
		ownerSub:   ps.ownerSub,
		poolTier:   ps.ownerTier,
		pcKid:      caller.Kid,
		pcJTI:      caller.JTI,
		pcIAT:      caller.CertIAT,
		mobileKid:  ps.mobileKid,
		mobileJTI:  ps.mobileJTI,
		mobileIAT:  ps.mobileIAT,
		minCertExp: minPositiveInt64(caller.CertEXP, ps.mobileExp),
		ctx:        sessionCtx,
		cancel:     sessionCancel,
		mobileWS:   ps.mobileWS,
		pcWS:       ws,
	}
	bm := s.activeBridges[headerNodeID]
	if bm == nil {
		bm = make(map[string]*activeBridge)
		s.activeBridges[headerNodeID] = bm
	}
	bm[sessionID] = ab
	s.stateMu.Unlock()

	ps.readyCh <- pendingReady{pcWS: ws, bridge: ab}
}

func (ab *activeBridge) closeNow() {
	if ab == nil {
		return
	}
	if ab.cancel != nil {
		ab.cancel()
	}
	if ab.mobileWS != nil {
		_ = ab.mobileWS.CloseNow()
	}
	if ab.pcWS != nil {
		_ = ab.pcWS.CloseNow()
	}
}

func (s *RelayServer) releaseBridge(ab *activeBridge) {
	ab.cleanupOnce.Do(func() {
		s.stateMu.Lock()
		if bm := s.activeBridges[ab.nodeID]; bm != nil && bm[ab.sessionID] == ab {
			delete(bm, ab.sessionID)
			if len(bm) == 0 {
				delete(s.activeBridges, ab.nodeID)
			}
		}
		s.decNodeActiveLocked(ab.nodeID)
		if s.totalActive > 0 {
			s.totalActive--
		}
		if ab.poolTier == relayproto.TierFree {
			if s.publicActive > 0 {
				s.publicActive--
			}
			s.decUserSessionLocked(ab.ownerSub)
		}
		s.stateMu.Unlock()
		ab.closeNow()
	})
}

// detachSessionsForNodeLocked expires matching pending sessions, collects matching active bridges
// & active web tunnels, and removes matching web gateway sessions for the node.
// Caller MUST hold stateMu.
func (s *RelayServer) detachSessionsForNodeLocked(nodeID, expectedSub string) ([]*activeBridge, []*activeWebTunnel, []*WebGatewaySession) {
	for _, ps := range s.pending {
		if ps.nodeID == nodeID && (expectedSub == "" || s.sameOwner(ps.ownerSub, expectedSub)) {
			s.expirePendingLocked(ps)
		}
	}
	var toClose []*activeBridge
	if bm := s.activeBridges[nodeID]; bm != nil {
		for _, ab := range bm {
			if expectedSub == "" || s.sameOwner(ab.ownerSub, expectedSub) {
				toClose = append(toClose, ab)
			}
		}
	}
	var webTunnels []*activeWebTunnel
	if wm := s.activeWebTunnels[nodeID]; wm != nil {
		for _, wt := range wm {
			if expectedSub == "" || s.sameOwner(wt.ownerSub, expectedSub) {
				webTunnels = append(webTunnels, wt)
			}
		}
	}
	var webSessions []*WebGatewaySession
	for sid, wsess := range s.webSessions {
		if wsess.NodeID == nodeID && (expectedSub == "" || s.sameOwner(wsess.OwnerSub, expectedSub)) {
			delete(s.webSessions, sid)
			if s.webSessionsByID[wsess.WebSessionID] == wsess {
				delete(s.webSessionsByID, wsess.WebSessionID)
			}
			webSessions = append(webSessions, wsess)
		}
	}
	return toClose, webTunnels, webSessions
}

// kickNodeLocked detaches an online node + its pending, active bridges, web tunnels & web sessions if owner matches.
// Caller MUST hold stateMu.
func (s *RelayServer) kickNodeLocked(nodeID, expectedSub string) (*pcControlNode, []*activeBridge, []*activeWebTunnel, []*WebGatewaySession) {
	var kickedNode *pcControlNode
	if n := s.nodes[nodeID]; n != nil && (expectedSub == "" || s.sameOwner(n.ownerSub, expectedSub)) {
		kickedNode = n
		delete(s.nodes, nodeID)
		if n.ownerTier == relayproto.TierFree {
			if s.publicNodes > 0 {
				s.publicNodes--
			}
			s.decFreeIPNodeLocked(n.clientIP)
		}
	}
	bridges, webTunnels, webSessions := s.detachSessionsForNodeLocked(nodeID, expectedSub)
	return kickedNode, bridges, webTunnels, webSessions
}

func (s *RelayServer) isCallerRevokedLocked(caller *authIdentity) bool {
	if s.trust == nil || caller == nil {
		return false
	}
	if caller.Tier == relayproto.TierVIP && caller.JTI == "" {
		return false
	}
	return s.trust.IsKidRevoked(caller.Kid) || s.trust.IsRevoked(caller.Sub, caller.JTI, caller.CertIAT)
}

// kickRevoked disconnects all online control nodes, pending slots, active bridges,
// active web tunnels, and web gateway sessions matching any revoked kid, sub, jti
// (both pcJTI and mobileJTI), or certIAT <= sub_revoked_before.
func (s *RelayServer) kickRevoked() {
	var kickedNodes []*pcControlNode
	var kickedBridges []*activeBridge
	var kickedWebTunnels []*activeWebTunnel
	var kickedWebSessions []*WebGatewaySession

	s.stateMu.Lock()
	for id, n := range s.nodes {
		if n.ownerTier == relayproto.TierVIP && n.jti == "" {
			continue // Mode 1 static token is not revoked by Mode 2 revocations
		}
		if s.trust.IsKidRevoked(n.certKid) || s.trust.IsRevoked(n.ownerSub, n.jti, n.certIAT) {
			kickedNodes = append(kickedNodes, n)
			delete(s.nodes, id)
			if n.ownerTier == relayproto.TierFree {
				if s.publicNodes > 0 {
					s.publicNodes--
				}
				s.decFreeIPNodeLocked(n.clientIP)
			}
		}
	}
	for _, ps := range s.pending {
		if ps.mobileJTI == "" && ps.ownerTier == relayproto.TierVIP {
			continue
		}
		if s.trust.IsKidRevoked(ps.mobileKid) || s.trust.IsRevoked(ps.ownerSub, ps.mobileJTI, ps.mobileIAT) {
			s.expirePendingLocked(ps)
		}
	}
	for _, bm := range s.activeBridges {
		for _, ab := range bm {
			revPC := ab.pcJTI != "" && (s.trust.IsKidRevoked(ab.pcKid) || s.trust.IsRevoked(ab.ownerSub, ab.pcJTI, ab.pcIAT))
			revMob := ab.mobileJTI != "" && (s.trust.IsKidRevoked(ab.mobileKid) || s.trust.IsRevoked(ab.ownerSub, ab.mobileJTI, ab.mobileIAT))
			revSub := (ab.pcJTI != "" || ab.mobileJTI != "") && s.trust.IsRevoked(ab.ownerSub, "", 0)
			if revPC || revMob || revSub {
				kickedBridges = append(kickedBridges, ab)
			}
		}
	}
	for _, wm := range s.activeWebTunnels {
		for _, wt := range wm {
			revPC := wt.pcJTI != "" && (s.trust.IsKidRevoked(wt.pcKid) || s.trust.IsRevoked(wt.ownerSub, wt.pcJTI, wt.pcIAT))
			revMob := wt.mobileJTI != "" && (s.trust.IsKidRevoked(wt.mobileKid) || s.trust.IsRevoked(wt.ownerSub, wt.mobileJTI, wt.mobileIAT))
			revSub := (wt.pcJTI != "" || wt.mobileJTI != "") && s.trust.IsRevoked(wt.ownerSub, "", 0)
			if revPC || revMob || revSub {
				kickedWebTunnels = append(kickedWebTunnels, wt)
			}
		}
	}
	for sid, wsess := range s.webSessions {
		revPC := wsess.PCJTI != "" && (s.trust.IsKidRevoked(wsess.PCKid) || s.trust.IsRevoked(wsess.OwnerSub, wsess.PCJTI, wsess.PCIAT))
		revMob := wsess.MobileJTI != "" && (s.trust.IsKidRevoked(wsess.MobileKid) || s.trust.IsRevoked(wsess.OwnerSub, wsess.MobileJTI, wsess.MobileIAT))
		revSub := (wsess.PCJTI != "" || wsess.MobileJTI != "") && s.trust.IsRevoked(wsess.OwnerSub, "", 0)
		if revPC || revMob || revSub {
			delete(s.webSessions, sid)
			if s.webSessionsByID[wsess.WebSessionID] == wsess {
				delete(s.webSessionsByID, wsess.WebSessionID)
			}
			kickedWebSessions = append(kickedWebSessions, wsess)
		}
	}
	s.stateMu.Unlock()

	for _, n := range kickedNodes {
		closeControlAsync(n, relayproto.ControlMsg{Type: "error", Code: "revoked"}, websocket.StatusPolicyViolation, "revoked")
	}
	for _, ab := range kickedBridges {
		s.releaseBridge(ab)
	}
	for _, wt := range kickedWebTunnels {
		s.releaseWebTunnel(wt)
	}
	for _, wsess := range kickedWebSessions {
		wsess.closeAll()
	}
}

func closeControlAsync(n *pcControlNode, errMsg relayproto.ControlMsg, code websocket.StatusCode, reason string) {
	if n == nil {
		return
	}
	go func() {
		done := make(chan struct{})
		go func() {
			if errMsg.Type != "" {
				b, _ := json.Marshal(errMsg)
				wctx, wcancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
				_ = n.ws.Write(wctx, websocket.MessageText, b)
				wcancel()
			}
			_ = n.ws.Close(code, reason)
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(1 * time.Second):
			_ = n.ws.CloseNow()
		}
		n.cancel()
	}()
}

func (s *RelayServer) handleUnbind(w http.ResponseWriter, nodeID string, caller authIdentity) {
	now := s.nowFn()
	var wasBound bool
	var flushVersion uint64

	s.stateMu.Lock()
	if caller.Tier == relayproto.TierFree {
		wasBound, flushVersion = s.bindings.UnbindNode(caller.Sub, nodeID, now)
	}
	// Always kick matching online control node & active sessions (covers BOTH Free and VIP!).
	kickedNode, kickedBridges, kickedWebTunnels, kickedWebSessions := s.kickNodeLocked(nodeID, caller.Sub)
	s.stateMu.Unlock()

	if kickedNode != nil {
		closeControlAsync(kickedNode, relayproto.ControlMsg{
			Type:    "error",
			Code:    "unbound",
			Message: "该主机已被主动解绑",
		}, relayproto.CloseUnbound, "unbound")
	}
	for _, ab := range kickedBridges {
		s.releaseBridge(ab)
	}
	for _, wt := range kickedWebTunnels {
		s.releaseWebTunnel(wt)
	}
	for _, wsess := range kickedWebSessions {
		wsess.closeAll()
	}
	if wasBound {
		if err := s.bindings.FlushSync(flushVersion); err != nil {
			s.cfg.Logger.Printf("[ERROR] flush bindings after unbind failed: %v", err)
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":    false,
				"error": "persist_failed",
			})
			return
		}
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":              true,
		"was_bound":       wasBound,
		"kicked_sessions": len(kickedBridges) + len(kickedWebTunnels),
	})
}

type bindingItemResp struct {
	NodeID    string `json:"node_id"`
	HostLabel string `json:"host_label,omitempty"`
	Online    bool   `json:"online"`
	BoundAt   int64  `json:"bound_at"`
	LastSeen  int64  `json:"last_seen"`
}

func (s *RelayServer) handleListBindings(w http.ResponseWriter, caller authIdentity) {
	now := s.nowFn()
	var items []bindingItemResp

	s.stateMu.Lock()
	if caller.Tier == relayproto.TierFree {
		boundMap := s.bindings.ListNodes(caller.Sub, now)
		items = make([]bindingItemResp, 0, len(boundMap))
		for nid, nb := range boundMap {
			onlineNode := s.nodes[nid]
			isOnline := onlineNode != nil && s.sameOwner(onlineNode.ownerSub, caller.Sub)
			label := nb.HostLabel
			if isOnline && onlineNode.hostLabel != "" {
				label = onlineNode.hostLabel
			}
			items = append(items, bindingItemResp{
				NodeID:    nid,
				HostLabel: label,
				Online:    isOnline,
				BoundAt:   nb.BoundAt,
				LastSeen:  nb.LastSeen,
			})
		}
	} else {
		items = make([]bindingItemResp, 0)
		for nid, n := range s.nodes {
			if s.sameOwner(n.ownerSub, caller.Sub) {
				items = append(items, bindingItemResp{
					NodeID:    nid,
					HostLabel: n.hostLabel,
					Online:    true,
					BoundAt:   n.createdAt.Unix(),
					LastSeen:  now.Unix(),
				})
			}
		}
	}
	s.stateMu.Unlock()

	sort.Slice(items, func(i, j int) bool {
		if items[i].Online != items[j].Online {
			return items[i].Online
		}
		return items[i].LastSeen > items[j].LastSeen
	})

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":        true,
		"sub":       caller.Sub,
		"tier":      caller.Tier,
		"max_hosts": caller.MaxHosts,
		"bindings":  items,
	})
}

func sendCtrlAndClose(ws *websocket.Conn, msg relayproto.ControlMsg, code websocket.StatusCode, reason string) {
	b, _ := json.Marshal(msg)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	_ = ws.Write(ctx, websocket.MessageText, b)
	cancel()
	_ = ws.Close(code, reason)
}

const maxWebProxyRateEntries = 4096

func consumeProxyRateBucketLocked(m map[string]*proxyRateBucket, key string, rate, burst float64, now time.Time) bool {
	if key == "" || rate <= 0 || burst <= 0 {
		return true
	}
	b, ok := m[key]
	if !ok {
		if len(m) >= maxWebProxyRateEntries {
			// Evict stale entries first, then least-recently-seen entry (never fail-closed).
			var oldestKey string
			var oldestSeen time.Time
			for k, ent := range m {
				if now.Sub(ent.lastSeen) > 5*time.Minute {
					delete(m, k)
					continue
				}
				if oldestKey == "" || ent.lastSeen.Before(oldestSeen) {
					oldestKey = k
					oldestSeen = ent.lastSeen
				}
			}
			if len(m) >= maxWebProxyRateEntries && oldestKey != "" {
				delete(m, oldestKey)
			}
		}
		b = &proxyRateBucket{
			tokens:   burst,
			lastRef:  now,
			lastSeen: now,
		}
		m[key] = b
	}
	elapsed := now.Sub(b.lastRef).Seconds()
	if elapsed > 0 {
		b.tokens += elapsed * rate
		if b.tokens > burst {
			b.tokens = burst
		}
		b.lastRef = now
	}
	b.lastSeen = now
	if b.tokens < 1.0 {
		return false
	}
	b.tokens -= 1.0
	return true
}

// checkWebProxyRate enforces lightweight per-session and per-IP token-bucket QPS limits
// for WebGateway proxy traffic. Per-IP allowance is 2x per-session so NAT peers aren't penalized,
// and WebSocket handshakes use a dedicated bucket isolated from HTTP polling/static assets.
func (s *RelayServer) checkWebProxyRate(webSID, clientIP string, isWS bool, now time.Time) bool {
	s.webProxyRateMu.Lock()
	defer s.webProxyRateMu.Unlock()

	var m map[string]*proxyRateBucket
	var rate, burst float64
	if isWS {
		m = s.webProxyWSBuckets
		rate = s.cfg.WebProxyWSRatePerSec
		burst = s.cfg.WebProxyWSRateBurst
	} else {
		m = s.webProxyHTTPBuckets
		rate = s.cfg.WebProxyRatePerSec
		burst = s.cfg.WebProxyRateBurst
	}
	if webSID != "" {
		if !consumeProxyRateBucketLocked(m, "s:"+webSID, rate, burst, now) {
			return false
		}
	}
	if clientIP != "" {
		if !consumeProxyRateBucketLocked(m, "ip:"+clientIP, rate*2, burst*2, now) {
			return false
		}
	}
	return true
}

func (s *RelayServer) getOrCreateBandwidthBucket(ownerSub, poolTier, dir string) *bwTokenBucket {
	var rateBytes, burstBytes int64
	if poolTier == relayproto.TierFree {
		rateBytes = s.cfg.FreeBandwidthBytesPerSec
		burstBytes = s.cfg.FreeBandwidthBurstBytes
	} else {
		rateBytes = s.cfg.VIPBandwidthBytesPerSec
		burstBytes = s.cfg.VIPBandwidthBurstBytes
	}
	if rateBytes <= 0 {
		return nil
	}
	if burstBytes <= 0 {
		burstBytes = rateBytes * 2
	}
	if dir == "" {
		dir = bwDirDown
	}
	ownerKey := strings.TrimSpace(ownerSub)
	if ownerKey == "" {
		ownerKey = "anon:" + poolTier
	}
	key := poolTier + ":" + dir + ":" + ownerKey

	now := s.nowFn()
	s.bwMu.Lock()
	defer s.bwMu.Unlock()
	if b, ok := s.bwLimiters[key]; ok {
		return b
	}
	if len(s.bwLimiters) >= defaultSubLimiterMax {
		var oldestKey string
		var oldestSeen time.Time
		for k, ent := range s.bwLimiters {
			ent.mu.Lock()
			ls := ent.lastSeen
			ent.mu.Unlock()
			if now.Sub(ls) > 10*time.Minute {
				delete(s.bwLimiters, k)
				continue
			}
			if oldestKey == "" || ls.Before(oldestSeen) {
				oldestKey = k
				oldestSeen = ls
			}
		}
		if len(s.bwLimiters) >= defaultSubLimiterMax && oldestKey != "" {
			delete(s.bwLimiters, oldestKey)
		}
	}
	b := &bwTokenBucket{
		rate:     float64(rateBytes),
		burst:    float64(burstBytes),
		tokens:   float64(burstBytes),
		lastRef:  now,
		lastSeen: now,
	}
	s.bwLimiters[key] = b
	return b
}

func (s *RelayServer) waitBandwidth(ctx context.Context, ownerSub, poolTier, dir string, n int) error {
	b := s.getOrCreateBandwidthBucket(ownerSub, poolTier, dir)
	if b == nil {
		return nil
	}
	return b.wait(ctx, n, s.nowFn)
}

func (s *RelayServer) bridgePair(ab *activeBridge) {
	defer s.releaseBridge(ab)

	readyBytes, _ := json.Marshal(relayproto.ControlMsg{
		Type:      "ready",
		SessionID: ab.sessionID,
	})
	wctx, wcancel := context.WithTimeout(ab.ctx, 5*time.Second)
	errM := ab.mobileWS.Write(wctx, websocket.MessageText, readyBytes)
	errP := ab.pcWS.Write(wctx, websocket.MessageText, readyBytes)
	wcancel()
	if errM != nil || errP != nil {
		return
	}

	ab.mobileWS.SetReadLimit(relayproto.MaxDataReadLimit)
	ab.pcWS.SetReadLimit(relayproto.MaxDataReadLimit)

	mConn := relayproto.NewChunkedConn(websocket.NetConn(ab.ctx, ab.mobileWS, websocket.MessageBinary), relayproto.DataWriteChunkSize)
	pConn := relayproto.NewChunkedConn(websocket.NetConn(ab.ctx, ab.pcWS, websocket.MessageBinary), relayproto.DataWriteChunkSize)

	var lastActive atomic.Int64
	lastActive.Store(s.nowFn().UnixNano())

	// Activity-aware idle watchdog + live dual-cert expiry guard.
	wdDone := make(chan struct{})
	go func() {
		defer close(wdDone)
		interval := s.cfg.IdleTimeout / 6
		if interval > 15*time.Second {
			interval = 15 * time.Second
		}
		if interval < 50*time.Millisecond {
			interval = 50 * time.Millisecond
		}
		tk := time.NewTicker(interval)
		defer tk.Stop()
		for {
			select {
			case <-ab.ctx.Done():
				return
			case <-tk.C:
				now := s.nowFn()
				if ab.minCertExp > 0 && now.Unix() >= ab.minCertExp {
					ab.cancel()
					return
				}
				last := time.Unix(0, lastActive.Load())
				if now.Sub(last) > s.cfg.IdleTimeout {
					ab.cancel()
					return
				}
			}
		}
	}()

	copyDir := func(dst, src net.Conn, dir string) {
		bufPtr := s.bufPool.Get().(*[]byte)
		defer s.bufPool.Put(bufPtr)
		buf := *bufPtr
		for {
			n, rerr := src.Read(buf)
			if n > 0 {
				// Refresh lastActive BEFORE pacing so sustained throttled transfers never trip IdleTimeout.
				lastActive.Store(s.nowFn().UnixNano())
				if err := s.waitBandwidth(ab.ctx, ab.ownerSub, ab.poolTier, dir, n); err != nil {
					break
				}
				if _, werr := dst.Write(buf[:n]); werr != nil {
					break
				}
				s.totalBytes.Add(int64(n))
				lastActive.Store(s.nowFn().UnixNano())
			}
			if rerr != nil {
				break
			}
		}
		ab.cancel()
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		copyDir(pConn, mConn, bwDirUp)
	}()
	go func() {
		defer wg.Done()
		copyDir(mConn, pConn, bwDirDown)
	}()
	wg.Wait()
	ab.cancel()
	<-wdDone
}

// limitedListener enforces global TCP connection limits and per-IP limits (exempting trusted proxy CIDRs).
type limitedListener struct {
	net.Listener
	maxTotal     int
	maxPerIP     int
	trustedCIDRs []netip.Prefix

	mu    sync.Mutex
	total int
	perIP map[string]int
}

func newLimitedListener(inner net.Listener, maxTotal, maxPerIP int, trustedCIDRs []netip.Prefix) *limitedListener {
	if maxTotal <= 0 {
		maxTotal = 512
	}
	if maxPerIP <= 0 {
		maxPerIP = 32
	}
	return &limitedListener{
		Listener:     inner,
		maxTotal:     maxTotal,
		maxPerIP:     maxPerIP,
		trustedCIDRs: trustedCIDRs,
		perIP:        make(map[string]int),
	}
}

func (l *limitedListener) isTrusted(ip netip.Addr) bool {
	if !ip.IsValid() || len(l.trustedCIDRs) == 0 {
		return false
	}
	ip = ip.Unmap()
	for _, p := range l.trustedCIDRs {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

func (l *limitedListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		ipAddr := parseRemoteIP(c.RemoteAddr().String())
		exempt := l.isTrusted(ipAddr)
		ipKey := ipAddr.String()

		l.mu.Lock()
		if l.total >= l.maxTotal || (!exempt && l.perIP[ipKey] >= l.maxPerIP) {
			l.mu.Unlock()
			_ = c.Close()
			continue
		}
		l.total++
		if !exempt {
			l.perIP[ipKey]++
		}
		l.mu.Unlock()

		return &trackedConn{
			Conn:   c,
			parent: l,
			ipKey:  ipKey,
			exempt: exempt,
		}, nil
	}
}

type trackedConn struct {
	net.Conn
	parent *limitedListener
	ipKey  string
	exempt bool
	once   sync.Once
}

func (tc *trackedConn) Close() error {
	tc.once.Do(func() {
		l := tc.parent
		l.mu.Lock()
		if l.total > 0 {
			l.total--
		}
		if !tc.exempt {
			if n := l.perIP[tc.ipKey]; n <= 1 {
				delete(l.perIP, tc.ipKey)
			} else {
				l.perIP[tc.ipKey] = n - 1
			}
		}
		l.mu.Unlock()
	})
	return tc.Conn.Close()
}
