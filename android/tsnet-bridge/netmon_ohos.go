//go:build ohos && !android

package main

// netmon.UpdateLastKnownDefaultRouteInterface is only defined on GOOS=android.
// On GOOS=linux (-tags ohos), tsnet reads interfaces from RegisterInterfaceGetter.
func updateDefaultRouteInterface(_ string) {}
