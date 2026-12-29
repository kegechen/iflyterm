package p2p

import (
	"errors"
	"net"
	"net/netip"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

const (
	demuxSTUNQueueSize  = 64
	demuxPunchQueueSize = 64
	demuxQUICQueueSize  = 512
	demuxMaxDatagram    = 65536
)

// Packet is a single received UDP datagram routed by DemuxPacketConn.
type Packet struct {
	Data []byte
	Addr *net.UDPAddr
}

// DemuxStats exposes lock-free counters for observability and testing.
type DemuxStats struct {
	STUNPackets         uint64
	PunchPackets        uint64
	QUICPackets         uint64
	DroppedUnauthorized uint64
	DroppedUnknown      uint64
	DroppedFull         uint64
}

// DemuxPacketConn wraps a single net.PacketConn and multiplexes STUN, authenticated
// Punch, and QUIC packets on the same UDP port.
//
// Security property: QUIC packets are forwarded to ReadFrom (consumed by quic.Transport)
// ONLY when their source (IP, Port) has been explicitly registered via AllowPeer.
// Unauthorized packets are silently discarded in O(1) with zero reply and zero heap allocation.
type DemuxPacketConn struct {
	raw net.PacketConn

	stunCh  chan Packet
	punchCh chan Packet
	quicCh  chan Packet

	peerMu       sync.RWMutex
	allowedPeers map[netip.AddrPort]struct{}

	dlMu          sync.Mutex
	readDeadline  time.Time
	dlChangedCh   chan struct{}

	closed    chan struct{}
	readDone  chan struct{}
	closeOnce sync.Once
	closeErr  error

	stunPackets         atomic.Uint64
	punchPackets        atomic.Uint64
	quicPackets         atomic.Uint64
	droppedUnauthorized atomic.Uint64
	droppedUnknown      atomic.Uint64
	droppedFull         atomic.Uint64
}

var _ net.PacketConn = (*DemuxPacketConn)(nil)

// NewDemuxPacketConn takes ownership of raw and starts the single reader goroutine.
// If raw is a *net.UDPConn, its OS socket buffers are tuned best-effort.
func NewDemuxPacketConn(raw net.PacketConn) *DemuxPacketConn {
	if udpConn, ok := raw.(*net.UDPConn); ok {
		TuneUDPConn(udpConn)
	}
	d := &DemuxPacketConn{
		raw:          raw,
		stunCh:       make(chan Packet, demuxSTUNQueueSize),
		punchCh:      make(chan Packet, demuxPunchQueueSize),
		quicCh:       make(chan Packet, demuxQUICQueueSize),
		allowedPeers: make(map[netip.AddrPort]struct{}),
		dlChangedCh:  make(chan struct{}),
		closed:       make(chan struct{}),
		readDone:     make(chan struct{}),
	}
	go d.readLoop()
	return d
}

// STUNChan returns the channel receiving incoming STUN packets.
func (d *DemuxPacketConn) STUNChan() <-chan Packet {
	return d.stunCh
}

// PunchChan returns the channel receiving incoming Punch packets.
func (d *DemuxPacketConn) PunchChan() <-chan Packet {
	return d.punchCh
}

// Stats returns a snapshot of packet routing and drop counters.
func (d *DemuxPacketConn) Stats() DemuxStats {
	return DemuxStats{
		STUNPackets:         d.stunPackets.Load(),
		PunchPackets:        d.punchPackets.Load(),
		QUICPackets:         d.quicPackets.Load(),
		DroppedUnauthorized: d.droppedUnauthorized.Load(),
		DroppedUnknown:      d.droppedUnknown.Load(),
		DroppedFull:         d.droppedFull.Load(),
	}
}

func udpAddrToAddrPort(addr net.Addr) (netip.AddrPort, *net.UDPAddr, bool) {
	u, ok := addr.(*net.UDPAddr)
	if !ok || u == nil || u.Port <= 0 || u.Port > 65535 {
		return netip.AddrPort{}, nil, false
	}
	ip, ok := netip.AddrFromSlice(u.IP)
	if !ok {
		return netip.AddrPort{}, nil, false
	}
	ip = ip.Unmap()
	ap := netip.AddrPortFrom(ip, uint16(u.Port))
	return ap, u, true
}

// AllowPeer adds addr to the QUIC source allowlist.
func (d *DemuxPacketConn) AllowPeer(addr *net.UDPAddr) {
	ap, _, ok := udpAddrToAddrPort(addr)
	if !ok {
		return
	}
	d.peerMu.Lock()
	d.allowedPeers[ap] = struct{}{}
	d.peerMu.Unlock()
}

// RevokePeer removes addr from the QUIC source allowlist.
func (d *DemuxPacketConn) RevokePeer(addr *net.UDPAddr) {
	ap, _, ok := udpAddrToAddrPort(addr)
	if !ok {
		return
	}
	d.peerMu.Lock()
	delete(d.allowedPeers, ap)
	d.peerMu.Unlock()
}

// IsPeerAllowed reports whether addr is currently authorized to pass QUIC packets.
func (d *DemuxPacketConn) IsPeerAllowed(addr *net.UDPAddr) bool {
	ap, _, ok := udpAddrToAddrPort(addr)
	if !ok {
		return false
	}
	return d.isAddrPortAllowed(ap)
}

func (d *DemuxPacketConn) isAddrPortAllowed(ap netip.AddrPort) bool {
	d.peerMu.RLock()
	_, ok := d.allowedPeers[ap]
	d.peerMu.RUnlock()
	return ok
}

func (d *DemuxPacketConn) isClosed() bool {
	select {
	case <-d.closed:
		return true
	default:
		return false
	}
}

func (d *DemuxPacketConn) readLoop() {
	defer close(d.readDone)
	buf := make([]byte, demuxMaxDatagram)
	for {
		n, addr, err := d.raw.ReadFrom(buf)
		if err != nil {
			if d.isClosed() || errors.Is(err, net.ErrClosed) {
				return
			}
			// Transient OS errors (e.g., Windows WSAECONNRESET on UDP ICMP unreachable)
			// must not tear down the demuxer.
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				continue
			}
			select {
			case <-d.closed:
				return
			case <-time.After(2 * time.Millisecond):
			}
			continue
		}
		if n <= 0 {
			continue
		}
		ap, udpAddr, ok := udpAddrToAddrPort(addr)
		if !ok {
			d.droppedUnknown.Add(1)
			continue
		}

		data := buf[:n]
		switch {
		case IsSTUNPacket(data):
			d.stunPackets.Add(1)
			d.enqueue(d.stunCh, data, udpAddr)
		case IsPunchPacket(data):
			d.punchPackets.Add(1)
			d.enqueue(d.punchCh, data, udpAddr)
		case IsQUICPacket(data):
			if !d.isAddrPortAllowed(ap) {
				// Unauthorized QUIC source: O(1) drop, zero allocation, zero reply.
				d.droppedUnauthorized.Add(1)
				continue
			}
			d.quicPackets.Add(1)
			d.enqueue(d.quicCh, data, udpAddr)
		default:
			d.droppedUnknown.Add(1)
		}
	}
}

