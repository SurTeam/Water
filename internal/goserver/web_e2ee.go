package goserver

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"

	"golang.org/x/crypto/chacha20poly1305"
	"golang.org/x/crypto/hkdf"
)

const (
	webE2EEVersion         = 2
	webE2EEInfoKeys        = "water-e2ee-v2-keys"
	webE2EEInfoRekey       = "water-e2ee-v2-rekey"
	webE2EEMaxRecordSize   = 16*1024*1024 + 1024
	webE2EERekeyInterval   = uint64(1 << 20)
	webE2EECipherAESGCM    = "aes-256-gcm"
	webE2EECipherChaCha20  = "chacha20-poly1305"
)

var webE2EEPrefix = [4]byte{'W', 'T', 'E', '2'}

type e2eeHelloMessage struct {
	Type          string   `json:"type"`
	Version       int      `json:"version,omitempty"`
	Ciphers       []string `json:"ciphers,omitempty"`
	Cipher        string   `json:"cipher,omitempty"`
	ClientNonce   string   `json:"client_nonce,omitempty"`
	ServerNonce   string   `json:"server_nonce,omitempty"`
	ClientPub     string   `json:"client_pub,omitempty"`
	ServerPub     string   `json:"server_pub,omitempty"`
	ServerConfirm string   `json:"server_confirm,omitempty"`
}

// webE2EETranscript computes the canonical SHA-256 transcript binding protocol
// version, selected cipher, server/device identities, nonces, and ephemeral X25519 keys.
func webE2EETranscript(cipherName, serverID, deviceID string, clientNonce, serverNonce, clientPub, serverPub []byte) []byte {
	h := sha256.New()
	writeField := func(b []byte) {
		var lenBuf [4]byte
		binary.BigEndian.PutUint32(lenBuf[:], uint32(len(b)))
		_, _ = h.Write(lenBuf[:])
		_, _ = h.Write(b)
	}
	writeField([]byte("water-e2ee-v2"))
	writeField([]byte(cipherName))
	writeField([]byte(serverID))
	writeField([]byte(deviceID))
	writeField(clientNonce)
	writeField(serverNonce)
	writeField(clientPub)
	writeField(serverPub)
	return h.Sum(nil)
}

// deriveWebE2EEv2Keys uses 2-step HKDF chaining so browsers can hold rootKey as
// a non-extractable WebCrypto HMAC-SHA256 CryptoKey in IndexedDB:
//
//	pskPRK = HMAC-SHA256(key=rootKey, data=transcript)
//	[c2sKey || s2cKey || confirmKey] = HKDF-SHA256(ikm=sharedSecret, salt=pskPRK, info="water-e2ee-v2-keys")
func deriveWebE2EEv2Keys(rootKey, sharedSecret, transcript []byte) (c2sKey, s2cKey, confirmKey []byte, err error) {
	if len(rootKey) != 32 {
		return nil, nil, nil, errors.New("invalid E2EE root key length")
	}
	if len(sharedSecret) != 32 {
		return nil, nil, nil, errors.New("invalid X25519 shared secret length")
	}
	if len(transcript) != 32 {
		return nil, nil, nil, errors.New("invalid E2EE transcript length")
	}
	mac := hmac.New(sha256.New, rootKey)
	_, _ = mac.Write(transcript)
	pskPRK := mac.Sum(nil)

	r := hkdf.New(sha256.New, sharedSecret, pskPRK, []byte(webE2EEInfoKeys))
	material := make([]byte, 96)
	if _, err := io.ReadFull(r, material); err != nil {
		return nil, nil, nil, err
	}
	return material[:32], material[32:64], material[64:96], nil
}

func computeWebE2EEConfirm(confirmKey, transcript []byte) []byte {
	mac := hmac.New(sha256.New, confirmKey)
	_, _ = mac.Write(transcript)
	return mac.Sum(nil)
}

func ratchetWebE2EEKey(currentKey []byte) ([]byte, error) {
	r := hkdf.New(sha256.New, currentKey, nil, []byte(webE2EEInfoRekey))
	next := make([]byte, 32)
	if _, err := io.ReadFull(r, next); err != nil {
		return nil, err
	}
	return next, nil
}

