package mcpauth

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

func generateTestEd25519Key(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey, string, string) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate ed25519 key: %v", err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatalf("marshal pkcs8 key: %v", err)
	}
	pemText := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	seedB64 := base64.StdEncoding.EncodeToString(priv.Seed())
	return pub, priv, pemText, seedB64
}

func TestSignAndVerifyUserAssertionJWTEdDSAAndJWKS(t *testing.T) {
	pub, priv, pemKey, seedB64 := generateTestEd25519Key(t)
	escapedPEM := strings.ReplaceAll(strings.TrimSpace(pemKey), "\n", `\n`)
	fullKeyB64 := base64.RawURLEncoding.EncodeToString(priv)

	for _, tc := range []struct {
		name string
		key  string
	}{
		{name: "pkcs8 pem", key: pemKey},
		{name: "escaped pem", key: escapedPEM},
		{name: "base64 seed", key: seedB64},
		{name: "base64url full key", key: fullKeyB64},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Unix(1765010000, 0)
			token, err := SignUserAssertionJWT(AssertionSignerConfig{
				Ed25519PrivateKey: tc.key,
				SharedSecret:      "fallback-hmac-secret",
				TTL:               60 * time.Second,
			}, UserAssertionClaims{
				Audience:       "https://campus-mcp.internal",
				IssuedAt:       now.Unix(),
				JTI:            "req_01JTEST",
				UserID:         1024,
				Role:           "user",
				Identities:     []UserAssertionIdentity{{Provider: "campus-oidc", Subject: "2023001234"}},
				ConversationID: 8842,
				RequestID:      "req_01JTEST",
			})
			if err != nil {
				t.Fatalf("SignUserAssertionJWT failed: %v", err)
			}

			parts := strings.Split(token, ".")
			if len(parts) != 3 {
				t.Fatalf("expected 3 JWT segments, got %d", len(parts))
			}
			headerRaw, err := base64.RawURLEncoding.DecodeString(parts[0])
			if err != nil {
				t.Fatalf("decode header: %v", err)
			}
			var header map[string]any
			if err := json.Unmarshal(headerRaw, &header); err != nil {
				t.Fatalf("unmarshal header: %v", err)
			}
			if header["alg"] != AssertionAlgorithmEdDSA || header["typ"] != "JWT" {
				t.Fatalf("unexpected header: %#v", header)
			}
			kid, _ := header["kid"].(string)
			if kid == "" {
				t.Fatalf("expected kid header for EdDSA token, got %#v", header)
			}

			payloadRaw, err := base64.RawURLEncoding.DecodeString(parts[1])
			if err != nil {
				t.Fatalf("decode payload: %v", err)
			}
			var rawClaims map[string]any
			if err := json.Unmarshal(payloadRaw, &rawClaims); err != nil {
				t.Fatalf("unmarshal payload: %v", err)
			}
			if rawClaims["iss"] != "firecortex" {
				t.Fatalf("unexpected iss: %#v", rawClaims["iss"])
			}
			if aud, ok := rawClaims["aud"].(string); !ok || aud != "https://campus-mcp.internal" {
				t.Fatalf("expected string aud claim, got %T %#v", rawClaims["aud"], rawClaims["aud"])
			}
			if rawClaims["iat"] != float64(1765010000) || rawClaims["exp"] != float64(1765010060) {
				t.Fatalf("unexpected iat/exp: iat=%v exp=%v", rawClaims["iat"], rawClaims["exp"])
			}

			jwks, err := PublicJWKS(tc.key)
			if err != nil {
				t.Fatalf("PublicJWKS failed: %v", err)
			}
			if len(jwks.Keys) != 1 {
				t.Fatalf("expected 1 JWK, got %#v", jwks.Keys)
			}
			if jwks.Keys[0].Kty != "OKP" || jwks.Keys[0].Crv != "Ed25519" || jwks.Keys[0].Alg != "EdDSA" || jwks.Keys[0].Use != "sig" || jwks.Keys[0].Kid != kid {
				t.Fatalf("unexpected JWK entry: %#v", jwks.Keys[0])
			}

			verified, err := VerifyUserAssertionJWT(token, AssertionVerifyOptions{
				JWKS:             &jwks,
				ExpectedAudience: "https://campus-mcp.internal",
				Now:              now.Add(10 * time.Second),
			})
			if err != nil {
				t.Fatalf("VerifyUserAssertionJWT via JWKS failed: %v", err)
			}
			if verified.UserID != 1024 || verified.Role != "user" || verified.ConversationID != 8842 || verified.RequestID != "req_01JTEST" || verified.JTI != "req_01JTEST" {
				t.Fatalf("unexpected verified claims: %#v", verified)
			}
			if len(verified.Identities) != 1 || verified.Identities[0].Provider != "campus-oidc" || verified.Identities[0].Subject != "2023001234" {
				t.Fatalf("unexpected identities: %#v", verified.Identities)
			}

			// Verify also works with explicit public key map.
			if _, err := VerifyUserAssertionJWT(token, AssertionVerifyOptions{
				PublicKeys:       map[string]ed25519.PublicKey{kid: pub},
				ExpectedAudience: "https://campus-mcp.internal",
				Now:              now.Add(10 * time.Second),
			}); err != nil {
				t.Fatalf("VerifyUserAssertionJWT via PublicKeys failed: %v", err)
			}

			// EdDSA token must be rejected when verifier only has HS256 secret (algorithm confusion defense).
			if _, err := VerifyUserAssertionJWT(token, AssertionVerifyOptions{
				SharedSecret:     "fallback-hmac-secret",
				ExpectedAudience: "https://campus-mcp.internal",
				Now:              now.Add(10 * time.Second),
			}); err == nil {
				t.Fatal("expected EdDSA token to be rejected without Ed25519 verification key")
			}
		})
	}
}

