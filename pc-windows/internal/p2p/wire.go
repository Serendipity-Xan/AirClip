package p2p

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"fmt"
)

const (
	// Role constants per P2P_PROTOCOL.md section 3.1.
	RoleInitiator byte = 0x01
	RoleResponder byte = 0x02

	// Plaintext HMAC punch packet types per P2P_PROTOCOL.md section 3.2.
	TypePunch    byte = 0x01
	TypePunchAck byte = 0x02

	// Encrypted frame types per P2P_PROTOCOL.md section 3.3.
	FrameFileStart    byte = 0x10
	FrameFileStartAck byte = 0x11
	FrameData         byte = 0x12
	FrameSACK         byte = 0x13
	FrameFileEnd      byte = 0x14
	FrameFileEndAck   byte = 0x15
	FrameSessionClose byte = 0x16

	// FileEndAck status bytes.
	FileEndOK  byte = 0x00
	FileEndErr byte = 0x01

	// Fixed wire sizes and transfer window constants per P2P_PROTOCOL.md sections 3.2-3.5.
	PunchPacketSize       = 22
	FrameHeaderSize       = 16
	GCMTagSize            = 16
	MinFrameSize          = FrameHeaderSize + GCMTagSize
	ChunkSize             = 1200
	SACKPayloadSize       = 40
	FileEndPayloadSize    = 40
	FileEndAckPayloadSize = 1
	MaxWindow             = 256
)

// Magic is the 4-byte AirClip P2P-UDP v1 packet magic ("ACP1").
var Magic = [4]byte{'A', 'C', 'P', '1'}

// Frame represents a decrypted AirClip P2P-UDP v1 frame.
type Frame struct {
	Type         byte
	Role         byte
	FileIdx      uint16
	Seq          uint32
	NonceCounter uint32
	Payload      []byte
}

// FileStartMeta is the UTF-8 JSON payload for FILE_START frames per P2P_PROTOCOL.md section 3.4.
type FileStartMeta struct {
	BatchID        string `json:"batch_id"`
	BatchIndex     int    `json:"batch_index"`
	BatchTotal     int    `json:"batch_total"`
	FromDeviceID   string `json:"from_device_id"`
	FromDeviceName string `json:"from_device_name"`
	ToDeviceID     string `json:"to_device_id"`
	Kind           string `json:"kind"`
	Filename       string `json:"filename"`
	MimeType       string `json:"mime_type"`
	Size           int64  `json:"size"`
	SyncSource     string `json:"sync_source"`
}

// DeriveSessionKey derives the 32-byte AES-256-GCM / HMAC-SHA256 key per P2P_PROTOCOL.md section 3.1:
// SHA256("airclip-p2p-key-v1:" + token + ":" + session_id).
func DeriveSessionKey(token, sessionID string) [32]byte {
	return sha256.Sum256([]byte("airclip-p2p-key-v1:" + token + ":" + sessionID))
}

// NewSessionAEAD creates the AES-256-GCM AEAD cipher for a 32-byte session key.
func NewSessionAEAD(key [32]byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func computePunchMAC(key []byte, sessionID string, role byte) [16]byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("punch:"))
	mac.Write([]byte{role})
	mac.Write([]byte(":" + sessionID))
	sum := mac.Sum(nil)
	var out [16]byte
	copy(out[:], sum[:16])
	return out
}

// BuildPunchPacket builds a 22-byte PUNCH or PUNCH_ACK packet per P2P_PROTOCOL.md section 3.2:
// Magic("ACP1") [4B] || pktType [1B] || role [1B] || HMAC_SHA256(key, "punch:" || [role] || ":" + sessionID)[:16] [16B].
func BuildPunchPacket(key []byte, sessionID string, pktType, role byte) []byte {
	pkt := make([]byte, PunchPacketSize)
	copy(pkt[0:4], Magic[:])
	pkt[4] = pktType
	pkt[5] = role
	tag := computePunchMAC(key, sessionID, role)
	copy(pkt[6:22], tag[:])
	return pkt
}

// VerifyPunchPacket verifies a 22-byte PUNCH or PUNCH_ACK packet using constant-time HMAC comparison.
func VerifyPunchPacket(key []byte, sessionID string, raw []byte) (pktType byte, role byte, ok bool) {
	if len(raw) != PunchPacketSize {
		return 0, 0, false
	}
	if raw[0] != Magic[0] || raw[1] != Magic[1] || raw[2] != Magic[2] || raw[3] != Magic[3] {
		return 0, 0, false
	}
	pktType = raw[4]
	if pktType != TypePunch && pktType != TypePunchAck {
		return 0, 0, false
	}
	role = raw[5]
	if role != RoleInitiator && role != RoleResponder {
		return 0, 0, false
	}
	expected := computePunchMAC(key, sessionID, role)
	if subtle.ConstantTimeCompare(raw[6:22], expected[:]) != 1 {
		return 0, 0, false
	}
	return pktType, role, true
}

