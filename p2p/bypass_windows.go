//go:build windows

package p2p

import "net/netip"

func detectPlatformBypass() (bool, []netip.Addr) {
	snaps := collectSystemInterfaceSnapshots()
	if len(snaps) == 0 {
		return false, nil
	}
	return FilterPhysicalIPv4Snapshots(snaps, probeDefaultOutboundIPv4())
}