func newWebE2EEAEAD(cipherName string, key []byte) (cipher.AEAD, error) {
	switch cipherName {
	case webE2EECipherAESGCM:
		block, err := aes.NewCipher(key)
		if err != nil {
			return nil, err
		}
		return cipher.NewGCM(block)
	case webE2EECipherChaCha20:
		return chacha20poly1305.New(key)
	default:
		return nil, fmt.Errorf("unsupported E2EE cipher %q", cipherName)
	}
}

func selectWebE2EECipher(offered []string) (string, error) {
	hasAES := false
	hasChaCha := false
	for _, c := range offered {
		switch c {
		case webE2EECipherAESGCM:
			hasAES = true
		case webE2EECipherChaCha20:
			hasChaCha = true
		}
	}
	if hasAES {
		return webE2EECipherAESGCM, nil
	}
	if hasChaCha {
		return webE2EECipherChaCha20, nil
	}
	return "", errors.New("no mutually supported E2EE cipher offered")
}

func readLenFrame(r io.Reader, maxLen int) ([]byte, error) {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, err
	}
	n := int(binary.BigEndian.Uint32(hdr[:]))
	if n <= 0 || n > maxLen {
		return nil, fmt.Errorf("invalid framed record length %d", n)
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return nil, err
	}
	return buf, nil
}

func writeLenFrame(w io.Writer, payload []byte) error {
	var hdr [4]byte
	binary.BigEndian.PutUint32(hdr[:], uint32(len(payload)))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	_, err := w.Write(payload)
	return err
}

// serverWebE2EEHandshake upgrades raw to an authenticated, forward-secret WTE2
// stream using ephemeral X25519 ECDH + out-of-band pairing rootKey + transcript binding.
func serverWebE2EEHandshake(raw net.Conn, rootKeyB64, serverID, deviceID string) (net.Conn, error) {
	rootKey, err := base64.RawURLEncoding.DecodeString(rootKeyB64)
	if err != nil || len(rootKey) != 32 {
		return nil, errors.New("invalid stored E2EE key")
	}
	payload, err := readLenFrame(raw, 4096)
	if err != nil {
		return nil, fmt.Errorf("e2ee handshake read: %w", err)
	}
	var hello e2eeHelloMessage
	if err := json.Unmarshal(payload, &hello); err != nil || hello.Type != "e2ee.hello" || hello.Version != webE2EEVersion {
		return nil, errors.New("expected WTE2 e2ee.hello handshake")
	}
	selectedCipher, err := selectWebE2EECipher(hello.Ciphers)
	if err != nil {
		return nil, err
	}
	clientNonce, err := base64.RawURLEncoding.DecodeString(hello.ClientNonce)
	if err != nil || len(clientNonce) != 32 {
		return nil, errors.New("invalid e2ee client_nonce")
	}
	clientPubBytes, err := base64.RawURLEncoding.DecodeString(hello.ClientPub)
	if err != nil || len(clientPubBytes) != 32 {
		return nil, errors.New("invalid e2ee client_pub")
	}
	curve := ecdh.X25519()
	clientPub, err := curve.NewPublicKey(clientPubBytes)
	if err != nil {
		return nil, fmt.Errorf("invalid X25519 client public key: %w", err)
	}
	serverPriv, err := curve.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	sharedSecret, err := serverPriv.ECDH(clientPub)
	if err != nil {
		return nil, fmt.Errorf("X25519 ECDH failed: %w", err)
	}
	serverNonce := make([]byte, 32)
	if _, err := rand.Read(serverNonce); err != nil {
		return nil, err
	}
	serverPubBytes := serverPriv.PublicKey().Bytes()

	transcript := webE2EETranscript(selectedCipher, serverID, deviceID, clientNonce, serverNonce, clientPubBytes, serverPubBytes)
	c2sKey, s2cKey, confirmKey, err := deriveWebE2EEv2Keys(rootKey, sharedSecret, transcript)
	if err != nil {
		return nil, err
	}
	rxAEAD, err := newWebE2EEAEAD(selectedCipher, c2sKey)
	if err != nil {
		return nil, err
	}
	txAEAD, err := newWebE2EEAEAD(selectedCipher, s2cKey)
	if err != nil {
		return nil, err
	}
	confirmTag := computeWebE2EEConfirm(confirmKey, transcript)
	reply, _ := json.Marshal(e2eeHelloMessage{
		Type:          "e2ee.hello",
		Version:       webE2EEVersion,
		Cipher:        selectedCipher,
		ServerNonce:   base64.RawURLEncoding.EncodeToString(serverNonce),
		ServerPub:     base64.RawURLEncoding.EncodeToString(serverPubBytes),
		ServerConfirm: base64.RawURLEncoding.EncodeToString(confirmTag),
	})
	if err := writeLenFrame(raw, reply); err != nil {
		return nil, fmt.Errorf("e2ee handshake write: %w", err)
	}
	return &e2eeConn{
		Conn:       raw,
		cipherName: selectedCipher,
		rxKey:      c2sKey,
		txKey:      s2cKey,
		rxAEAD:     rxAEAD,
		txAEAD:     txAEAD,
	}, nil
}

