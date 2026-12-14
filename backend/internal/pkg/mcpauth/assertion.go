package mcpauth

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const (
	// AssertionHeaderName 是 signed_jwt 用户身份断言的 HTTP 请求头名。
	AssertionHeaderName = "X-FireCortex-User-Assertion"
	// DefaultAssertionIssuer 是用户身份断言 JWT 的默认签发者标识。
	DefaultAssertionIssuer = "firecortex"
	// DefaultAssertionTTLSeconds 是用户身份断言 JWT 的默认有效期（秒）。
	DefaultAssertionTTLSeconds = 60
	// DefaultAssertionTTL 是用户身份断言 JWT 的默认有效期。
	DefaultAssertionTTL = DefaultAssertionTTLSeconds * time.Second

	// AssertionAlgorithmEdDSA 表示使用 Ed25519 非对称签名。
	AssertionAlgorithmEdDSA = "EdDSA"
	// AssertionAlgorithmHS256 表示使用 HMAC-SHA256 对称签名。
	AssertionAlgorithmHS256 = "HS256"
)

var (
	// ErrAssertionSigningKeyMissing 表示未配置任何可用于 signed_jwt 的签名密钥。
	ErrAssertionSigningKeyMissing = errors.New("mcp user assertion signing key is not configured")
	// ErrInvalidEd25519PrivateKey 表示配置的 Ed25519 私钥格式非法。
	ErrInvalidEd25519PrivateKey = errors.New("invalid ed25519 private key")
)

// UserAssertionIdentity 表示透传给受信任 MCP 服务端的单个外部身份绑定。
type UserAssertionIdentity struct {
	Provider string `json:"provider"`
	Subject  string `json:"subject"`
}

// UserAssertionClaims 描述 signed_jwt 模式下 X-FireCortex-User-Assertion 的标准 JWT 载荷。
type UserAssertionClaims struct {
	Issuer         string                  `json:"iss"`
	Audience       string                  `json:"aud"`
	IssuedAt       int64                   `json:"iat"`
	ExpiresAt      int64                   `json:"exp"`
	JTI            string                  `json:"jti"`
	UserID         uint                    `json:"user_id"`
	Role           string                  `json:"role"`
	Identities     []UserAssertionIdentity `json:"identities"`
	ConversationID uint                    `json:"conversation_id,omitempty"`
	RequestID      string                  `json:"request_id,omitempty"`
}

// GetExpirationTime 实现 jwt.Claims，返回令牌过期时间。
func (c UserAssertionClaims) GetExpirationTime() (*jwt.NumericDate, error) {
	if c.ExpiresAt <= 0 {
		return nil, nil
	}
	return jwt.NewNumericDate(time.Unix(c.ExpiresAt, 0)), nil
}

// GetIssuedAt 实现 jwt.Claims，返回令牌签发时间。
func (c UserAssertionClaims) GetIssuedAt() (*jwt.NumericDate, error) {
	if c.IssuedAt <= 0 {
		return nil, nil
	}
	return jwt.NewNumericDate(time.Unix(c.IssuedAt, 0)), nil
}

// GetNotBefore 实现 jwt.Claims；用户断言为短时令牌，不使用 nbf。
func (c UserAssertionClaims) GetNotBefore() (*jwt.NumericDate, error) {
	return nil, nil
}

// GetIssuer 实现 jwt.Claims，返回签发者标识。
func (c UserAssertionClaims) GetIssuer() (string, error) {
	return c.Issuer, nil
}

// GetSubject 实现 jwt.Claims；用户标识放在结构化 user_id 与 identities 中。
func (c UserAssertionClaims) GetSubject() (string, error) {
	return "", nil
}

// GetAudience 实现 jwt.Claims，返回目标受众列表。
func (c UserAssertionClaims) GetAudience() (jwt.ClaimStrings, error) {
	if strings.TrimSpace(c.Audience) == "" {
		return nil, nil
	}
	return jwt.ClaimStrings{c.Audience}, nil
}

// AssertionSignerConfig 配置 signed_jwt 用户身份断言的签名算法与密钥。
// Algorithm 为空时优先使用 Ed25519PrivateKey (EdDSA)，未配置时回退至 SharedSecret (HS256)。
type AssertionSignerConfig struct {
	Ed25519PrivateKey string
	SharedSecret      string
	Algorithm         string
	Issuer            string
	TTL               time.Duration
}

