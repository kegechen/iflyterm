package p2p

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"errors"
)

const (
	// PunchPacketLen is the exact binary size of an authenticated punch packet:
	//   [0..4]   Magic (4B):      0x21, 'T', 'P', '2' (first byte 0x21 in [16..63], disjoint from STUN [0..3] and QUIC >= 64)
	//   [4]      Dir (1B):        1 = Client->Server, 2 = Server->Client
	//   [5..21]  AttemptID (16B): raw 128-bit attempt identifier
	//   [21]     Flags (1B):      bit0 = ACK
	//   [22..34] Nonce (12B):     CSPRNG nonce
	//   [34..50] HMAC (16B):      truncated 128-bit HMAC-SHA256
	PunchPacketLen = 50

	punchSignedBytes = 34
	punchHMACLen     = 16
	punchSecretLen   = 32

	// PunchHMACDomain domain-separates punch MACs from all other HMAC uses.
	PunchHMACDomain = "iflyterm-p2p-punch-v1\x00"

	// DirClientToServer marks punch packets sent by the client (Android/initiator) to the server (PC).
	DirClientToServer byte = 1
	// DirServerToClient marks punch packets sent by the server (PC) to the client (Android/initiator).
	DirServerToClient byte = 2

	// FlagPunchReq marks an initial hole-punch probe packet.
	FlagPunchReq byte = 0x00
	// FlagPunchAck marks a bidirectional confirmation reply packet.
	FlagPunchAck byte = 0x01
)

// PunchMagic is the 4-byte wire prefix of authenticated punch packets.
// Its first byte (0x21 = 33) lies strictly inside RFC 7983's [16..63] band,
// ensuring zero overlap with STUN ([0..3]) and QUIC (>= 64, fixed/long header bits).
var PunchMagic = [4]byte{0x21, 'T', 'P', '2'}

var stunMagicCookie = [4]byte{0x21, 0x12, 0xA4, 0x42}

var (
	ErrInvalidPunchLen      = errors.New("p2p: invalid punch packet length")
	ErrInvalidPunchMagic    = errors.New("p2p: invalid punch packet magic")
	ErrInvalidPunchSecret   = errors.New("p2p: punch secret must be 32 bytes")
	ErrInvalidPunchDir      = errors.New("p2p: invalid punch direction")
	ErrInvalidPunchFlags    = errors.New("p2p: invalid punch flags")
	ErrInvalidPunchNonce    = errors.New("p2p: punch nonce must be 12 bytes")
	ErrPunchAuthFailed      = errors.New("p2p: punch HMAC verification failed")
	ErrPunchDirMismatch     = errors.New("p2p: punch direction mismatch (possible reflection)")
	ErrPunchAttemptMismatch = errors.New("p2p: punch attempt_id mismatch")
)

// PunchPacket is the decoded form of a verified 50-byte binary punch datagram.
type PunchPacket struct {
	Dir       byte
	AttemptID [16]byte
	Flags     byte
	Nonce     [12]byte
}

// IsAck reports whether the ACK flag bit is set.
func (p PunchPacket) IsAck() bool {
	return p.Flags&FlagPunchAck != 0
}

// IsSTUNPacket performs an O(1) RFC 5389 / RFC 7983 check for a STUN packet:
// length >= 20, first byte in [0..3], and STUN magic cookie 0x2112A442 at bytes 4..8.
func IsSTUNPacket(b []byte) bool {
	return len(b) >= 20 &&
		b[0] <= 3 &&
		b[4] == stunMagicCookie[0] &&
		b[5] == stunMagicCookie[1] &&
		b[6] == stunMagicCookie[2] &&
		b[7] == stunMagicCookie[3]
}

// IsPunchPacket performs an O(1) structural check for an iFlyTerm P2P punch packet.
func IsPunchPacket(b []byte) bool {
	return len(b) == PunchPacketLen &&
		b[0] == PunchMagic[0] &&
		b[1] == PunchMagic[1] &&
		b[2] == PunchMagic[2] &&
		b[3] == PunchMagic[3]
}

// IsQUICPacket performs an O(1) RFC 7983 / RFC 9000 first-byte check for QUIC packets (>= 64).
func IsQUICPacket(b []byte) bool {
	return len(b) > 0 && b[0] >= 64
}

func isValidPunchDir(dir byte) bool {
	return dir == DirClientToServer || dir == DirServerToClient
}

func computePunchMAC(secret []byte, header34 []byte) [punchHMACLen]byte {
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write([]byte(PunchHMACDomain))
	_, _ = mac.Write(header34)
	sum := mac.Sum(nil)
	var out [punchHMACLen]byte
	copy(out[:], sum[:punchHMACLen])
	return out
}

// EncodePunch encodes and signs a 50-byte binary punch packet.
// If nonce is nil or empty, 12 random bytes are generated from crypto/rand.
func EncodePunch(secret []byte, dir byte, attemptID [16]byte, flags byte, nonce []byte) ([]byte, error) {
	if len(secret) != punchSecretLen {
		return nil, ErrInvalidPunchSecret
	}
	if !isValidPunchDir(dir) {
		return nil, ErrInvalidPunchDir
	}
	if flags&^FlagPunchAck != 0 {
		return nil, ErrInvalidPunchFlags
	}

	var nonceBytes [12]byte
	if len(nonce) == 0 {
		if _, err := rand.Read(nonceBytes[:]); err != nil {
			return nil, err
		}
	} else if len(nonce) == 12 {
		copy(nonceBytes[:], nonce)
	} else {
		return nil, ErrInvalidPunchNonce
	}

	buf := make([]byte, PunchPacketLen)
	copy(buf[0:4], PunchMagic[:])
	buf[4] = dir
	copy(buf[5:21], attemptID[:])
	buf[21] = flags
	copy(buf[22:34], nonceBytes[:])

	tag := computePunchMAC(secret, buf[:punchSignedBytes])
	copy(buf[34:50], tag[:])
	return buf, nil
}

// DecodeAndVerifyPunch parses and cryptographically verifies a 50-byte punch packet.
// It uses constant-time HMAC verification and strictly checks the expected direction
// and attempt ID to defeat forgery, replay across attempts, and reflection attacks.
func DecodeAndVerifyPunch(raw []byte, secret []byte, expectedDir byte, expectedAttemptID [16]byte) (PunchPacket, error) {
	var pkt PunchPacket
	if len(raw) != PunchPacketLen {
		return pkt, ErrInvalidPunchLen
	}
	if !bytes.Equal(raw[0:4], PunchMagic[:]) {
		return pkt, ErrInvalidPunchMagic
	}
	if len(secret) != punchSecretLen {
		return pkt, ErrInvalidPunchSecret
	}
	if !isValidPunchDir(expectedDir) {
		return pkt, ErrInvalidPunchDir
	}

	expectedMAC := computePunchMAC(secret, raw[:punchSignedBytes])
	if !hmac.Equal(raw[34:50], expectedMAC[:]) {
		return pkt, ErrPunchAuthFailed
	}

	if raw[4] != expectedDir {
		return pkt, ErrPunchDirMismatch
	}
	if !bytes.Equal(raw[5:21], expectedAttemptID[:]) {
		return pkt, ErrPunchAttemptMismatch
	}
	if raw[21]&^FlagPunchAck != 0 {
		return pkt, ErrInvalidPunchFlags
	}

	pkt.Dir = raw[4]
	copy(pkt.AttemptID[:], raw[5:21])
	pkt.Flags = raw[21]
	copy(pkt.Nonce[:], raw[22:34])
	return pkt, nil
}