// clientWebE2EEHandshake performs the client side of the WTE2 handshake.
func clientWebE2EEHandshake(raw net.Conn, rootKeyB64, serverID, deviceID string, offeredCiphers []string) (net.Conn, string, error) {
	rootKey, err := base64.RawURLEncoding.DecodeString(rootKeyB64)
	if err != nil || len(rootKey) != 32 {
		return nil, "", errors.New("invalid E2EE key")
	}
	if len(offeredCiphers) == 0 {
		offeredCiphers = []string{webE2EECipherAESGCM, webE2EECipherChaCha20}
	}
	curve := ecdh.X25519()
	clientPriv, err := curve.GenerateKey(rand.Reader)
	if err != nil {
		return nil, "", err
	}
	clientPubBytes := clientPriv.PublicKey().Bytes()
	clientNonce := make([]byte, 32)
	if _, err := rand.Read(clientNonce); err != nil {
		return nil, "", err
	}
	hello, _ := json.Marshal(e2eeHelloMessage{
		Type:        "e2ee.hello",
		Version:     webE2EEVersion,
		Ciphers:     offeredCiphers,
		ClientNonce: base64.RawURLEncoding.EncodeToString(clientNonce),
		ClientPub:   base64.RawURLEncoding.EncodeToString(clientPubBytes),
	})
	if err := writeLenFrame(raw, hello); err != nil {
		return nil, "", err
	}
	payload, err := readLenFrame(raw, 4096)
	if err != nil {
		return nil, "", err
	}
	var reply e2eeHelloMessage
	if err := json.Unmarshal(payload, &reply); err != nil || reply.Type != "e2ee.hello" || reply.Version != webE2EEVersion {
		return nil, "", errors.New("invalid WTE2 server hello")
	}
	serverNonce, err := base64.RawURLEncoding.DecodeString(reply.ServerNonce)
	if err != nil || len(serverNonce) != 32 {
		return nil, "", errors.New("invalid e2ee server_nonce")
	}
	serverPubBytes, err := base64.RawURLEncoding.DecodeString(reply.ServerPub)
	if err != nil || len(serverPubBytes) != 32 {
		return nil, "", errors.New("invalid e2ee server_pub")
	}
	serverConfirm, err := base64.RawURLEncoding.DecodeString(reply.ServerConfirm)
	if err != nil || len(serverConfirm) != 32 {
		return nil, "", errors.New("invalid e2ee server_confirm")
	}
	serverPub, err := curve.NewPublicKey(serverPubBytes)
	if err != nil {
		return nil, "", fmt.Errorf("invalid X25519 server public key: %w", err)
	}
	sharedSecret, err := clientPriv.ECDH(serverPub)
	if err != nil {
		return nil, "", fmt.Errorf("X25519 ECDH failed: %w", err)
	}
	transcript := webE2EETranscript(reply.Cipher, serverID, deviceID, clientNonce, serverNonce, clientPubBytes, serverPubBytes)
	c2sKey, s2cKey, confirmKey, err := deriveWebE2EEv2Keys(rootKey, sharedSecret, transcript)
	if err != nil {
		return nil, "", err
	}
	expectedConfirm := computeWebE2EEConfirm(confirmKey, transcript)
	if !hmac.Equal(serverConfirm, expectedConfirm) {
		return nil, "", errors.New("E2EE server key confirmation failed")
	}
	txAEAD, err := newWebE2EEAEAD(reply.Cipher, c2sKey)
	if err != nil {
		return nil, "", err
	}
	rxAEAD, err := newWebE2EEAEAD(reply.Cipher, s2cKey)
	if err != nil {
		return nil, "", err
	}
	return &e2eeConn{
		Conn:       raw,
		cipherName: reply.Cipher,
		rxKey:      s2cKey,
		txKey:      c2sKey,
		rxAEAD:     rxAEAD,
		txAEAD:     txAEAD,
	}, reply.Cipher, nil
}