func (d *DemuxPacketConn) enqueue(ch chan Packet, data []byte, addr *net.UDPAddr) {
	if len(ch) == cap(ch) {
		d.droppedFull.Add(1)
		return
	}
	cp := make([]byte, len(data))
	copy(cp, data)
	addrCopy := &net.UDPAddr{
		IP:   append(net.IP(nil), addr.IP...),
		Port: addr.Port,
		Zone: addr.Zone,
	}
	select {
	case ch <- Packet{Data: cp, Addr: addrCopy}:
	default:
		d.droppedFull.Add(1)
	}
}

// ReadFrom delivers authorized QUIC datagrams to quic.Transport.
func (d *DemuxPacketConn) ReadFrom(p []byte) (int, net.Addr, error) {
	for {
		d.dlMu.Lock()
		dl := d.readDeadline
		dlCh := d.dlChangedCh
		d.dlMu.Unlock()

		select {
		case <-d.closed:
			return 0, nil, net.ErrClosed
		default:
		}

		if !dl.IsZero() {
			wait := time.Until(dl)
			if wait <= 0 {
				return 0, nil, os.ErrDeadlineExceeded
			}
			timer := time.NewTimer(wait)
			select {
			case pkt := <-d.quicCh:
				timer.Stop()
				n := copy(p, pkt.Data)
				return n, pkt.Addr, nil
			case <-d.closed:
				timer.Stop()
				return 0, nil, net.ErrClosed
			case <-dlCh:
				timer.Stop()
				continue
			case <-timer.C:
				return 0, nil, os.ErrDeadlineExceeded
			}
		}

		select {
		case pkt := <-d.quicCh:
			n := copy(p, pkt.Data)
			return n, pkt.Addr, nil
		case <-d.closed:
			return 0, nil, net.ErrClosed
		case <-dlCh:
			continue
		}
	}
}

// WriteTo writes a datagram directly through the underlying PacketConn.
func (d *DemuxPacketConn) WriteTo(p []byte, addr net.Addr) (int, error) {
	if d.isClosed() {
		return 0, net.ErrClosed
	}
	return d.raw.WriteTo(p, addr)
}

// Close closes the underlying PacketConn and waits for the reader goroutine to exit.
func (d *DemuxPacketConn) Close() error {
	d.closeOnce.Do(func() {
		close(d.closed)
		d.closeErr = d.raw.Close()
		<-d.readDone
	})
	return d.closeErr
}

// LocalAddr returns the local network address of the underlying PacketConn.
func (d *DemuxPacketConn) LocalAddr() net.Addr {
	return d.raw.LocalAddr()
}

// SetDeadline sets both read and write deadlines.
func (d *DemuxPacketConn) SetDeadline(t time.Time) error {
	if err := d.SetReadDeadline(t); err != nil {
		return err
	}
	return d.SetWriteDeadline(t)
}

// SetReadDeadline sets the deadline for ReadFrom calls.
func (d *DemuxPacketConn) SetReadDeadline(t time.Time) error {
	d.dlMu.Lock()
	d.readDeadline = t
	close(d.dlChangedCh)
	d.dlChangedCh = make(chan struct{})
	d.dlMu.Unlock()
	return nil
}

// SetWriteDeadline sets the write deadline on the underlying PacketConn.
func (d *DemuxPacketConn) SetWriteDeadline(t time.Time) error {
	return d.raw.SetWriteDeadline(t)
}

// SetReadBuffer forwards OS receive buffer sizing to the underlying UDPConn when supported,
// avoiding quic-go's non-UDPConn buffer warning.
func (d *DemuxPacketConn) SetReadBuffer(bytes int) error {
	if s, ok := d.raw.(interface{ SetReadBuffer(int) error }); ok {
		return s.SetReadBuffer(bytes)
	}
	return nil
}

// SetWriteBuffer forwards OS send buffer sizing to the underlying UDPConn when supported.
func (d *DemuxPacketConn) SetWriteBuffer(bytes int) error {
	if s, ok := d.raw.(interface{ SetWriteBuffer(int) error }); ok {
		return s.SetWriteBuffer(bytes)
	}
	return nil
}
