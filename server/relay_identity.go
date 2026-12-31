package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"wt-mirror/internal/relaydir"
	"wt-mirror/internal/relayproto"
)

// RelayConfig is persisted at <stateRootDir>/relay-config.json.
type RelayConfig struct {
	Enabled    bool   `json:"enabled"`
	RelayURL   string `json:"relay_url"`
	RelayToken string `json:"relay_token,omitempty"`
	AuthURL    string `json:"auth_url,omitempty"`
}

func (c RelayConfig) EffectiveRelayURL() string {
	if u := strings.TrimSpace(c.RelayURL); u != "" {
		return u
	}
	return relaydir.DefaultOfficialRelayURL
}

func (c RelayConfig) EffectiveAuthURL() string {
	if u := strings.TrimSpace(c.AuthURL); u != "" {
		return strings.TrimRight(u, "/")
	}
	if env := strings.TrimRight(strings.TrimSpace(os.Getenv("IFLYTERM_AUTH_URL")), "/"); env != "" {
		return env
	}
	return relaydir.DefaultAuthBaseURL
}

func passportSubFromToken(tok string) string {
	tok = strings.TrimSpace(tok)
	if !relayproto.IsPassportToken(tok) {
		return ""
	}
	fp, err := relayproto.ParseFullPassport(tok)
	if err != nil {
		return ""
	}
	return fp.Payload.Sub
}

// AuthorizedDevice represents a paired mobile device keyed uniquely by DeviceFP.
type AuthorizedDevice struct {
	DeviceID    string    `json:"device_id"`
	DeviceFP    string    `json:"device_fp"`
	DeviceName  string    `json:"device_name"`
	DeviceModel string    `json:"device_model,omitempty"`
	AppVersion  string    `json:"app_version,omitempty"`
	PairedAt    time.Time `json:"paired_at"`
	LastSeen    time.Time `json:"last_seen,omitempty"`
	Revoked     bool      `json:"revoked"`
	RevokedAt   time.Time `json:"revoked_at,omitempty"`
}

type authorizedDevicesFile struct {
	Version int                 `json:"version"`
	Devices []*AuthorizedDevice `json:"devices"`
}

var storeProcMu sync.Mutex

func relayIdentityKeyPath() string {
	return filepath.Join(stateRootDir(), "relay-identity.key")
}

func relayIdentityCertPath() string {
	return filepath.Join(stateRootDir(), "relay-identity.crt")
}

func relayConfigPath() string {
	return filepath.Join(stateRootDir(), "relay-config.json")
}

func authorizedDevicesPath() string {
	return filepath.Join(stateRootDir(), "authorized_devices.json")
}

func relayStoreLockPath() string {
	return filepath.Join(stateRootDir(), "relay-store.lock")
}

func relayAdminInfoPath() string {
	return filepath.Join(stateRootDir(), "admin.json")
}

func webSessionsPath() string {
	return filepath.Join(stateRootDir(), "web_sessions.json")
}

func loadOrCreatePCIdentity() (*relayproto.Identity, error) {
	var id *relayproto.Identity
	err := withRelayStoreLock(func() error {
		var lerr error
		id, lerr = relayproto.LoadOrCreateIdentity(relayIdentityKeyPath(), relayIdentityCertPath(), "tailterm-pc")
		return lerr
	})
	return id, err
}

func loadRelayConfig() (RelayConfig, error) {
	var cfg RelayConfig
	err := withRelayStoreLock(func() error {
		raw, rerr := os.ReadFile(relayConfigPath())
		if rerr != nil {
			if os.IsNotExist(rerr) {
				return nil
			}
			return rerr
		}
		return json.Unmarshal(raw, &cfg)
	})
	return cfg, err
}

func saveRelayConfig(cfg RelayConfig) error {
	cfg.RelayURL = strings.TrimSpace(cfg.RelayURL)
	cfg.RelayToken = strings.TrimSpace(cfg.RelayToken)
	cfg.AuthURL = strings.TrimRight(strings.TrimSpace(cfg.AuthURL), "/")
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return withRelayStoreLock(func() error {
		return atomicWriteFile(relayConfigPath(), append(raw, '\n'))
	})
}