func buildFrameNonce(role byte, seq, nonceCounter uint32) [12]byte {
	var nonce [12]byte
	nonce[0] = role
	// nonce[1..3] are 0x00 per P2P_PROTOCOL.md section 3.3.
	binary.BigEndian.PutUint32(nonce[4:8], seq)
	binary.BigEndian.PutUint32(nonce[8:12], nonceCounter)
	return nonce
}

// SealFrame builds Header(16B) || Ciphertext || GCM_Tag(16B) using the 16-byte header as AAD
// and [role, 0, 0, 0, seq_BE(4B), nonceCounter_BE(4B)] as the 12-byte AES-256-GCM nonce.
func SealFrame(aead cipher.AEAD, frameType, role byte, fileIdx uint16, seq, nonceCounter uint32, payload []byte) []byte {
	out := make([]byte, FrameHeaderSize, FrameHeaderSize+len(payload)+aead.Overhead())
	copy(out[0:4], Magic[:])
	out[4] = frameType
	out[5] = role
	binary.BigEndian.PutUint16(out[6:8], fileIdx)
	binary.BigEndian.PutUint32(out[8:12], seq)
	binary.BigEndian.PutUint32(out[12:16], nonceCounter)

	nonce := buildFrameNonce(role, seq, nonceCounter)
	return aead.Seal(out, nonce[:], payload, out[:FrameHeaderSize])
}

// OpenFrame authenticates and decrypts a P2P-UDP v1 frame using its 16-byte header as GCM AAD.
func OpenFrame(aead cipher.AEAD, raw []byte) (Frame, error) {
	if len(raw) < FrameHeaderSize+aead.Overhead() {
		return Frame{}, errors.New("frame too short")
	}
	if raw[0] != Magic[0] || raw[1] != Magic[1] || raw[2] != Magic[2] || raw[3] != Magic[3] {
		return Frame{}, errors.New("invalid frame magic")
	}
	frameType := raw[4]
	role := raw[5]
	if role != RoleInitiator && role != RoleResponder {
		return Frame{}, fmt.Errorf("invalid role 0x%02x", role)
	}
	fileIdx := binary.BigEndian.Uint16(raw[6:8])
	seq := binary.BigEndian.Uint32(raw[8:12])
	nonceCounter := binary.BigEndian.Uint32(raw[12:16])

	nonce := buildFrameNonce(role, seq, nonceCounter)
	plaintext, err := aead.Open(nil, nonce[:], raw[FrameHeaderSize:], raw[:FrameHeaderSize])
	if err != nil {
		return Frame{}, fmt.Errorf("decrypt frame: %w", err)
	}
	return Frame{
		Type:         frameType,
		Role:         role,
		FileIdx:      fileIdx,
		Seq:          seq,
		NonceCounter: nonceCounter,
		Payload:      plaintext,
	}, nil
}

// EncodeSACK encodes the 40-byte SACK payload:
// ackBase (uint32 BE) || bitmap (32 bytes, bit i = ackBase+1+i at bitmap[i/8] & (1<<(i%8))) || rwnd (uint32 BE).
func EncodeSACK(ackBase uint32, bitmap [32]byte, rwnd uint32) []byte {
	out := make([]byte, SACKPayloadSize)
	binary.BigEndian.PutUint32(out[0:4], ackBase)
	copy(out[4:36], bitmap[:])
	binary.BigEndian.PutUint32(out[36:40], rwnd)
	return out
}

// DecodeSACK decodes a 40-byte SACK payload.
func DecodeSACK(payload []byte) (ackBase uint32, bitmap [32]byte, rwnd uint32, err error) {
	if len(payload) != SACKPayloadSize {
		return 0, bitmap, 0, fmt.Errorf("invalid SACK payload length %d", len(payload))
	}
	ackBase = binary.BigEndian.Uint32(payload[0:4])
	copy(bitmap[:], payload[4:36])
	rwnd = binary.BigEndian.Uint32(payload[36:40])
	return ackBase, bitmap, rwnd, nil
}

// EncodeFileEnd encodes the 40-byte FILE_END payload: totalBytes (uint64 BE) || sha256 (32B).
func EncodeFileEnd(totalBytes uint64, sha256Sum [32]byte) []byte {
	out := make([]byte, FileEndPayloadSize)
	binary.BigEndian.PutUint64(out[0:8], totalBytes)
	copy(out[8:40], sha256Sum[:])
	return out
}

// DecodeFileEnd decodes a 40-byte FILE_END payload.
func DecodeFileEnd(payload []byte) (totalBytes uint64, sha256Sum [32]byte, err error) {
	if len(payload) != FileEndPayloadSize {
		return 0, sha256Sum, fmt.Errorf("invalid FILE_END payload length %d", len(payload))
	}
	totalBytes = binary.BigEndian.Uint64(payload[0:8])
	copy(sha256Sum[:], payload[8:40])
	return totalBytes, sha256Sum, nil
}
