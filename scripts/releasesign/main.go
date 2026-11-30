package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/selfupdate"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "releasesign:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: releasesign keygen <keyfile> | sign <tag> <file> <sigfile> | verify <tag> <file> <sigfile> [<public key hex>]")
	}
	switch args[0] {
	case "keygen":
		if len(args) != 2 {
			return errors.New("usage: releasesign keygen <keyfile>")
		}
		return keygen(args[1])
	case "sign":
		if len(args) != 4 {
			return errors.New("usage: releasesign sign <tag> <file> <sigfile>")
		}
		return sign(args[1], args[2], args[3])
	case "verify":
		if len(args) != 4 && len(args) != 5 {
			return errors.New("usage: releasesign verify <tag> <file> <sigfile> [<public key hex>]")
		}
		return verify(args[1:])
	}
	return fmt.Errorf("unknown command %q", args[0])
}

func keygen(path string) error {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintln(f, hex.EncodeToString(priv.Seed())); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	fmt.Printf("private key written to %s (the TERMA_SIGNING_KEY secret)\npublic key: %s\n", path, hex.EncodeToString(pub))
	return nil
}

func privateKeys() ([]ed25519.PrivateKey, error) {
	var keys []ed25519.PrivateKey
	for _, h := range strings.Fields(os.Getenv("TERMA_SIGNING_KEY")) {
		seed, err := hex.DecodeString(h)
		if err != nil || len(seed) != ed25519.SeedSize {
			return nil, errors.New("TERMA_SIGNING_KEY must hold the private key's 32-byte seed as hex (releasesign keygen), or several separated by whitespace")
		}
		keys = append(keys, ed25519.NewKeyFromSeed(seed))
	}
	if len(keys) == 0 {
		return nil, errors.New("TERMA_SIGNING_KEY is not set: the release cannot be signed, and terma would refuse to install it")
	}
	return keys, nil
}

func sign(tag, path, sigPath string) error {
	privs, err := privateKeys()
	if err != nil {
		return err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var sig []byte
	for _, priv := range privs {
		sig = append(sig, selfupdate.Sign(priv, tag, data)...)
	}
	return os.WriteFile(sigPath, sig, 0o644)
}

func verify(args []string) error {
	tag := args[0]
	data, err := os.ReadFile(args[1])
	if err != nil {
		return err
	}
	sig, err := os.ReadFile(args[2])
	if err != nil {
		return err
	}
	keys := selfupdate.BuiltinKeys()
	if len(args) == 4 {
		k, err := selfupdate.ParseKey(args[3])
		if err != nil {
			return err
		}
		keys = []ed25519.PublicKey{k}
	}
	if err := selfupdate.Verify(keys, tag, data, sig); err != nil {
		return err
	}
	fmt.Printf("%s: signed for %s\n", args[1], tag)
	return nil
}
