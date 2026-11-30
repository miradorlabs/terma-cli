package selfupdate

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
)

const SignatureName = "checksums.txt.sig"

const maxSignature = 4096

var releaseKeys = []string{
	"cb6646bf0ec98128bcab6bd5a4b92d0ca4ade2d9e3f17e12e06e33725240667b",
}

var builtinKeys = func() []ed25519.PublicKey {
	var keys []ed25519.PublicKey
	for _, h := range releaseKeys {
		if k, err := ParseKey(h); err == nil {
			keys = append(keys, k)
		}
	}
	return keys
}()

var ErrUnsigned = errors.New("the release is not signed by a key this terma trusts; refusing to install")

func ParseKey(h string) (ed25519.PublicKey, error) {
	k, err := hex.DecodeString(h)
	if err != nil || len(k) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("release key %q: want %d hex bytes", h, ed25519.PublicKeySize)
	}
	return ed25519.PublicKey(k), nil
}

func message(tag string, data []byte) []byte {
	return append([]byte("terma release "+tag+"\n"), data...)
}

func Sign(priv ed25519.PrivateKey, tag string, data []byte) []byte {
	return []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(priv, message(tag, data))) + "\n")
}

func Verify(keys []ed25519.PublicKey, tag string, data, sig []byte) error {
	if len(sig) > maxSignature {
		return ErrUnsigned
	}
	msg := message(tag, data)
	for line := range bytes.Lines(sig) {
		raw, err := base64.StdEncoding.DecodeString(string(bytes.TrimSpace(line)))
		if err != nil || len(raw) != ed25519.SignatureSize {
			continue
		}
		for _, k := range keys {
			if ed25519.Verify(k, msg, raw) {
				return nil
			}
		}
	}
	return ErrUnsigned
}

func BuiltinKeys() []ed25519.PublicKey { return builtinKeys }

func (c *Client) keys() []ed25519.PublicKey {
	if c.ReleaseKeys != nil {
		return c.ReleaseKeys
	}
	return builtinKeys
}