// AssertionVerifyOptions 配置 X-FireCortex-User-Assertion JWT 的验签参数。
type AssertionVerifyOptions struct {
	// PublicKeys 为按 kid 索引的 Ed25519 公钥表（可选；若传入 JWKS 也会一并合并）。
	PublicKeys map[string]ed25519.PublicKey
	// JWKS 允许直接传入 PublicJWKS() 返回的 RFC 7517 JWKS 用于 EdDSA 验签。
	JWKS *JWKS
	// SharedSecret 用于验证 HS256 签名的共享密钥。
	SharedSecret string
	// ExpectedIssuer 为期望的 iss，留空默认校验 DefaultAssertionIssuer ("firecortex")。
	ExpectedIssuer string
	// ExpectedAudience 为期望的 aud；非空时做精确字符串匹配。
	ExpectedAudience string
	// Now 为可选的时钟注入；零值时使用当前系统时间。
	Now time.Time
}

// JWK 表示 RFC 7517 / RFC 8037 Ed25519 OKP 公钥条目。
type JWK struct {
	Kty string `json:"kty"`
	Crv string `json:"crv"`
	Use string `json:"use,omitempty"`
	Alg string `json:"alg,omitempty"`
	Kid string `json:"kid,omitempty"`
	X   string `json:"x"`
}

// JWKS 表示 RFC 7517 JSON Web Key Set。
type JWKS struct {
	Keys []JWK `json:"keys"`
}

// ParseEd25519PrivateKey 解析 PEM (PKCS#8) 或 base64 (32 字节 seed / 64 字节私钥) 格式的 Ed25519 私钥。
func ParseEd25519PrivateKey(raw string) (ed25519.PrivateKey, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, fmt.Errorf("%w: empty value", ErrInvalidEd25519PrivateKey)
	}
	if strings.Contains(trimmed, "-----BEGIN") {
		normalized := strings.ReplaceAll(trimmed, `\n`, "\n")
		block, _ := pem.Decode([]byte(normalized))
		if block == nil {
			return nil, fmt.Errorf("%w: invalid pem block", ErrInvalidEd25519PrivateKey)
		}
		parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("%w: parse pkcs8: %w", ErrInvalidEd25519PrivateKey, err)
		}
		privKey, ok := parsed.(ed25519.PrivateKey)
		if !ok || len(privKey) != ed25519.PrivateKeySize {
			return nil, fmt.Errorf("%w: pem does not contain an ed25519 private key", ErrInvalidEd25519PrivateKey)
		}
		return privKey, nil
	}

	decoded, err := decodeBase64Bytes(trimmed)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidEd25519PrivateKey, err)
	}
	switch len(decoded) {
	case ed25519.SeedSize:
		return ed25519.NewKeyFromSeed(decoded), nil
	case ed25519.PrivateKeySize:
		expected := ed25519.NewKeyFromSeed(decoded[:ed25519.SeedSize])
		if !bytes.Equal(expected, decoded) {
			return nil, fmt.Errorf("%w: mismatched public key bytes", ErrInvalidEd25519PrivateKey)
		}
		return ed25519.PrivateKey(decoded), nil
	default:
		return nil, fmt.Errorf("%w: unexpected decoded key length %d", ErrInvalidEd25519PrivateKey, len(decoded))
	}
}

// ValidateEd25519PrivateKey 校验配置的 Ed25519 私钥格式并执行签发/验签一致性自检。
func ValidateEd25519PrivateKey(raw string) error {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	jwks, err := PublicJWKS(raw)
	if err != nil {
		return err
	}
	now := time.Now()
	probeToken, err := SignUserAssertionJWT(AssertionSignerConfig{
		Ed25519PrivateKey: raw,
		Algorithm:         AssertionAlgorithmEdDSA,
		Issuer:            DefaultAssertionIssuer,
		TTL:               DefaultAssertionTTL,
	}, UserAssertionClaims{
		Issuer:    DefaultAssertionIssuer,
		Audience:  "firecortex-key-check",
		IssuedAt:  now.Unix(),
		ExpiresAt: now.Add(DefaultAssertionTTL).Unix(),
		JTI:       "pct",
		UserID:    1,
		Role:      "system",
	})
	if err != nil {
		return err
	}
	if _, err := VerifyUserAssertionJWT(probeToken, AssertionVerifyOptions{
		JWKS:             &jwks,
		ExpectedIssuer:   DefaultAssertionIssuer,
		ExpectedAudience: "firecortex-key-check",
		Now:              now,
	}); err != nil {
		return fmt.Errorf("%w: self-check failed: %w", ErrInvalidEd25519PrivateKey, err)
	}
	return nil
}

