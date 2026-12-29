//go:build !windows

package p2p

import (
	"net/netip"
	"runtime"
)

func detectPlatformBypass() (bool, []netip.Addr) {
	// Android 11+ restricts netlinkrib under SELinux; keep bypass a safe no-op on Android.
	if runtime.GOOS == "android" {
		return false, nil
	}
	snaps := collectSystemInterfaceSnapshots()
	if len(snaps) == 0 {
		return false, nil
	}
	return FilterPhysicalIPv4Snapshots(snaps, probeDefaultOutboundIPv4())
}
