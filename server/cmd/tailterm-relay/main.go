package main

import (
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"wt-mirror/internal/relaydir"
)

type certReloader struct {
	certPath string
	keyPath  string
	current  atomic.Pointer[tls.Certificate]
	logger   *log.Logger
}

func newCertReloader(certPath, keyPath string, logger *log.Logger) (*certReloader, error) {
	cr := &certReloader{certPath: certPath, keyPath: keyPath, logger: logger}
	if err := cr.reload(); err != nil {
		return nil, err
	}
	return cr, nil
}

func (cr *certReloader) reload() error {
	c, err := tls.LoadX509KeyPair(cr.certPath, cr.keyPath)
	if err != nil {
		return err
	}
	cr.current.Store(&c)
	return nil
}

func (cr *certReloader) reloadWithRetry() {
	if err := cr.reload(); err != nil {
		cr.logger.Printf("[WARN] reload TLS cert failed (keeping previous cert): %v; retrying in 2s", err)
		time.Sleep(2 * time.Second)
		if err2 := cr.reload(); err2 != nil {
			cr.logger.Printf("[ERROR] reload TLS cert retry failed (keeping previous cert): %v", err2)
			return
		}
	}
	cr.logger.Printf("[INFO] TLS certificate reloaded successfully")
}

func (cr *certReloader) getCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	return cr.current.Load(), nil
}

func loadTokensFromFile(path string) ([]string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if len(line) < 16 {
			continue
		}
		out = append(out, line)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("token file %s contains no valid token (>=16 chars)", path)
	}
	return out, nil
}

func parseCIDRs(raw string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, item := range strings.Split(raw, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if !strings.Contains(item, "/") {
			addr, err := netip.ParseAddr(item)
			if err != nil {
				return nil, fmt.Errorf("invalid trusted proxy ip %q: %w", item, err)
			}
			bits := 32
			if addr.Is6() {
				bits = 128
			}
			out = append(out, netip.PrefixFrom(addr.Unmap(), bits))
			continue
		}
		pfx, err := netip.ParsePrefix(item)
		if err != nil {
			return nil, fmt.Errorf("invalid trusted proxy cidr %q: %w", item, err)
		}
		out = append(out, pfx)
	}
	return out, nil
}