// PublicJWKS 根据配置的 Ed25519 私钥导出 RFC 7517 公钥集合。
// 未配置 Ed25519 私钥（仅使用 HS256 或未启用）时返回空 keys 数组。
func PublicJWKS(ed25519PrivateKey string) (JWKS, error) {
	if strings.TrimSpace(ed25519PrivateKey) == "" {
		return JWKS{Keys: []JWK{}}, nil
	}
	privKey, err := ParseEd25519PrivateKey(ed25519PrivateKey)
	if err != nil {
		return JWKS{}, err
	}
	pubKey, ok := privKey.Public().(ed25519.PublicKey)
	if !ok || len(pubKey) != ed25519.PublicKeySize {
		return JWKS{}, fmt.Errorf("%w: invalid public key", ErrInvalidEd25519PrivateKey)
	}
	return JWKS{
		Keys: []JWK{{
			Kty: "OKP",
			Crv: "Ed25519",
			Use: "sig",
			Alg: AssertionAlgorithmEdDSA,
			Kid: ed25519KeyID(pubKey),
			X:   base64.RawURLEncoding.EncodeToString(pubKey),
		}},
	}, nil
}

// ResolveAssertionAudience 计算 signed_jwt 的受众 aud：优先使用显式配置，
// 留空时默认取 MCP 服务地址的 origin (scheme://host[:port])。
func ResolveAssertionAudience(configuredAudience string, baseURL string) (string, error) {
	if audience := strings.TrimSpace(configuredAudience); audience != "" {
		return audience, nil
	}
	parsed, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || parsed == nil {
		return "", errors.New("invalid mcp server base url for assertion audience")
	}
	scheme := strings.ToLower(strings.TrimSpace(parsed.Scheme))
	if (scheme != "http" && scheme != "https") || strings.TrimSpace(parsed.Host) == "" {
		return "", errors.New("invalid mcp server base url for assertion audience")
	}
	host := strings.ToLower(strings.TrimSpace(parsed.Hostname()))
	if host == "" {
		return "", errors.New("invalid mcp server base url for assertion audience")
	}
	port := parsed.Port()
	isDefaultPort := (scheme == "http" && port == "80") || (scheme == "https" && port == "443")
	if port != "" && !isDefaultPort {
		host = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return scheme + "://" + host, nil
}

// SignUserAssertionJWT 签发 X-FireCortex-User-Assertion JWT。
// 当配置了 Ed25519 私钥且未显式指定 HS256 时优先采用 EdDSA，否则使用 HS256；
// 若均未配置签名密钥则 fail-closed 返回 ErrAssertionSigningKeyMissing。
func SignUserAssertionJWT(cfg AssertionSignerConfig, claims UserAssertionClaims) (string, error) {
	alg, err := normalizeAssertionAlgorithm(cfg.Algorithm)
	if err != nil {
		return "", err
	}

	normalized := claims
	normalized.Issuer = strings.TrimSpace(normalized.Issuer)
	if normalized.Issuer == "" {
		normalized.Issuer = strings.TrimSpace(cfg.Issuer)
	}
	if normalized.Issuer == "" {
		normalized.Issuer = DefaultAssertionIssuer
	}
	normalized.Audience = strings.TrimSpace(normalized.Audience)
	if normalized.Audience == "" {
		return "", errors.New("mcp user assertion audience is required")
	}
	if normalized.UserID == 0 {
		return "", errors.New("mcp user assertion user_id is required")
	}
	normalized.Role = strings.TrimSpace(normalized.Role)
	normalized.RequestID = strings.TrimSpace(normalized.RequestID)
	normalized.JTI = strings.TrimSpace(normalized.JTI)
	if normalized.JTI == "" {
		normalized.JTI, err = generateRandomJTI()
		if err != nil {
			return "", err
		}
	}
	if normalized.IssuedAt <= 0 {
		normalized.IssuedAt = time.Now().Unix()
	}
	if normalized.ExpiresAt <= 0 {
		ttl := cfg.TTL
		if ttl <= 0 {
			ttl = DefaultAssertionTTL
		}
		normalized.ExpiresAt = time.Unix(normalized.IssuedAt, 0).Add(ttl).Unix()
	}
	if normalized.ExpiresAt <= normalized.IssuedAt {
		return "", errors.New("mcp user assertion expiry must be after issued_at")
	}
	if normalized.Identities == nil {
		normalized.Identities = []UserAssertionIdentity{}
	}

	edKeyRaw := strings.TrimSpace(cfg.Ed25519PrivateKey)
	sharedSecret := strings.TrimSpace(cfg.SharedSecret)

	useEdDSA := false
	switch alg {
	case AssertionAlgorithmEdDSA:
		if edKeyRaw == "" {
			return "", ErrAssertionSigningKeyMissing
		}
		useEdDSA = true
	case AssertionAlgorithmHS256:
		if sharedSecret == "" {
			return "", ErrAssertionSigningKeyMissing
		}
	default:
		if edKeyRaw != "" {
			useEdDSA = true
		} else if sharedSecret == "" {
			return "", ErrAssertionSigningKeyMissing
		}
	}

	if useEdDSA {
		privKey, parseErr := ParseEd25519PrivateKey(edKeyRaw)
		if parseErr != nil {
			return "", parseErr
		}
		pubKey, ok := privKey.Public().(ed25519.PublicKey)
		if !ok || len(pubKey) != ed25519.PublicKeySize {
			return "", fmt.Errorf("%w: invalid public key", ErrInvalidEd25519PrivateKey)
		}
		token := jwt.NewWithClaims(jwt.SigningMethodEdDSA, normalized)
		token.Header["kid"] = ed25519KeyID(pubKey)
		return token.SignedString(privKey)
	}

	token := jwt.NewWithClaims(jwt.SigningMethodHS256, normalized)
	return token.SignedString([]byte(sharedSecret))
}

// VerifyUserAssertionJWT 校验 EdDSA 或 HS256 签名的 X-FireCortex-User-Assertion JWT。
// 严格校验签名算法白名单、密钥匹配、过期时间、iss 与 aud，防范算法混淆与重放伪造。
func VerifyUserAssertionJWT(tokenString string, opts AssertionVerifyOptions) (*UserAssertionClaims, error) {
	rawToken := strings.TrimSpace(tokenString)
	if rawToken == "" {
		return nil, errors.New("empty user assertion token")
	}

	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}

	edKeys, err := collectEd25519PublicKeys(opts.PublicKeys, opts.JWKS)
	if err != nil {
		return nil, err
	}
	sharedSecret := strings.TrimSpace(opts.SharedSecret)

	parser := jwt.NewParser(
		jwt.WithValidMethods([]string{AssertionAlgorithmEdDSA, AssertionAlgorithmHS256}),
		jwt.WithTimeFunc(func() time.Time { return now }),
		jwt.WithExpirationRequired(),
		jwt.WithIssuedAt(),
	)

	var claims UserAssertionClaims
	parsedToken, err := parser.ParseWithClaims(rawToken, &claims, func(token *jwt.Token) (any, error) {
		switch token.Method.Alg() {
		case AssertionAlgorithmEdDSA:
			if len(edKeys) == 0 {
				return nil, errors.New("ed25519 verification key is not configured")
			}
			kid, _ := token.Header["kid"].(string)
			kid = strings.TrimSpace(kid)
			if kid != "" {
				key, ok := edKeys[kid]
				if !ok {
					return nil, fmt.Errorf("unknown signing key id %q", kid)
				}
				return key, nil
			}
			if len(edKeys) == 1 {
				for _, key := range edKeys {
					return key, nil
				}
			}
			return nil, errors.New("missing kid header for ed25519 verification")
		case AssertionAlgorithmHS256:
			if sharedSecret == "" {
				return nil, errors.New("hs256 verification secret is not configured")
			}
			return []byte(sharedSecret), nil
		default:
			return nil, fmt.Errorf("unsupported signing algorithm %v", token.Header["alg"])
		}
	})
	if err != nil {
		return nil, err
	}
	if !parsedToken.Valid {
		return nil, errors.New("invalid user assertion token")
	}

	expectedIssuer := strings.TrimSpace(opts.ExpectedIssuer)
	if expectedIssuer == "" {
		expectedIssuer = DefaultAssertionIssuer
	}
	if strings.TrimSpace(claims.Issuer) != expectedIssuer {
		return nil, fmt.Errorf("unexpected issuer %q", claims.Issuer)
	}
	if strings.TrimSpace(claims.Audience) == "" {
		return nil, errors.New("missing aud claim")
	}
	if expectedAud := strings.TrimSpace(opts.ExpectedAudience); expectedAud != "" {
		if strings.TrimSpace(claims.Audience) != expectedAud {
			return nil, fmt.Errorf("unexpected audience %q", claims.Audience)
		}
	}
	if claims.IssuedAt <= 0 {
		return nil, errors.New("missing iat claim")
	}
	if claims.IssuedAt > now.Unix() {
		return nil, errors.New("user assertion token issued in the future")
	}
	if claims.UserID == 0 {
		return nil, errors.New("missing user_id claim")
	}
	if strings.TrimSpace(claims.JTI) == "" {
		return nil, errors.New("missing jti claim")
	}
	if claims.ExpiresAt <= now.Unix() {
		return nil, errors.New("user assertion token is expired")
	}
	if claims.Identities == nil {
		claims.Identities = []UserAssertionIdentity{}
	}
	return &claims, nil
}

