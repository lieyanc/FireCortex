// Command sign generates Ed25519 release signing keys, signs FireCortex release
// metadata files (version.json, SHA256SUMS), and verifies signatures together
// with manifest/checksum bindings before publishing.
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

func main() {
	generateKey := flag.Bool("genkey", false, "generate an Ed25519 signing seed and public key")
	printPublicKey := flag.Bool("pubkey", false, "derive the public key from UPDATE_SIGNING_KEY")
	verifyPublicKey := flag.String("verify-public-key", "", "verify FILE.sig for every FILE using this hex public key")
	verifyRelease := flag.Bool("verify-release", false, "verify VERSION_MANIFEST and SHA256SUMS bindings (and signatures when public key is configured)")
	expectedTag := flag.String("expected-tag", "", "require the manifest to match this release tag")
	expectedCommit := flag.String("expected-commit", "", "require the manifest commit to match this repository commit")
	expectedAssets := flag.String("expected-assets", "", "comma-separated list of asset names required in both manifest and SHA256SUMS")
	allowUnsigned := flag.Bool("allow-unsigned", false, "allow missing signature files while still checking manifest and checksum bindings")
	flag.Parse()

	modes := 0
	if *generateKey {
		modes++
	}
	if *printPublicKey {
		modes++
	}
	if *verifyPublicKey != "" || *verifyRelease {
		modes++
	}
	if modes > 1 {
		fatalf("choose only one of -genkey, -pubkey, or verification flags")
	}

	switch {
	case *generateKey:
		if flag.NArg() != 0 {
			fatalf("-genkey does not accept file arguments")
		}
		generate()
	case *printPublicKey:
		if flag.NArg() != 0 {
			fatalf("-pubkey does not accept file arguments")
		}
		privateKey, err := privateKeyFromEnvironment()
		if err != nil {
			fatalf("%v", err)
		}
		fmt.Println(hex.EncodeToString(privateKey.Public().(ed25519.PublicKey)))
	case *verifyPublicKey != "" || *verifyRelease:
		if err := runVerify(flag.Args(), *verifyPublicKey, *verifyRelease, *expectedTag, *expectedCommit, *expectedAssets, *allowUnsigned); err != nil {
			fatalf("%v", err)
		}
	default:
		if flag.NArg() == 0 {
			fatalf("signing requires at least one FILE argument")
		}
		privateKey, err := privateKeyFromEnvironment()
		if err != nil {
			fatalf("%v", err)
		}
		for _, path := range flag.Args() {
			if err := signFile(privateKey, path); err != nil {
				fatalf("%v", err)
			}
			fmt.Printf("signed %s\n", path)
		}
	}
}

func runVerify(args []string, publicKeyHex string, verifyRelease bool, expectedTag, expectedCommit, expectedAssets string, allowUnsigned bool) error {
	if len(args) == 0 {
		return errors.New("verification requires at least one FILE argument")
	}
	publicKeyHex = strings.TrimSpace(publicKeyHex)
	if publicKeyHex == "" && !allowUnsigned {
		return errors.New("-verify-public-key is required unless -allow-unsigned is set")
	}
	if publicKeyHex != "" {
		publicKey, err := decodePublicKey(publicKeyHex)
		if err != nil {
			return err
		}
		for _, path := range args {
			status, err := verifyFile(publicKey, path, allowUnsigned)
			if err != nil {
				return err
			}
			fmt.Println(status)
		}
	}
	if verifyRelease {
		if len(args) != 2 {
			return errors.New("-verify-release requires VERSION_MANIFEST and SHA256SUMS arguments")
		}
		if strings.TrimSpace(expectedTag) == "" {
			return errors.New("-verify-release requires -expected-tag")
		}
		manifest, err := os.ReadFile(args[0])
		if err != nil {
			return fmt.Errorf("read %s: %w", args[0], err)
		}
		sums, err := os.ReadFile(args[1])
		if err != nil {
			return fmt.Errorf("read %s: %w", args[1], err)
		}
		if err := validateReleaseBinding(manifest, expectedTag, expectedCommit); err != nil {
			return fmt.Errorf("verify release metadata binding: %w", err)
		}
		assets := splitAssets(expectedAssets)
		if err := validateChecksumsBinding(manifest, sums, assets); err != nil {
			return fmt.Errorf("verify release asset binding: %w", err)
		}
		fmt.Printf("verified manifest and SHA256SUMS binding for tag %s\n", expectedTag)
	}
	return nil
}