func isLoopbackListenAddr(listenAddr string) bool {
	host, _, err := net.SplitHostPort(listenAddr)
	if err != nil {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.IsLoopback()
}

func main() {
	var (
		listenAddr               = flag.String("listen", ":443", "Listen address (e.g. :443 or 127.0.0.1:18445)")
		publicHost               = flag.String("public-host", "", "Canonical public hostname[:port] (required for non-loopback listen)")
		tlsCert                  = flag.String("tls-cert", "", "Path to TLS certificate PEM (empty for plain HTTP behind reverse proxy)")
		tlsKey                   = flag.String("tls-key", "", "Path to TLS private key PEM")
		tokenFile                = flag.String("token-file", "", "Path to newline-separated legacy VIP relay access tokens (>=16 chars)")
		staticVIPOwnerSub        = flag.String("static-vip-owner-sub", "", "Optional subject (e.g. gh:12345) mapped to legacy --token-file VIP tokens")
		issuerPubKeyFile         = flag.String("issuer-pubkey-file", "", "Path to kid:base64url Ed25519 issuer public keys for ift1 passports")
		revocationPubKeyFile     = flag.String("revocation-pubkey-file", "", "Path to kid:base64url Ed25519 revocation signing public keys")
		revokedFile              = flag.String("revoked-file", "", "Optional offline emergency revocations file (jti:/sub:/before: lines)")
		directoryURL             = flag.String("directory-url", "", "Optional signed directory & trust bundle URL (e.g. https://auth.ifly.qzz.io/v1/directory.json)")
		revocationsURL           = flag.String("revocations-url", "", "Optional signed revocations URL (e.g. https://auth.ifly.qzz.io/v1/revocations.json)")
		stateDir                 = flag.String("state-dir", "", "Persistent state directory for bindings.json and signed caches (e.g. /var/lib/iflyterm-relay)")
		allowAnonymous           = flag.Bool("allow-anonymous", false, "Allow connections without edge auth (open public relay mode)")
		trustedProxyCIDRs        = flag.String("trusted-proxy-cidrs", "", "Comma-separated trusted reverse proxy CIDRs (e.g. 127.0.0.1/32)")
		clientIPHeader           = flag.String("client-ip-header", "", "Explicit client IP header when behind trusted proxy (e.g. CF-Connecting-IP)")
		maxTCPConns              = flag.Int("max-tcp-conns", 512, "Max global concurrent TCP connections")
		maxTCPPerIP              = flag.Int("max-tcp-per-ip", 32, "Max concurrent TCP connections per untrusted source IP")
		maxNodes                 = flag.Int("max-nodes", 64, "Max concurrent online PC nodes (VIP + Free)")
		publicMaxNodes           = flag.Int("public-max-nodes", 48, "Max concurrent online PC nodes for Free tier (rest reserved for VIP)")
		maxNodesPerIP            = flag.Int("max-nodes-per-ip", 12, "Max concurrent online Free PC nodes per source IP (VIP exempt)")
		maxSessions              = flag.Int("max-sessions", 128, "Max global concurrent data sessions (active + pending)")
		publicMaxSessions        = flag.Int("public-max-sessions", 96, "Max concurrent data sessions for Free tier (rest reserved for VIP)")
		maxSessionsPerNode       = flag.Int("max-sessions-per-node", 8, "Max concurrent data sessions per VIP PC node")
		publicMaxSessionsPerNode = flag.Int("public-max-sessions-per-node", 4, "Max concurrent data sessions per Free PC node")
		maxSessionsPerUser       = flag.Int("max-sessions-per-user", 6, "Max concurrent data sessions per Free user subject")
		maxPendingPerNode        = flag.Int("max-pending-per-node", 4, "Max pending sessions per PC node")
		maxPendingPerIP          = flag.Int("max-pending-per-ip", 2, "Max pending sessions per client IP")
		pendingTimeout           = flag.Duration("pending-timeout", 6*time.Second, "Pending session wait timeout")
		idleTimeout              = flag.Duration("idle-timeout", 90*time.Second, "Data bridge idle timeout")
		bindingTTL               = flag.Duration("binding-ttl", 720*time.Hour, "Inactive free host binding expiry TTL")
		adminListen              = flag.String("admin-listen", "", "Optional private admin dashboard listen address (loopback / LAN / Tailscale IP only)")
		webListen                = flag.String("web-listen", "", "Optional Web gateway listen address (e.g. 127.0.0.1:18447 behind Caddy)")
		webPublicHost            = flag.String("web-public-host", "", "Canonical public hostname[:port] for the Web gateway (e.g. app.ifly.qzz.io)")
		maxWebTCPConns           = flag.Int("max-web-tcp-conns", 128, "Max global concurrent TCP connections on --web-listen")
		maxWebSessions           = flag.Int("max-web-sessions", 16, "Max global concurrent Web gateway sessions")
		publicMaxWebSessions     = flag.Int("public-max-web-sessions", 10, "Max concurrent Web gateway sessions for Free tier")
	)
	flag.Parse()

	logger := log.New(os.Stdout, "[iflyterm-relay] ", log.LstdFlags)

	if strings.TrimSpace(*publicHost) == "" && (!isLoopbackListenAddr(*listenAddr) || strings.TrimSpace(*trustedProxyCIDRs) != "") {
		logger.Fatalf("FATAL: --public-host is required when listening on non-loopback address %q or behind trusted proxies", *listenAddr)
	}
	if strings.TrimSpace(*webListen) != "" && strings.TrimSpace(*webPublicHost) == "" {
		logger.Fatalf("FATAL: --web-public-host is required when --web-listen is enabled")
	}

	var tokens []string
	var issuerPubs map[string]ed25519.PublicKey
	var revPubs map[string]ed25519.PublicKey
	var localRev LocalRevocations
	var err error

	if strings.TrimSpace(*tokenFile) != "" {
		tokens, err = loadTokensFromFile(*tokenFile)
		if err != nil {
			logger.Fatalf("FATAL: %v", err)
		}
		logger.Printf("loaded %d active legacy VIP relay access token(s)", len(tokens))
	}
	if strings.TrimSpace(*issuerPubKeyFile) != "" {
		issuerPubs, err = loadPubKeyFile(*issuerPubKeyFile)
		if err != nil {
			logger.Fatalf("FATAL: %v", err)
		}
		logger.Printf("loaded %d issuer public key(s) from %s", len(issuerPubs), *issuerPubKeyFile)
	}
	if strings.TrimSpace(*revocationPubKeyFile) != "" {
		revPubs, err = loadPubKeyFile(*revocationPubKeyFile)
		if err != nil {
			logger.Fatalf("FATAL: %v", err)
		}
		logger.Printf("loaded %d revocation public key(s) from %s", len(revPubs), *revocationPubKeyFile)
	}
	if strings.TrimSpace(*revokedFile) != "" {
		localRev, err = loadLocalRevokedFile(*revokedFile)
		if err != nil {
			logger.Fatalf("FATAL: %v", err)
		}
	}

	if !*allowAnonymous {
		if len(tokens) == 0 && len(issuerPubs) == 0 && strings.TrimSpace(*directoryURL) == "" {
			logger.Fatalf("FATAL: at least one of --token-file, --issuer-pubkey-file, or --directory-url is required unless --allow-anonymous is set")
		}
	} else {
		logger.Printf("WARNING: running in --allow-anonymous mode (no edge auth)")
	}

	cidrs, err := parseCIDRs(*trustedProxyCIDRs)
	if err != nil {
		logger.Fatalf("FATAL: %v", err)
	}

	srv := NewRelayServer(ServerConfig{
		PublicHost:               strings.TrimSpace(*publicHost),
		WebPublicHost:            strings.TrimSpace(*webPublicHost),
		AllowAnonymous:           *allowAnonymous,
		Tokens:                   tokens,
		StaticVIPOwnerSub:        strings.TrimSpace(*staticVIPOwnerSub),
		StateDir:                 strings.TrimSpace(*stateDir),
		DirectoryURL:             strings.TrimSpace(*directoryURL),
		RevocationsURL:           strings.TrimSpace(*revocationsURL),
		Roots:                    relaydir.BuiltinRoots(),
		IssuerPubKeys:            issuerPubs,
		RevocationPubKeys:        revPubs,
		LocalRevocations:         localRev,
		TrustedProxyCIDRs:        cidrs,
		ClientIPHeader:           strings.TrimSpace(*clientIPHeader),
		MaxNodes:                 *maxNodes,
		PublicMaxNodes:           *publicMaxNodes,
		MaxNodesPerIP:            *maxNodesPerIP,
		MaxSessions:              *maxSessions,
		PublicMaxSessions:        *publicMaxSessions,
		MaxSessionsPerNode:       *maxSessionsPerNode,
		PublicMaxSessionsPerNode: *publicMaxSessionsPerNode,
		MaxSessionsPerUser:       *maxSessionsPerUser,
		MaxPendingPerNode:        *maxPendingPerNode,
		MaxPendingPerIP:          *maxPendingPerIP,
		MaxWebSessions:           *maxWebSessions,
		PublicMaxWebSessions:     *publicMaxWebSessions,
		PendingTimeout:           *pendingTimeout,
		IdleTimeout:              *idleTimeout,
		BindingTTL:               *bindingTTL,
		Logger:                   logger,
	})
	srv.StartBackground()

	var reloader *certReloader
	useTLS := strings.TrimSpace(*tlsCert) != "" || strings.TrimSpace(*tlsKey) != ""
	if useTLS {
		if *tlsCert == "" || *tlsKey == "" {
			logger.Fatalf("FATAL: both --tls-cert and --tls-key must be specified")
		}
		reloader, err = newCertReloader(*tlsCert, *tlsKey, logger)
		if err != nil {
			logger.Fatalf("FATAL: load TLS keypair: %v", err)
		}
	}

	rawLn, err := net.Listen("tcp", *listenAddr)
	if err != nil {
		logger.Fatalf("FATAL: listen %s: %v", *listenAddr, err)
	}
	limLn := newLimitedListener(rawLn, *maxTCPConns, *maxTCPPerIP, cidrs)

	var serveLn net.Listener = limLn
	if useTLS {
		tlsCfg := &tls.Config{
			MinVersion:     tls.VersionTLS12,
			GetCertificate: reloader.getCertificate,
		}
		serveLn = tls.NewListener(limLn, tlsCfg)
	}

	httpSrv := &http.Server{
		Handler:           srv,
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       30 * time.Second,
		MaxHeaderBytes:    8 * 1024,
	}

	var adminSrv *http.Server
	var sampler *trendSampler
	if addr := strings.TrimSpace(*adminListen); addr != "" {
		if !isAllowedAdminListenAddr(addr) {
			logger.Fatalf("FATAL: --admin-listen %q must be a loopback, RFC1918 LAN, or Tailscale (100.64.0.0/10) address", addr)
		}
		adminLn, aerr := net.Listen("tcp", addr)
		if aerr != nil {
			logger.Fatalf("FATAL: listen admin dashboard %s: %v", addr, aerr)
		}
		sampler = newTrendSampler(srv, 5*time.Minute, 288)
		adminSrv = &http.Server{
			Handler:           newAdminHandler(srv, sampler),
			ReadHeaderTimeout: 5 * time.Second,
			IdleTimeout:       30 * time.Second,
			MaxHeaderBytes:    8 * 1024,
		}
		go func() {
			logger.Printf("admin dashboard listening on http://%s (private only)", adminLn.Addr().String())
			if err := adminSrv.Serve(adminLn); err != nil && err != http.ErrServerClosed {
				logger.Printf("[WARN] admin dashboard stopped: %v", err)
			}
		}()
	}

	var webSrv *http.Server
	if addr := strings.TrimSpace(*webListen); addr != "" {
		webRawLn, werr := net.Listen("tcp", addr)
		if werr != nil {
			logger.Fatalf("FATAL: listen web gateway %s: %v", addr, werr)
		}
		webLimLn := newLimitedListener(webRawLn, *maxWebTCPConns, *maxTCPPerIP, cidrs)
		webSrv = &http.Server{
			Handler:           srv.WebGateway(),
			ReadHeaderTimeout: 5 * time.Second,
			IdleTimeout:       60 * time.Second,
			MaxHeaderBytes:    16 * 1024,
		}
		go func() {
			logger.Printf("web gateway listening on http://%s (public_host=%q, max_tcp=%d, max_web_sessions=%d/%d)",
				webRawLn.Addr().String(), strings.TrimSpace(*webPublicHost), *maxWebTCPConns, *publicMaxWebSessions, *maxWebSessions)
			if err := webSrv.Serve(webLimLn); err != nil && err != http.ErrServerClosed {
				logger.Printf("[WARN] web gateway stopped: %v", err)
			}
		}()
	}

	// Handle SIGHUP hot-reload (TLS + tokens + issuer/revocation keys + local revocations) and graceful shutdown.
	sigCh := make(chan os.Signal, 4)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	registerReloadSignal(sigCh)
	shutdownDone := make(chan struct{})
	var shutdownOnce sync.Once

	go func() {
		for sig := range sigCh {
			if isReloadSignal(sig) {
				if reloader != nil {
					go reloader.reloadWithRetry()
				}
				if !*allowAnonymous && strings.TrimSpace(*tokenFile) != "" {
					if newToks, err := loadTokensFromFile(*tokenFile); err != nil {
						logger.Printf("[WARN] reload token-file failed (keeping previous tokens): %v", err)
					} else if err := srv.SetTokens(newToks); err != nil {
						logger.Printf("[WARN] apply reloaded tokens failed (keeping previous tokens): %v", err)
					} else {
						logger.Printf("[INFO] reloaded %d legacy VIP token(s)", len(newToks))
					}
				}
				var newIss map[string]ed25519.PublicKey
				var newRevPub map[string]ed25519.PublicKey
				var newLocalRev *LocalRevocations
				reloadTrust := false
				if strings.TrimSpace(*issuerPubKeyFile) != "" {
					if m, err := loadPubKeyFile(*issuerPubKeyFile); err != nil {
						logger.Printf("[WARN] reload issuer-pubkey-file failed: %v", err)
					} else {
						newIss = m
						reloadTrust = true
					}
				}
				if strings.TrimSpace(*revocationPubKeyFile) != "" {
					if m, err := loadPubKeyFile(*revocationPubKeyFile); err != nil {
						logger.Printf("[WARN] reload revocation-pubkey-file failed: %v", err)
					} else {
						newRevPub = m
						reloadTrust = true
					}
				}
				if strings.TrimSpace(*revokedFile) != "" {
					if lr, err := loadLocalRevokedFile(*revokedFile); err != nil {
						logger.Printf("[WARN] reload revoked-file failed (preserving previous local revocations): %v", err)
					} else {
						lrCopy := lr
						newLocalRev = &lrCopy
						reloadTrust = true
					}
				}
				if reloadTrust {
					srv.Trust().SetFileKeys(newIss, newRevPub, newLocalRev)
					logger.Printf("[INFO] reloaded trust keys & local revocations")
				}
				continue
			}
			logger.Printf("received signal %v, shutting down...", sig)
			var wg sync.WaitGroup
			wg.Add(1)
			go func() {
				defer wg.Done()
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_ = httpSrv.Shutdown(ctx)
			}()
			if adminSrv != nil {
				wg.Add(1)
				go func() {
					defer wg.Done()
					ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
					defer cancel()
					_ = adminSrv.Shutdown(ctx)
				}()
			}
			if webSrv != nil {
				wg.Add(1)
				go func() {
					defer wg.Done()
					ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					defer cancel()
					_ = webSrv.Shutdown(ctx)
				}()
			}
			wg.Wait()
			if sampler != nil {
				sampler.Close()
			}
			srv.FlushState()
			shutdownOnce.Do(func() { close(shutdownDone) })
			return
		}
	}()

	logger.Printf("listening on %s (tls=%v, public_host=%q, max_nodes=%d/%d, max_sessions=%d/%d)",
		*listenAddr, useTLS, *publicHost, *publicMaxNodes, *maxNodes, *publicMaxSessions, *maxSessions)
	if err := httpSrv.Serve(serveLn); err != nil && err != http.ErrServerClosed {
		if sampler != nil {
			sampler.Close()
		}
		srv.FlushState()
		logger.Fatalf("serve error: %v", err)
	}
	<-shutdownDone
}