func normalizeAssertionAlgorithm(value string) (string, error) {
	switch strings.TrimSpace(value) {
	case "":
		return "", nil
	case AssertionAlgorithmEdDSA:
		return AssertionAlgorithmEdDSA, nil
	case AssertionAlgorithmHS256:
		return AssertionAlgorithmHS256, nil
	default:
		return "", fmt.Errorf("unsupported mcp user assertion algorithm %q", value)
	}
}

func collectEd25519PublicKeys(explicit map[string]ed25519.PublicKey, jwks *JWKS) (map[string]ed25519.PublicKey, error) {
	keys := make(map[string]ed25519.PublicKey, len(explicit))
	for kid, pub := range explicit {
		if len(pub) != ed25519.PublicKeySize {
			return nil, fmt.Errorf("invalid ed25519 public key length for kid %q", kid)
		}
		keyID := strings.TrimSpace(kid)
		if keyID == "" {
			keyID = ed25519KeyID(pub)
		}
		keys[keyID] = pub
	}
	if jwks != nil {
		for _, item := range jwks.Keys {
			if item.Kty != "OKP" || item.Crv != "Ed25519" {
				continue
			}
			if use := strings.TrimSpace(item.Use); use != "" && use != "sig" {
				continue
			}
			if alg := strings.TrimSpace(item.Alg); alg != "" && alg != AssertionAlgorithmEdDSA {
				continue
			}
			rawPub, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(item.X))
			if err != nil || len(rawPub) != ed25519.PublicKeySize {
				return nil, fmt.Errorf("invalid ed25519 jwk %q", item.Kid)
			}
			pub := ed25519.PublicKey(rawPub)
			keyID := strings.TrimSpace(item.Kid)
			if keyID == "" {
				keyID = ed25519KeyID(pub)
			}
			keys[keyID] = pub
		}
	}
	return keys, nil
}

// ed25519KeyID 按 RFC 7638 计算 Ed25519 OKP 公钥的 SHA-256 JWK Thumbprint。
func ed25519KeyID(pub ed25519.PublicKey) string {
	x := base64.RawURLEncoding.EncodeToString(pub)
	canonical := `{"crv":"Ed25519","kty":"OKP","x":"` + x + `"}`
	sum := sha256.Sum256([]byte(canonical))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func decodeBase64Bytes(raw string) ([]byte, error) {
	encodings := []*base64.Encoding{
		base64.RawStdEncoding,
		base64.StdEncoding,
		base64.RawURLEncoding,
		base64.URLEncoding,
	}
	var lastErr error
	for _, enc := range encodings {
		decoded, err := enc.DecodeString(raw)
		if err == nil {
			return decoded, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = errors.New("invalid base64 encoding")
	}
	return nil, lastErr
}

func generateRandomJTI() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}
