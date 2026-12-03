package e2e

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

type Signing struct {
	Format          string    `json:"format"`
	Authority       []string  `json:"authority,omitempty"`
	TeamID          string    `json:"team_id,omitempty"`
	Identifier      string    `json:"identifier,omitempty"`
	SignedAt        string    `json:"signed_at,omitempty"`
	HardenedRuntime bool      `json:"hardened_runtime,omitempty"`
	Certificate     *CertInfo `json:"certificate,omitempty"`
	Status          string    `json:"status"`
	Notarized       bool      `json:"notarized,omitempty"`
	Assessment      string    `json:"assessment,omitempty"`
	CheckedAt       time.Time `json:"checked_at"`
	Resigned        bool      `json:"resigned,omitempty"`
}

type CertInfo struct {
	Subject   string    `json:"subject"`
	Serial    string    `json:"serial"`
	SHA256    string    `json:"sha256"`
	NotBefore time.Time `json:"not_before"`
	NotAfter  time.Time `json:"not_after"`
}

func signingSidecar(path string) string { return path + ".signing.json" }

func machO(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var magic [4]byte
	if _, err := f.Read(magic[:]); err != nil {
		return false
	}
	switch hex.EncodeToString(magic[:]) {
	case "cffaedfe", "cefaedfe", "feedfacf", "feedface", "cafebabe", "bebafeca":
		return true
	}
	return false
}

func inspectSigning(path string) (*Signing, error) {
	if runtime.GOOS != "darwin" || !machO(path) && !isAppBundle(path) {
		return nil, nil
	}
	if _, err := exec.LookPath("codesign"); err != nil {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	s := &Signing{CheckedAt: time.Now().UTC()}
	out, err := exec.CommandContext(ctx, "codesign", "-dvvv", path).CombinedOutput()
	text := string(out)
	switch {
	case strings.Contains(text, "not signed at all"):
		s.Format, s.Status = "unsigned", "unsigned"
		return s, nil
	case err != nil:
		return nil, fmt.Errorf("codesign %s: %v: %s", path, err, text)
	}
	for line := range strings.SplitSeq(text, "\n") {
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		switch key {
		case "Authority":
			s.Authority = append(s.Authority, value)
		case "TeamIdentifier":
			if value != "not set" {
				s.TeamID = value
			}
		case "Identifier":
			s.Identifier = value
		case "Timestamp":
			s.SignedAt = value
		case "CodeDirectory v":
			s.HardenedRuntime = strings.Contains(value, "(runtime)") || strings.Contains(value, "runtime")
		case "Signature":
			if value == "adhoc" {
				s.Format = "adhoc"
			}
		}
	}
	switch {
	case s.Format == "adhoc":
	case len(s.Authority) > 0 && strings.HasPrefix(s.Authority[0], "Developer ID Application"):
		s.Format = "developer-id"
	default:
		s.Format = "other"
	}
	if s.Format != "adhoc" {
		s.Certificate = leafCertificate(ctx, path)
	}
	out, _ = exec.CommandContext(ctx, "spctl", "-a", "-vv", "-t", "exec", path).CombinedOutput()
	if strings.Contains(string(out), "does not seem to be an app") {
		out, _ = exec.CommandContext(ctx, "spctl", "-a", "-vv", "-t", "install", path).CombinedOutput()
	}
	s.Assessment = strings.TrimSpace(strings.ReplaceAll(string(out), path+": ", ""))
	switch a := s.Assessment; {
	case strings.Contains(a, "REVOKED"):
		s.Status = "revoked"
	case strings.Contains(a, "accepted"):
		s.Status = "valid"
		s.Notarized = strings.Contains(a, "Notarized")
	default:
		s.Status = "rejected"
	}
	return s, nil
}

func leafCertificate(ctx context.Context, path string) *CertInfo {
	dir, err := os.MkdirTemp("", "terma-cert")
	if err != nil {
		return nil
	}
	defer os.RemoveAll(dir)
	prefix := filepath.Join(dir, "cert")
	if err := exec.CommandContext(ctx, "codesign", "-d", "--extract-certificates="+prefix, path).Run(); err != nil {
		return nil
	}
	der, err := os.ReadFile(prefix + "0")
	if err != nil {
		return nil
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil
	}
	sum := sha256.Sum256(der)
	return &CertInfo{Subject: cert.Subject.CommonName, Serial: strings.ToUpper(cert.SerialNumber.Text(16)),
		SHA256: hex.EncodeToString(sum[:]), NotBefore: cert.NotBefore.UTC(), NotAfter: cert.NotAfter.UTC()}
}

func prepareDownload(check, path string) error {
	s, err := inspectSigning(check)
	if err != nil {
		return err
	}
	if s != nil && s.Status == "revoked" {
		bin, err := os.ReadFile(check)
		if err != nil {
			return err
		}
		if err := os.WriteFile(path, bin, 0o755); err != nil {
			return err
		}
		for _, args := range [][]string{{"--remove-signature", path}, {"-s", "-", path}} {
			if out, err := exec.Command("codesign", args...).CombinedOutput(); err != nil {
				os.Remove(path)
				return fmt.Errorf("re-sign %s: %v: %s", path, err, out)
			}
		}
		s.Resigned = true
		os.Remove(check)
	} else if err := os.Rename(check, path); err != nil {
		return err
	}
	if s == nil {
		return nil
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(signingSidecar(path), append(data, '\n'), 0o644)
}

func SigningOf(b Binary) (*Signing, error) {
	path, err := filepath.EvalSymlinks(b.Path)
	if err != nil {
		path = b.Path
	}
	data, err := os.ReadFile(signingSidecar(b.Path))
	if err == nil {
		var s Signing
		if err := json.Unmarshal(data, &s); err != nil {
			return nil, err
		}
		return &s, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if native := npmPlatformBinary(path); native != "" {
		path = native
	}
	return inspectSigning(path)
}

func RecordSigning(t *testing.T, b Binary) {
	t.Helper()
	s, err := SigningOf(b)
	if err != nil {
		t.Logf("signing of %s %s: %v", b.Harness, b.Version, err)
		return
	}
	if s != nil {
		RecordProbe(t, b, "signing", s)
	}
}

func writeBuild(path string, bin []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	check := path + ".download"
	if err := os.WriteFile(check, bin, 0o755); err != nil {
		return err
	}
	if err := prepareDownload(check, path); err != nil {
		os.Remove(check)
		os.Remove(path)
		return err
	}
	return nil
}
