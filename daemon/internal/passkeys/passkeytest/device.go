// Package passkeytest is an authenticator in software, for tests: it makes
// a passkey and signs with it as a Mac or a phone does, and every part of
// an answer can be made wrong. Nothing but tests imports it.
package passkeytest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
)

// Device is one passkey on one device. Its answers are right until a field
// is changed. Synced is a passkey a person's other devices have too (iCloud
// Keychain), which is what Touch ID and Face ID make.
type Device struct {
	SiteID, Origin string
	Handle         []byte
	Synced         bool
	NoVerify       bool   // the person was there but not verified
	Count          uint32 // 0 is one that does not count, as synced ones do not

	id  []byte
	key *ecdsa.PrivateKey
}

// New is a device at a site, for the person an authenticator knows by
// handle.
func New(siteID, origin string) *Device {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	id := make([]byte, 20)
	_, _ = rand.Read(id)
	return &Device{SiteID: siteID, Origin: origin, Synced: true, id: id, key: key}
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// ID is the passkey's id as the daemon keeps it.
func (d *Device) ID() string { return b64(d.id) }

const (
	present  = 0x01
	verified = 0x04
	canSync  = 0x08
	synced   = 0x10
	hasKey   = 0x40
)

func (d *Device) authData(more byte) []byte {
	flags := more | present
	if !d.NoVerify {
		flags |= verified
	}
	if d.Synced {
		flags |= canSync | synced
	}
	site := sha256.Sum256([]byte(d.SiteID))
	out := append(site[:], flags)
	return binary.BigEndian.AppendUint32(out, d.Count)
}

func (d *Device) clientData(kind, challenge string) []byte {
	out, err := json.Marshal(map[string]any{"type": kind, "challenge": challenge, "origin": d.Origin, "crossOrigin": false})
	if err != nil {
		panic(err)
	}
	return out
}

// publicKey is the key in COSE's CBOR: {1: 2, 3: -7, -1: 1, -2: x, -3: y}.
func (d *Device) publicKey() []byte {
	point, err := d.key.PublicKey.Bytes() // 4, x, y
	if err != nil {
		panic(err)
	}
	out := append([]byte{0xa5, 0x01, 0x02, 0x03, 0x26, 0x20, 0x01, 0x21, 0x58, 0x20}, point[1:33]...)
	return append(append(out, 0x22, 0x58, 0x20), point[33:]...)
}

// Create answers a registration's challenge, as JSON.
func (d *Device) Create(challenge string) []byte {
	auth := append(d.authData(hasKey), make([]byte, 16)...) // no maker's id
	auth = binary.BigEndian.AppendUint16(auth, uint16(len(d.id)))
	auth = append(append(auth, d.id...), d.publicKey()...)
	// {"fmt": "none", "attStmt": {}, "authData": bytes}
	object := append([]byte("\xa3\x63fmt\x64none\x67attStmt\xa0\x68authData\x58"), byte(len(auth)))
	object = append(object, auth...)
	return d.answer(map[string]any{
		"clientDataJSON": b64(d.clientData("webauthn.create", challenge)), "attestationObject": b64(object), "transports": []string{"internal", "hybrid"},
	})
}

// Get answers an unlock's challenge, as JSON.
func (d *Device) Get(challenge string) []byte {
	auth, client := d.authData(0), d.clientData("webauthn.get", challenge)
	hash := sha256.Sum256(client)
	digest := sha256.Sum256(append(append([]byte{}, auth...), hash[:]...))
	sig, err := ecdsa.SignASN1(rand.Reader, d.key, digest[:])
	if err != nil {
		panic(err)
	}
	return d.answer(map[string]any{
		"clientDataJSON": b64(client), "authenticatorData": b64(auth), "signature": b64(sig), "userHandle": b64(d.Handle),
	})
}

func (d *Device) answer(response map[string]any) []byte {
	out, err := json.Marshal(map[string]any{"id": d.ID(), "rawId": d.ID(), "type": "public-key", "response": response})
	if err != nil {
		panic(err)
	}
	return out
}