type e2eeConn struct {
	net.Conn
	cipherName string

	rxMu   sync.Mutex
	rxKey  []byte
	rxAEAD cipher.AEAD
	rxSeq  uint64
	rxBuf  []byte

	txMu   sync.Mutex
	txKey  []byte
	txAEAD cipher.AEAD
	txSeq  uint64
}

func e2eeNonceAndAAD(seq uint64) (nonce [12]byte, aad [12]byte) {
	binary.BigEndian.PutUint64(nonce[4:], seq)
	copy(aad[:4], webE2EEPrefix[:])
	binary.BigEndian.PutUint64(aad[4:], seq)
	return nonce, aad
}

func (c *e2eeConn) maybeRekeyRxLocked() error {
	if c.rxSeq == 0 || c.rxSeq%webE2EERekeyInterval != 0 {
		return nil
	}
	nextKey, err := ratchetWebE2EEKey(c.rxKey)
	if err != nil {
		return err
	}
	nextAEAD, err := newWebE2EEAEAD(c.cipherName, nextKey)
	if err != nil {
		return err
	}
	c.rxKey = nextKey
	c.rxAEAD = nextAEAD
	return nil
}

func (c *e2eeConn) maybeRekeyTxLocked() error {
	if c.txSeq == 0 || c.txSeq%webE2EERekeyInterval != 0 {
		return nil
	}
	nextKey, err := ratchetWebE2EEKey(c.txKey)
	if err != nil {
		return err
	}
	nextAEAD, err := newWebE2EEAEAD(c.cipherName, nextKey)
	if err != nil {
		return err
	}
	c.txKey = nextKey
	c.txAEAD = nextAEAD
	return nil
}

func (c *e2eeConn) Read(p []byte) (int, error) {
	c.rxMu.Lock()
	defer c.rxMu.Unlock()
	for len(c.rxBuf) == 0 {
		rec, err := readLenFrame(c.Conn, webE2EEMaxRecordSize)
		if err != nil {
			return 0, err
		}
		if len(rec) < 12+c.rxAEAD.Overhead() || !bytes.Equal(rec[:4], webE2EEPrefix[:]) {
			return 0, errors.New("invalid WTE2 frame header")
		}
		seq := binary.BigEndian.Uint64(rec[4:12])
		if seq != c.rxSeq {
			return 0, fmt.Errorf("E2EE sequence mismatch: got %d want %d", seq, c.rxSeq)
		}
		if err := c.maybeRekeyRxLocked(); err != nil {
			return 0, err
		}
		nonce, aad := e2eeNonceAndAAD(seq)
		plain, err := c.rxAEAD.Open(nil, nonce[:], rec[12:], aad[:])
		if err != nil {
			return 0, fmt.Errorf("E2EE authentication failed: %w", err)
		}
		c.rxSeq++
		c.rxBuf = plain
	}
	n := copy(p, c.rxBuf)
	c.rxBuf = c.rxBuf[n:]
	return n, nil
}

func (c *e2eeConn) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	c.txMu.Lock()
	defer c.txMu.Unlock()

	if err := c.maybeRekeyTxLocked(); err != nil {
		return 0, err
	}
	seq := c.txSeq
	nonce, aad := e2eeNonceAndAAD(seq)
	ciphertext := c.txAEAD.Seal(nil, nonce[:], p, aad[:])

	rec := make([]byte, 4+12+len(ciphertext))
	binary.BigEndian.PutUint32(rec[:4], uint32(12+len(ciphertext)))
	copy(rec[4:8], webE2EEPrefix[:])
	binary.BigEndian.PutUint64(rec[8:16], seq)
	copy(rec[16:], ciphertext)

	if _, err := c.Conn.Write(rec); err != nil {
		return 0, err
	}
	c.txSeq++
	return len(p), nil
}
