package auth

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/PNU-IoT-Term/Backend/internal/domain"
)

const (
	// MinJWTSecretBytes is the minimum secret length for HS256 signing (256 bits).
	MinJWTSecretBytes = 32
	// MaxTokenBytes bounds untrusted JWT inputs before parsing to prevent DoS.
	MaxTokenBytes   = 4096
	DefaultTokenTTL = 24 * time.Hour

	jwtAlgHS256 = "HS256"
	jwtTypJWT   = "JWT"
)

var (
	// ErrInvalidToken indicates a malformed, untrusted, or semantically invalid JWT.
	ErrInvalidToken = errors.New("invalid token")
	// ErrExpired indicates a JWT whose exp claim is missing or in the past.
	ErrExpired = errors.New("token expired")

	strictRawURL = base64.RawURLEncoding.Strict()
)

// Claims matches Backend_log/internal/auth.Claims for cross-service HS256 JWT compatibility.
type Claims struct {
	Subject  string      `json:"sub"`
	Role     domain.Role `json:"role"`
	IssuedAt int64       `json:"iat"`
	NotBef   int64       `json:"nbf"`
	Expiry   int64       `json:"exp"`
}

type jwtHeader struct {
	Alg string `json:"alg"`
	Typ string `json:"typ"`
}

// HS256 signs and verifies JWTs using HMAC-SHA256.
// Instances are immutable after construction; WithClock and WithLeeway return shallow copies.
type HS256 struct {
	secret []byte
	ttl    time.Duration
	leeway time.Duration
	now    func() time.Time
}

// NewHS256 constructs an HS256 signer/verifier. Secret must be at least 32 bytes.
func NewHS256(secret []byte, ttl time.Duration) (*HS256, error) {
	if len(secret) < MinJWTSecretBytes {
		return nil, fmt.Errorf("jwt secret must be at least %d bytes", MinJWTSecretBytes)
	}
	if ttl <= 0 {
		return nil, errors.New("jwt ttl must be positive")
	}

	return &HS256{
		secret: bytes.Clone(secret),
		ttl:    ttl,
		now:    time.Now,
	}, nil
}

// WithClock returns a copy using the provided clock function.
func (h *HS256) WithClock(now func() time.Time) *HS256 {
	clone := *h
	if now != nil {
		clone.now = now
	}
	return &clone
}

// WithLeeway returns a copy with the provided clock-skew tolerance.
func (h *HS256) WithLeeway(leeway time.Duration) *HS256 {
	clone := *h
	if leeway >= 0 {
		clone.leeway = leeway
	}
	return &clone
}

// TTL returns the configured token lifetime.
func (h *HS256) TTL() time.Duration {
	return h.ttl
}

// Sign issues a signed HS256 JWT for userID and role.
func (h *HS256) Sign(userID int64, role domain.Role) (string, error) {
	if userID <= 0 {
		return "", fmt.Errorf("user id must be positive: %w", domain.ErrValidation)
	}
	parsedRole, err := domain.ParseRole(string(role))
	if err != nil {
		return "", err
	}

	now := h.now()
	claims := Claims{
		Subject:  strconv.FormatInt(userID, 10),
		Role:     parsedRole,
		IssuedAt: now.Unix(),
		NotBef:   now.Unix(),
		Expiry:   now.Add(h.ttl).Unix(),
	}

	hdrSeg, err := encodeSegment(jwtHeader{Alg: jwtAlgHS256, Typ: jwtTypJWT})
	if err != nil {
		return "", fmt.Errorf("encode jwt header: %w", err)
	}
	payloadSeg, err := encodeSegment(claims)
	if err != nil {
		return "", fmt.Errorf("encode jwt claims: %w", err)
	}

	unsigned := hdrSeg + "." + payloadSeg
	mac := hmac.New(sha256.New, h.secret)
	mac.Write([]byte(unsigned))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return unsigned + "." + sig, nil
}

// Verify validates token bounds, HMAC-SHA256 signature, header, exp, nbf, sub, and role.
func (h *HS256) Verify(token string) (Claims, error) {
	if token == "" || len(token) > MaxTokenBytes {
		return Claims{}, ErrInvalidToken
	}

	hdrSeg, rest, ok := strings.Cut(token, ".")
	if !ok {
		return Claims{}, ErrInvalidToken
	}
	payloadSeg, sigSeg, ok := strings.Cut(rest, ".")
	if !ok || strings.Contains(sigSeg, ".") {
		return Claims{}, ErrInvalidToken
	}

	// Verify HMAC signature before decoding untrusted JSON segments.
	sig, err := strictRawURL.DecodeString(sigSeg)
	if err != nil {
		return Claims{}, ErrInvalidToken
	}
	mac := hmac.New(sha256.New, h.secret)
	mac.Write([]byte(hdrSeg))
	mac.Write([]byte{'.'})
	mac.Write([]byte(payloadSeg))
	if !hmac.Equal(sig, mac.Sum(nil)) {
		return Claims{}, ErrInvalidToken
	}

	var hdr jwtHeader
	if err := decodeSegment(hdrSeg, &hdr); err != nil || hdr.Alg != jwtAlgHS256 {
		return Claims{}, ErrInvalidToken
	}
	if hdr.Typ != "" && hdr.Typ != jwtTypJWT {
		return Claims{}, ErrInvalidToken
	}

	var c Claims
	if err := decodeSegment(payloadSeg, &c); err != nil {
		return Claims{}, ErrInvalidToken
	}

	now := h.now().Unix()
	leeway := int64(h.leeway / time.Second)
	if c.Expiry == 0 || now > c.Expiry+leeway {
		return Claims{}, ErrExpired
	}
	if c.NotBef != 0 && now+leeway < c.NotBef {
		return Claims{}, ErrInvalidToken
	}
	if c.Subject == "" {
		return Claims{}, ErrInvalidToken
	}
	if _, err := domain.ParseRole(string(c.Role)); err != nil {
		return Claims{}, ErrInvalidToken
	}
	return c, nil
}

func encodeSegment(v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func decodeSegment(seg string, out any) error {
	b, err := strictRawURL.DecodeString(seg)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}