func validateReleaseBinding(manifestBody []byte, expectedTag, expectedCommit string) error {
	var manifest struct {
		Version string `json:"version"`
		Commit  string `json:"commit"`
		Tag     string `json:"tag"`
	}
	if err := json.Unmarshal(manifestBody, &manifest); err != nil {
		return fmt.Errorf("decode manifest: %w", err)
	}
	expectedTag = strings.TrimSpace(expectedTag)
	if manifest.Tag != expectedTag {
		return fmt.Errorf("manifest tag %q does not match expected tag %q", manifest.Tag, expectedTag)
	}
	manifestCommit := fullCommit(manifest.Commit)
	if manifestCommit == "" {
		return fmt.Errorf("manifest commit %q must be a full hexadecimal Git commit", manifest.Commit)
	}
	if trimmedExpected := strings.TrimSpace(expectedCommit); trimmedExpected != "" {
		wantCommit := fullCommit(trimmedExpected)
		if wantCommit == "" {
			return fmt.Errorf("expected commit %q must be a full hexadecimal Git commit", expectedCommit)
		}
		if manifestCommit != wantCommit {
			return fmt.Errorf("manifest commit %q does not match expected commit %q", manifest.Commit, wantCommit)
		}
	}

	if expectedTag == "dev-latest" || expectedTag == "dev" {
		_, versionCommit, ok := parseDevVersion(manifest.Version)
		if !ok {
			return fmt.Errorf("development manifest has invalid version %q", manifest.Version)
		}
		if manifestCommit[:7] != versionCommit {
			return fmt.Errorf("development manifest commit %q does not match version %q", manifest.Commit, manifest.Version)
		}
		return nil
	}

	if !isCanonicalStableTag(expectedTag) {
		return fmt.Errorf("stable release tag %q must be canonical vMAJOR.MINOR.PATCH", expectedTag)
	}
	wantVersion := strings.TrimPrefix(expectedTag, "v")
	if manifest.Version != wantVersion && manifest.Version != expectedTag {
		return fmt.Errorf("stable manifest version %q does not match release tag %q", manifest.Version, expectedTag)
	}
	return nil
}

func validateChecksumsBinding(manifestBody, sumsBody []byte, expectedAssets []string) error {
	var manifest struct {
		Assets map[string]string `json:"assets"`
	}
	if err := json.Unmarshal(manifestBody, &manifest); err != nil {
		return fmt.Errorf("decode manifest: %w", err)
	}
	if len(manifest.Assets) == 0 {
		return errors.New("manifest assets map is empty")
	}

	sumsMap, err := parseSHA256SUMS(sumsBody)
	if err != nil {
		return err
	}
	if len(sumsMap) != len(manifest.Assets) {
		return fmt.Errorf("SHA256SUMS entry count (%d) does not match manifest assets (%d)", len(sumsMap), len(manifest.Assets))
	}
	for name, digest := range manifest.Assets {
		if len(digest) != sha256.Size*2 || !isHex(digest) {
			return fmt.Errorf("manifest digest for %q is invalid", name)
		}
		sumDigest, ok := sumsMap[name]
		if !ok {
			return fmt.Errorf("SHA256SUMS is missing manifest asset %q", name)
		}
		if !strings.EqualFold(digest, sumDigest) {
			return fmt.Errorf("SHA256SUMS digest for %q does not match manifest", name)
		}
	}
	for _, asset := range expectedAssets {
		if _, ok := manifest.Assets[asset]; !ok {
			return fmt.Errorf("manifest does not contain expected asset %q", asset)
		}
		if _, ok := sumsMap[asset]; !ok {
			return fmt.Errorf("SHA256SUMS does not contain expected asset %q", asset)
		}
	}
	return nil
}

func parseSHA256SUMS(body []byte) (map[string]string, error) {
	result := make(map[string]string)
	for _, rawLine := range strings.Split(string(body), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			return nil, fmt.Errorf("invalid SHA256SUMS line %q", line)
		}
		digest := fields[0]
		if len(digest) != sha256.Size*2 || !isHex(digest) {
			return nil, fmt.Errorf("invalid sha256 digest in SHA256SUMS: %q", digest)
		}
		name := strings.TrimPrefix(fields[1], "*")
		if name == "" || strings.Contains(name, "/") || strings.Contains(name, "\\") {
			return nil, fmt.Errorf("invalid asset name in SHA256SUMS: %q", fields[1])
		}
		if _, dup := result[name]; dup {
			return nil, fmt.Errorf("duplicate SHA256SUMS entry for %q", name)
		}
		result[name] = strings.ToLower(digest)
	}
	if len(result) == 0 {
		return nil, errors.New("SHA256SUMS contains no entries")
	}
	return result, nil
}