func TestSignAndVerifyUserAssertionJWTHS256FallbackAndExplicitMode(t *testing.T) {
	_, _, pemKey, _ := generateTestEd25519Key(t)
	now := time.Unix(1765010000, 0)

	for _, tc := range []struct {
		name string
		cfg  AssertionSignerConfig
	}{
		{
			name: "fallback when ed25519 unconfigured",
			cfg: AssertionSignerConfig{
				SharedSecret: "shared-hmac-secret",
			},
		},
		{
			name: "explicit hs256 mode with ed25519 also present",
			cfg: AssertionSignerConfig{
				Ed25519PrivateKey: pemKey,
				SharedSecret:      "shared-hmac-secret",
				Algorithm:         AssertionAlgorithmHS256,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			token, err := SignUserAssertionJWT(tc.cfg, UserAssertionClaims{
				Audience:  "https://internal-mcp.local",
				IssuedAt:  now.Unix(),
				JTI:       "jti-hs256",
				UserID:    77,
				Role:      "admin",
				RequestID: "req-hs256",
			})
			if err != nil {
				t.Fatalf("SignUserAssertionJWT failed: %v", err)
			}

			parts := strings.Split(token, ".")
			payloadRaw, err := base64.RawURLEncoding.DecodeString(parts[1])
			if err != nil {
				t.Fatalf("decode payload: %v", err)
			}
			if !strings.Contains(string(payloadRaw), `"identities":[]`) {
				t.Fatalf("expected empty identities array in payload, got %s", payloadRaw)
			}

			claims, err := VerifyUserAssertionJWT(token, AssertionVerifyOptions{
				SharedSecret:     "shared-hmac-secret",
				ExpectedAudience: "https://internal-mcp.local",
				Now:              now.Add(30 * time.Second),
			})
			if err != nil {
				t.Fatalf("VerifyUserAssertionJWT failed: %v", err)
			}
			if claims.UserID != 77 || claims.Role != "admin" || len(claims.Identities) != 0 {
				t.Fatalf("unexpected claims: %#v", claims)
			}

			if _, err := VerifyUserAssertionJWT(token, AssertionVerifyOptions{
				SharedSecret:     "wrong-secret",
				ExpectedAudience: "https://internal-mcp.local",
				Now:              now.Add(30 * time.Second),
			}); err == nil {
				t.Fatal("expected verification failure for wrong HS256 secret")
			}
		})
	}
}