// casUpdateRelayToken atomically updates RelayToken on disk under a single OS lock
// ONLY if the persisted token still matches oldTok (prevents background auto-renew
// from overwriting a concurrently switched account or token).
func casUpdateRelayToken(oldTok, newTok string) (bool, error) {
	oldTok = strings.TrimSpace(oldTok)
	newTok = strings.TrimSpace(newTok)
	updated := false
	err := withRelayStoreLock(func() error {
		raw, rerr := os.ReadFile(relayConfigPath())
		if rerr != nil {
			if os.IsNotExist(rerr) {
				return nil
			}
			return rerr
		}
		var cfg RelayConfig
		if uerr := json.Unmarshal(raw, &cfg); uerr != nil {
			return uerr
		}
		if strings.TrimSpace(cfg.RelayToken) != oldTok {
			return nil
		}
		cfg.RelayToken = newTok
		out, merr := json.MarshalIndent(cfg, "", "  ")
		if merr != nil {
			return merr
		}
		if werr := atomicWriteFile(relayConfigPath(), append(out, '\n')); werr != nil {
			return werr
		}
		updated = true
		return nil
	})
	return updated, err
}

func loadAuthorizedDevicesMapLocked() (map[string]*AuthorizedDevice, error) {
	out := make(map[string]*AuthorizedDevice)
	raw, err := os.ReadFile(authorizedDevicesPath())
	if err != nil {
		if os.IsNotExist(err) {
			return out, nil
		}
		return nil, err
	}
	var f authorizedDevicesFile
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, err
	}
	for _, d := range f.Devices {
		if d == nil || !relayproto.IsLowerHex(d.DeviceFP, 64) {
			continue
		}
		cp := *d
		out[cp.DeviceFP] = &cp
	}
	return out, nil
}

func saveAuthorizedDevicesMapLocked(m map[string]*AuthorizedDevice) error {
	list := make([]*AuthorizedDevice, 0, len(m))
	for _, d := range m {
		cp := *d
		list = append(list, &cp)
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].PairedAt.Before(list[j].PairedAt)
	})
	raw, err := json.MarshalIndent(authorizedDevicesFile{
		Version: 1,
		Devices: list,
	}, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(authorizedDevicesPath(), append(raw, '\n'))
}

func loadAuthorizedDevices() ([]*AuthorizedDevice, error) {
	var list []*AuthorizedDevice
	err := withRelayStoreLock(func() error {
		m, lerr := loadAuthorizedDevicesMapLocked()
		if lerr != nil {
			return lerr
		}
		for _, d := range m {
			cp := *d
			list = append(list, &cp)
		}
		sort.Slice(list, func(i, j int) bool {
			return list[i].PairedAt.Before(list[j].PairedAt)
		})
		return nil
	})
	return list, err
}

// revokeDeviceOffline is only used by CLI when wt-mirror web daemon is NOT running.
func revokeDeviceOffline(idOrFP string) (*AuthorizedDevice, error) {
	q := strings.ToLower(strings.TrimSpace(idOrFP))
	if q == "" {
		return nil, errors.New("empty device id")
	}
	var target *AuthorizedDevice
	err := withRelayStoreLock(func() error {
		m, lerr := loadAuthorizedDevicesMapLocked()
		if lerr != nil {
			return lerr
		}
		for _, d := range m {
			if strings.EqualFold(d.DeviceID, q) || d.DeviceFP == q || (len(q) >= 8 && strings.HasPrefix(d.DeviceFP, q)) {
				d.Revoked = true
				d.RevokedAt = time.Now().UTC()
				cp := *d
				target = &cp
				break
			}
		}
		if target == nil {
			return fmt.Errorf("device not found: %s", idOrFP)
		}
		if err := saveAuthorizedDevicesMapLocked(m); err != nil {
			return err
		}
		// Cascade-revoke any web sessions issued by this revoked mobile device.
		return revokeWebSessionsByDeviceOfflineLocked(target.DeviceFP, time.Now().UTC())
	})
	return target, err
}