func splitAssets(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func parseDevVersion(value string) (int, string, bool) {
	parts := strings.Split(strings.TrimSpace(value), "-")
	if len(parts) != 4 || parts[0] != "dev" || len(parts[1]) < 4 || !isDecimal(parts[1]) {
		return 0, "", false
	}
	runNumber, err := strconv.Atoi(parts[1])
	if err != nil || runNumber <= 0 || len(parts[2]) != 8 {
		return 0, "", false
	}
	if _, err := time.Parse("20060102", parts[2]); err != nil {
		return 0, "", false
	}
	commit := shortCommit(parts[3])
	if commit == "" {
		return 0, "", false
	}
	return runNumber, commit, true
}

func isCanonicalStableTag(value string) bool {
	if !strings.HasPrefix(value, "v") {
		return false
	}
	parts := strings.Split(strings.TrimPrefix(value, "v"), ".")
	if len(parts) != 3 {
		return false
	}
	for _, part := range parts {
		if part == "" || !isDecimal(part) || (len(part) > 1 && part[0] == '0') {
			return false
		}
	}
	return true
}

func shortCommit(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if len(value) != 7 || !isHex(value) {
		return ""
	}
	return value
}

func fullCommit(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if (len(value) != 40 && len(value) != 64) || !isHex(value) {
		return ""
	}
	return value
}

func isDecimal(value string) bool {
	for _, char := range value {
		if char < '0' || char > '9' {
			return false
		}
	}
	return value != ""
}

func isHex(value string) bool {
	for _, char := range value {
		if !((char >= '0' && char <= '9') || (char >= 'a' && char <= 'f') || (char >= 'A' && char <= 'F')) {
			return false
		}
	}
	return value != ""
}

func generate() {
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		fatalf("generate key: %v", err)
	}
	seed := privateKey.Seed()
	fmt.Printf("UPDATE_SIGNING_KEY=%s\n", hex.EncodeToString(seed))
	fmt.Printf("UPDATE_SIGNING_PUBLIC_KEY=%s\n", hex.EncodeToString(publicKey))
}

func privateKeyFromEnvironment() (ed25519.PrivateKey, error) {
	seedHex := strings.TrimSpace(os.Getenv("UPDATE_SIGNING_KEY"))
	if seedHex == "" {
		return nil, errors.New("UPDATE_SIGNING_KEY is not set")
	}
	seed, err := hex.DecodeString(seedHex)
	if err != nil {
		return nil, fmt.Errorf("decode UPDATE_SIGNING_KEY: %w", err)
	}
	if len(seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("UPDATE_SIGNING_KEY must be exactly %d bytes encoded as hex", ed25519.SeedSize)
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

func decodePublicKey(value string) (ed25519.PublicKey, error) {
	raw, err := hex.DecodeString(strings.TrimSpace(value))
	if err != nil {
		return nil, fmt.Errorf("decode public key: %w", err)
	}
	if len(raw) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("public key must be exactly %d bytes encoded as hex", ed25519.PublicKeySize)
	}
	return ed25519.PublicKey(raw), nil
}

func signFile(privateKey ed25519.PrivateKey, path string) error {
	message, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	signature := ed25519.Sign(privateKey, message)
	encoded := base64.StdEncoding.EncodeToString(signature) + "\n"
	if err := os.WriteFile(path+".sig", []byte(encoded), 0o644); err != nil {
		return fmt.Errorf("write %s.sig: %w", path, err)
	}
	return nil
}

func verifyFile(publicKey ed25519.PublicKey, path string, allowUnsigned bool) (string, error) {
	message, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	encoded, err := os.ReadFile(path + ".sig")
	if allowUnsigned && errors.Is(err, os.ErrNotExist) {
		return fmt.Sprintf("unsigned %s; using manifest and SHA-256 verification", path), nil
	}
	if err != nil {
		return "", fmt.Errorf("read %s.sig: %w", path, err)
	}
	signature, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(encoded)))
	if err != nil {
		return "", fmt.Errorf("decode %s.sig: %w", path, err)
	}
	if len(signature) != ed25519.SignatureSize || !ed25519.Verify(publicKey, message, signature) {
		return "", fmt.Errorf("signature verification failed for %s", path)
	}
	return fmt.Sprintf("verified %s", path), nil
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "sign: "+format+"\n", args...)
	os.Exit(1)
}
