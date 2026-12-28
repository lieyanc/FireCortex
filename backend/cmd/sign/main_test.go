package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestSignAndVerifyFiles(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)

	dir := t.TempDir()
	commit := "0123456789abcdef0123456789abcdef01234567"
	linuxSum := sha256.Sum256([]byte("linux-amd64"))
	darwinSum := sha256.Sum256([]byte("darwin-arm64"))
	linuxHex := hex.EncodeToString(linuxSum[:])
	darwinHex := hex.EncodeToString(darwinSum[:])

	manifestBytes, err := json.Marshal(map[string]any{
		"version":    "dev-0042-20261124-0123456",
		"commit":     commit,
		"build_time": "2026-11-24T00:00:00Z",
		"tag":        "dev-latest",
		"assets": map[string]string{
			"firecortex-linux-amd64":  linuxHex,
			"firecortex-darwin-arm64": darwinHex,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(dir, "version.json")
	sumsPath := filepath.Join(dir, "SHA256SUMS")
	sumsBody := linuxHex + "  firecortex-linux-amd64\n" + darwinHex + "  firecortex-darwin-arm64\n"
	if err := os.WriteFile(manifestPath, manifestBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sumsPath, []byte(sumsBody), 0o644); err != nil {
		t.Fatal(err)
	}

	// Unsigned verification passes only with -allow-unsigned.
	if err := runVerify([]string{manifestPath, sumsPath}, pubHex, true, "dev-latest", commit, "firecortex-linux-amd64,firecortex-darwin-arm64", false); err == nil {
		t.Fatal("expected unsigned release to fail strict verification")
	}
	if err := runVerify([]string{manifestPath, sumsPath}, pubHex, true, "dev-latest", commit, "firecortex-linux-amd64,firecortex-darwin-arm64", true); err != nil {
		t.Fatalf("expected unsigned release with -allow-unsigned to pass: %v", err)
	}
	if err := runVerify([]string{manifestPath, sumsPath}, "", true, "dev-latest", commit, "firecortex-linux-amd64,firecortex-darwin-arm64", true); err != nil {
		t.Fatalf("expected unsigned binding check without public key to pass: %v", err)
	}

	// Signed verification passes strictly.
	if err := signFile(priv, manifestPath); err != nil {
		t.Fatal(err)
	}
	if err := signFile(priv, sumsPath); err != nil {
		t.Fatal(err)
	}
	if err := runVerify([]string{manifestPath, sumsPath}, pubHex, true, "dev-latest", commit, "firecortex-linux-amd64,firecortex-darwin-arm64", false); err != nil {
		t.Fatalf("expected signed release to pass strict verification: %v", err)
	}

	// Tampered signature must fail even with -allow-unsigned.
	if err := os.WriteFile(sumsPath+".sig", []byte("AAAA\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := runVerify([]string{manifestPath, sumsPath}, pubHex, true, "dev-latest", commit, "firecortex-linux-amd64,firecortex-darwin-arm64", true); err == nil {
		t.Fatal("expected bad signature to fail even with -allow-unsigned")
	}
}

func TestValidateReleaseAndChecksumsBindingRejectsMismatches(t *testing.T) {
	commit := "abcdef0123456789abcdef0123456789abcdef01"
	digest := hex.EncodeToString(make([]byte, 32))

	stableManifest := []byte(`{"version":"0.5.0","commit":"` + commit + `","tag":"v0.5.0","assets":{"firecortex-linux-amd64":"` + digest + `"}}`)
	sums := []byte(digest + "  firecortex-linux-amd64\n")
	if err := validateReleaseBinding(stableManifest, "v0.5.0", commit); err != nil {
		t.Fatalf("valid stable manifest rejected: %v", err)
	}
	if err := validateChecksumsBinding(stableManifest, sums, []string{"firecortex-linux-amd64"}); err != nil {
		t.Fatalf("valid checksum binding rejected: %v", err)
	}
	if err := validateReleaseBinding(stableManifest, "v0.5.1", commit); err == nil {
		t.Fatal("mismatched stable tag accepted")
	}
	if err := validateChecksumsBinding(stableManifest, sums, []string{"firecortex-linux-amd64", "firecortex-linux-arm64"}); err == nil {
		t.Fatal("missing expected asset accepted")
	}
	badSums := []byte("ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff  firecortex-linux-amd64\n")
	if err := validateChecksumsBinding(stableManifest, badSums, []string{"firecortex-linux-amd64"}); err == nil {
		t.Fatal("mismatched digest between manifest and SHA256SUMS accepted")
	}
}
