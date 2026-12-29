module wt-mirror

go 1.24.0

require (
	github.com/coder/websocket v1.8.12
	github.com/creack/pty v1.1.24
	github.com/hashicorp/yamux v0.1.2
	github.com/kegechen/iflyterm/p2p v0.0.0
	github.com/quic-go/quic-go v0.59.1
	golang.org/x/sys v0.35.0
	golang.org/x/term v0.34.0
)

require (
	golang.org/x/crypto v0.41.0 // indirect
	golang.org/x/net v0.43.0 // indirect
)

replace github.com/kegechen/iflyterm/p2p => ../p2p