func TestPublicJWKSEmptyWhenUnconfigured(t *testing.T) {
	jwks, err := PublicJWKS("")
	if err != nil {
		t.Fatalf("PublicJWKS(\"\") error = %v", err)
	}
	raw, err := json.Marshal(jwks)
	if err != nil {
		t.Fatalf("marshal JWKS: %v", err)
	}
	if string(raw) != `{"keys":[]}` {
		t.Fatalf("expected empty JWKS JSON {\"keys\":[]}, got %s", raw)
	}
}

func TestSignUserAssertionJWTFailsClosed(t *testing.T) {
	_, err := SignUserAssertionJWT(AssertionSignerConfig{}, UserAssertionClaims{
		Audience: "https://mcp.internal",
		UserID:   1,
	})
	if !errors.Is(err, ErrAssertionSigningKeyMissing) {
		t.Fatalf("expected ErrAssertionSigningKeyMissing, got %v", err)
	}

	// Invalid Ed25519 key must NOT silently downgrade to HS256.
	_, err = SignUserAssertionJWT(AssertionSignerConfig{
		Ed25519PrivateKey: "not-a-valid-key",
		SharedSecret:      "shared-secret",
	}, UserAssertionClaims{
		Audience: "https://mcp.internal",
		UserID:   1,
	})
	if !errors.Is(err, ErrInvalidEd25519PrivateKey) {
		t.Fatalf("expected ErrInvalidEd25519PrivateKey without HS256 downgrade, got %v", err)
	}
}

func TestVerifyUserAssertionJWTRejectsTamperedExpiredWrongAudWrongIssuerWrongKey(t *testing.T) {
	_, _, pemKeyA, _ := generateTestEd25519Key(t)
	_, _, pemKeyB, _ := generateTestEd25519Key(t)
	jwksA, err := PublicJWKS(pemKeyA)
	if err != nil {
		t.Fatalf("PublicJWKS A: %v", err)
	}
	jwksB, err := PublicJWKS(pemKeyB)
	if err != nil {
		t.Fatalf("PublicJWKS B: %v", err)
	}

	now := time.Unix(1765010000, 0)
	token, err := SignUserAssertionJWT(AssertionSignerConfig{
		Ed25519PrivateKey: pemKeyA,
		TTL:               60 * time.Second,
	}, UserAssertionClaims{
		Audience: "https://mcp-a.internal",
		IssuedAt: now.Unix(),
		JTI:      "jti-1",
		UserID:   10,
		Role:     "user",
	})
	if err != nil {
		t.Fatalf("sign: %v", err)
	}

	// Expired at exact exp and after exp.
	if _, err := VerifyUserAssertionJWT(token, AssertionVerifyOptions{
		JWKS:             &jwksA,
		ExpectedAudience: "https://mcp-a.internal",
		Now:              now.Add(60 * time.Second),
	}); err == nil {
		t.Fatal("expected expired token at exact exp to be rejected")
	}

	// Wrong audience.
	if _, err := VerifyUserAssertionJWT(token, AssertionVerifyOptions{
		JWKS:             &jwksA,
		ExpectedAudience: "https://mcp-b.internal",
		Now:              now.Add(10 * time.Second),
	}); err == nil {
		t.Fatal("expected audience mismatch to be rejected")
	}

	// Wrong issuer.
	if _, err := VerifyUserAssertionJWT(token, AssertionVerifyOptions{
		JWKS:             &jwksA,
		ExpectedIssuer:   "other-issuer",
		ExpectedAudience: "https://mcp-a.internal",
		Now:              now.Add(10 * time.Second),
	}); err == nil {
		t.Fatal("expected issuer mismatch to be rejected")
	}

	// Wrong key (different JWKS).
	if _, err := VerifyUserAssertionJWT(token, AssertionVerifyOptions{
		JWKS:             &jwksB,
		ExpectedAudience: "https://mcp-a.internal",
		Now:              now.Add(10 * time.Second),
	}); err == nil {
		t.Fatal("expected wrong JWKS key to be rejected")
	}

	// Tampered payload.
	parts := strings.Split(token, ".")
	tamperedPayload := base64.RawURLEncoding.EncodeToString([]byte(`{"iss":"firecortex","aud":"https://mcp-a.internal","iat":1765010000,"exp":1765010060,"jti":"jti-1","user_id":999,"role":"superadmin","identities":[]}`))
	tampered := parts[0] + "." + tamperedPayload + "." + parts[2]
	if _, err := VerifyUserAssertionJWT(tampered, AssertionVerifyOptions{
		JWKS:             &jwksA,
		ExpectedAudience: "https://mcp-a.internal",
		Now:              now.Add(10 * time.Second),
	}); err == nil {
		t.Fatal("expected tampered token to be rejected")
	}

	// alg: none attack.
	noneHeader := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
	noneToken := noneHeader + "." + parts[1] + "."
	if _, err := VerifyUserAssertionJWT(noneToken, AssertionVerifyOptions{
		JWKS:             &jwksA,
		SharedSecret:     "secret",
		ExpectedAudience: "https://mcp-a.internal",
		Now:              now.Add(10 * time.Second),
	}); err == nil {
		t.Fatal("expected alg=none token to be rejected")
	}
}

