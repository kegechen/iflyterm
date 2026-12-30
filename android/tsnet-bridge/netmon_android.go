//go:build android

package main

import "tailscale.com/net/netmon"

func updateDefaultRouteInterface(name string) {
	netmon.UpdateLastKnownDefaultRouteInterface(name)
}

func updateSystemDNS(_ []string) {}