func TestResolveAssertionAudience(t *testing.T) {
	tests := []struct {
		name       string
		configured string
		baseURL    string
		want       string
		wantErr    bool
	}{
		{
			name:       "explicit audience wins",
			configured: "urn:campus:mcp",
			baseURL:    "https://campus-mcp.internal/mcp",
			want:       "urn:campus:mcp",
		},
		{
			name:    "default origin strips path and query",
			baseURL: "https://CAMPUS-MCP.internal/v1/mcp?mode=stream",
			want:    "https://campus-mcp.internal",
		},
		{
			name:    "default origin preserves non-default port",
			baseURL: "http://mcp.internal:8080/mcp",
			want:    "http://mcp.internal:8080",
		},
		{
			name:    "default origin normalizes default https port",
			baseURL: "https://mcp.internal:443/mcp",
			want:    "https://mcp.internal",
		},
		{
			name:    "default origin handles ipv6 with port",
			baseURL: "http://[::1]:9000/mcp",
			want:    "http://[::1]:9000",
		},
		{
			name:    "default origin handles ipv6 without port",
			baseURL: "https://[::1]/mcp",
			want:    "https://[::1]",
		},
		{
			name:    "invalid url fails",
			baseURL: "/relative/mcp",
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ResolveAssertionAudience(tc.configured, tc.baseURL)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %q", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ResolveAssertionAudience error = %v", err)
			}
			if got != tc.want {
				t.Fatalf("ResolveAssertionAudience = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestValidateEd25519PrivateKey(t *testing.T) {
	_, priv, pemKey, seedB64 := generateTestEd25519Key(t)
	if err := ValidateEd25519PrivateKey(""); err != nil {
		t.Fatalf("empty key should be allowed: %v", err)
	}
	if err := ValidateEd25519PrivateKey(pemKey); err != nil {
		t.Fatalf("valid PEM key rejected: %v", err)
	}
	if err := ValidateEd25519PrivateKey(seedB64); err != nil {
		t.Fatalf("valid base64 seed rejected: %v", err)
	}
	corrupted := append([]byte(nil), priv...)
	corrupted[len(corrupted)-1] ^= 0xff
	if err := ValidateEd25519PrivateKey(base64.StdEncoding.EncodeToString(corrupted)); err == nil {
		t.Fatal("expected corrupted 64-byte Ed25519 key to be rejected")
	}
	if err := ValidateEd25519PrivateKey("not-base64!!!"); err == nil {
		t.Fatal("expected invalid key string to be rejected")
	}
}

func TestVerifyUserAssertionJWTRejectsMissingIATOrAudAndFiltersJWKSUseAndAlg(t *testing.T) {
	_, priv, pemKey, _ := generateTestEd25519Key(t)
	jwks, err := PublicJWKS(pemKey)
	if err != nil {
		t.Fatalf("PublicJWKS: %v", err)
	}
	now := time.Unix(1765010000, 0)

	// Missing iat (omitted / 0) must be rejected even with valid signature.
	noIATToken := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"iss":     DefaultAssertionIssuer,
		"aud":     "https://campus-mcp.internal",
		"exp":     now.Add(time.Minute).Unix(),
		"jti":     "jti-no-iat",
		"user_id": 10,
		"role":    "user",
	})
	noIATSigned, err := noIATToken.SignedString([]byte("secret"))
	if err != nil {
		t.Fatalf("sign no-iat token: %v", err)
	}
	if _, err := VerifyUserAssertionJWT(noIATSigned, AssertionVerifyOptions{
		SharedSecret: "secret",
		Now:          now,
	}); err == nil {
		t.Fatal("expected token without iat claim to be rejected")
	}

	// Missing aud must be rejected even when ExpectedAudience is empty.
	noAudToken := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"iss":     DefaultAssertionIssuer,
		"iat":     now.Unix(),
		"exp":     now.Add(time.Minute).Unix(),
		"jti":     "jti-no-aud",
		"user_id": 10,
		"role":    "user",
	})
	noAudSigned, err := noAudToken.SignedString([]byte("secret"))
	if err != nil {
		t.Fatalf("sign no-aud token: %v", err)
	}
	if _, err := VerifyUserAssertionJWT(noAudSigned, AssertionVerifyOptions{
		SharedSecret: "secret",
		Now:          now,
	}); err == nil {
		t.Fatal("expected token without aud claim to be rejected")
	}

	// JWK filtering per RFC 7517: skip non-sig use or non-EdDSA alg entries.
	validEdToken, err := SignUserAssertionJWT(AssertionSignerConfig{
		Ed25519PrivateKey: pemKey,
	}, UserAssertionClaims{
		Audience: "https://campus-mcp.internal",
		IssuedAt: now.Unix(),
		JTI:      "jti-jwk-filter",
		UserID:   10,
		Role:     "user",
	})
	if err != nil {
		t.Fatalf("sign valid EdDSA token: %v", err)
	}

	encKey := jwks.Keys[0]
	encKey.Use = "enc"
	if _, err := VerifyUserAssertionJWT(validEdToken, AssertionVerifyOptions{
		JWKS: &JWKS{Keys: []JWK{encKey}},
		Now:  now,
	}); err == nil {
		t.Fatal("expected JWK with use=enc to be ignored during verification")
	}

	wrongAlgKey := jwks.Keys[0]
	wrongAlgKey.Alg = "RS256"
	if _, err := VerifyUserAssertionJWT(validEdToken, AssertionVerifyOptions{
		JWKS: &JWKS{Keys: []JWK{wrongAlgKey}},
		Now:  now,
	}); err == nil {
		t.Fatal("expected JWK with alg=RS256 to be ignored during verification")
	}

	// Omitted use and alg on a valid OKP Ed25519 JWK remains accepted.
	minimalKey := jwks.Keys[0]
	minimalKey.Use = ""
	minimalKey.Alg = ""
	if _, err := VerifyUserAssertionJWT(validEdToken, AssertionVerifyOptions{
		JWKS: &JWKS{Keys: []JWK{minimalKey}},
		Now:  now,
	}); err != nil {
		t.Fatalf("expected valid OKP Ed25519 JWK with omitted use/alg to verify, got %v", err)
	}

	// Sanity-check key matches private key used above.
	if len(priv) != ed25519.PrivateKeySize {
		t.Fatal("unexpected key length")
	}
}
