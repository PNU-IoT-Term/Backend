package auth_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/PNU-IoT-Term/Backend/internal/auth"
	"github.com/PNU-IoT-Term/Backend/internal/domain"
)

func TestNewPasswordHasherValidation(t *testing.T) {
	tests := []struct {
		name    string
		iter    int
		wantErr bool
	}{
		{name: "default iterations", iter: auth.DefaultPBKDF2Iterations, wantErr: false},
		{name: "min iterations", iter: auth.MinPBKDF2Iterations, wantErr: false},
		{name: "max iterations", iter: auth.MaxPBKDF2Iterations, wantErr: false},
		{name: "negative iterations", iter: -1, wantErr: true},
		{name: "zero iterations", iter: 0, wantErr: true},
		{name: "below min iterations", iter: auth.MinPBKDF2Iterations - 1, wantErr: true},
		{name: "above max iterations", iter: auth.MaxPBKDF2Iterations + 1, wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h, err := auth.NewPasswordHasher(tc.iter)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("NewPasswordHasher(%d) expected error, got nil", tc.iter)
				}
				return
			}
			if err != nil || h == nil {
				t.Fatalf("NewPasswordHasher(%d) = (%v, %v), want non-nil hasher", tc.iter, h, err)
			}
		})
	}
}

func TestPasswordHasherHashAndVerify(t *testing.T) {
	h, err := auth.NewPasswordHasher(auth.MinPBKDF2Iterations)
	if err != nil {
		t.Fatalf("NewPasswordHasher failed: %v", err)
	}

	hash1, err := h.Hash("SecretPass123!")
	if err != nil {
		t.Fatalf("Hash failed: %v", err)
	}
	hash2, err := h.Hash("SecretPass123!")
	if err != nil {
		t.Fatalf("second Hash failed: %v", err)
	}

	if hash1 == hash2 {
		t.Fatal("two hashes of the same password must use distinct random salts")
	}
	if strings.Contains(hash1, "SecretPass123!") {
		t.Fatal("encoded hash must not contain plaintext password")
	}
	if !strings.HasPrefix(hash1, "pbkdf2-sha256$") {
		t.Fatalf("hash prefix mismatch: %q", hash1)
	}

	if !h.Verify(hash1, "SecretPass123!") {
		t.Fatal("Verify failed for matching password")
	}
	if h.Verify(hash1, "WrongPass123!") {
		t.Fatal("Verify succeeded for wrong password")
	}
	if h.Verify(hash1, "") {
		t.Fatal("Verify succeeded for empty password")
	}
	oversizedPassword := strings.Repeat("a", auth.MaxPasswordBytes+1)
	if _, err := h.Hash(""); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("Hash(\"\") error = %v, want ErrValidation", err)
	}
	if _, err := h.Hash(oversizedPassword); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("Hash(oversized) error = %v, want ErrValidation", err)
	}
	if h.Verify(hash1, oversizedPassword) {
		t.Fatal("Verify succeeded for oversized password")
	}

	parts := strings.Split(hash1, "$")
	if len(parts) != 4 {
		t.Fatalf("expected 4 hash segments, got %d", len(parts))
	}

	malformed := []struct {
		name string
		hash string
	}{
		{name: "empty", hash: ""},
		{name: "wrong algorithm", hash: "argon2$" + parts[1] + "$" + parts[2] + "$" + parts[3]},
		{name: "missing segment", hash: "pbkdf2-sha256$10000$" + parts[2]},
		{name: "extra segment", hash: hash1 + "$extra"},
		{name: "non-numeric iterations", hash: "pbkdf2-sha256$abc$" + parts[2] + "$" + parts[3]},
		{name: "zero iterations", hash: "pbkdf2-sha256$0$" + parts[2] + "$" + parts[3]},
		{name: "below min iterations", hash: "pbkdf2-sha256$1$" + parts[2] + "$" + parts[3]},
		{name: "above max iterations", hash: "pbkdf2-sha256$99999999$" + parts[2] + "$" + parts[3]},
		{name: "invalid base64 salt", hash: "pbkdf2-sha256$10000$!!!$" + parts[3]},
		{name: "short salt", hash: "pbkdf2-sha256$10000$AAAA$" + parts[3]},
		{name: "invalid base64 digest", hash: "pbkdf2-sha256$10000$" + parts[2] + "$!!!"},
		{name: "short digest", hash: "pbkdf2-sha256$10000$" + parts[2] + "$AAAA"},
		{name: "tampered digest", hash: "pbkdf2-sha256$" + parts[1] + "$" + parts[2] + "$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"},
	}
	for _, tc := range malformed {
		t.Run(tc.name, func(t *testing.T) {
			if h.Verify(tc.hash, "SecretPass123!") {
				t.Fatalf("Verify(%q) = true, want false", tc.hash)
			}
		})
	}
}

func TestNewHS256Validation(t *testing.T) {
	validSecret := []byte(strings.Repeat("s", auth.MinJWTSecretBytes))

	tests := []struct {
		name    string
		secret  []byte
		ttl     time.Duration
		wantErr bool
	}{
		{name: "valid 32-byte secret", secret: validSecret, ttl: time.Hour, wantErr: false},
		{name: "empty secret", secret: nil, ttl: time.Hour, wantErr: true},
		{name: "short secret 31 bytes", secret: []byte(strings.Repeat("s", auth.MinJWTSecretBytes-1)), ttl: time.Hour, wantErr: true},
		{name: "zero ttl", secret: validSecret, ttl: 0, wantErr: true},
		{name: "negative ttl", secret: validSecret, ttl: -time.Minute, wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			signer, err := auth.NewHS256(tc.secret, tc.ttl)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("NewHS256() expected error, got nil")
				}
				return
			}
			if err != nil || signer == nil {
				t.Fatalf("NewHS256() = (%v, %v), want non-nil", signer, err)
			}
			if signer.TTL() != tc.ttl {
				t.Fatalf("TTL() = %v, want %v", signer.TTL(), tc.ttl)
			}
		})
	}
}

func TestHS256SignAndVerify(t *testing.T) {
	secret := []byte("0123456789abcdef0123456789abcdef")
	baseNow := time.Date(2026, 12, 17, 2, 0, 0, 0, time.UTC)

	signer, err := auth.NewHS256(secret, time.Hour)
	if err != nil {
		t.Fatalf("NewHS256 failed: %v", err)
	}
	signer = signer.WithClock(func() time.Time { return baseNow })

	t.Run("roundtrip and wire format compatible with Backend_log", func(t *testing.T) {
		tok, err := signer.Sign(42, domain.RoleAdmin)
		if err != nil {
			t.Fatalf("Sign() error: %v", err)
		}

		// Verify wire format explicitly (header + payload + signature) for Backend_log compatibility.
		parts := strings.Split(tok, ".")
		if len(parts) != 3 {
			t.Fatalf("expected 3 JWT segments, got %d", len(parts))
		}
		hdrBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
		if err != nil {
			t.Fatalf("decode header: %v", err)
		}
		var hdr map[string]string
		if err := json.Unmarshal(hdrBytes, &hdr); err != nil {
			t.Fatalf("unmarshal header: %v", err)
		}
		if hdr["alg"] != "HS256" || hdr["typ"] != "JWT" {
			t.Fatalf("unexpected header: %+v", hdr)
		}

		claims, err := signer.Verify(tok)
		if err != nil {
			t.Fatalf("Verify() error: %v", err)
		}
		if claims.Subject != "42" {
			t.Errorf("Subject = %q, want %q", claims.Subject, "42")
		}
		if claims.Role != domain.RoleAdmin {
			t.Errorf("Role = %q, want %q", claims.Role, domain.RoleAdmin)
		}
		if claims.IssuedAt != baseNow.Unix() || claims.NotBef != baseNow.Unix() {
			t.Errorf("iat/nbf = (%d, %d), want %d", claims.IssuedAt, claims.NotBef, baseNow.Unix())
		}
		if claims.Expiry != baseNow.Add(time.Hour).Unix() {
			t.Errorf("exp = %d, want %d", claims.Expiry, baseNow.Add(time.Hour).Unix())
		}
	})

	t.Run("rejects invalid inputs on Sign", func(t *testing.T) {
		if _, err := signer.Sign(0, domain.RoleMember); !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("Sign(0, member) error = %v, want ErrValidation", err)
		}
		if _, err := signer.Sign(-5, domain.RoleMember); !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("Sign(-5, member) error = %v, want ErrValidation", err)
		}
		if _, err := signer.Sign(1, domain.Role("invalid")); !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("Sign(1, invalid) error = %v, want ErrValidation", err)
		}
	})

	t.Run("secret slice mutation after construction does not affect verification", func(t *testing.T) {
		mutable := append([]byte(nil), secret...)
		s, err := auth.NewHS256(mutable, time.Hour)
		if err != nil {
			t.Fatalf("NewHS256 failed: %v", err)
		}
		s = s.WithClock(func() time.Time { return baseNow })
		for i := range mutable {
			mutable[i] = 'X'
		}
		tok, err := s.Sign(1, domain.RoleMember)
		if err != nil {
			t.Fatalf("Sign failed: %v", err)
		}
		if _, err := signer.Verify(tok); err != nil {
			t.Fatalf("external secret mutation corrupted signer key: %v", err)
		}
	})

	t.Run("WithClock and WithLeeway return immutable copies", func(t *testing.T) {
		orig, err := auth.NewHS256(secret, time.Hour)
		if err != nil {
			t.Fatalf("NewHS256 failed: %v", err)
		}
		fixed := orig.WithClock(func() time.Time { return baseNow })
		shifted := fixed.WithClock(func() time.Time { return baseNow.Add(2 * time.Hour) }).WithLeeway(10 * time.Second)
		tok, err := fixed.Sign(5, domain.RoleMember)
		if err != nil {
			t.Fatalf("Sign failed: %v", err)
		}
		if _, err := fixed.Verify(tok); err != nil {
			t.Fatalf("fixed verifier mutated by derived copy: %v", err)
		}
		if _, err := shifted.Verify(tok); !errors.Is(err, auth.ErrExpired) {
			t.Fatalf("shifted verifier error = %v, want ErrExpired", err)
		}
	})

	t.Run("verify failure cases", func(t *testing.T) {
		validTok, err := signer.Sign(9, domain.RoleMember)
		if err != nil {
			t.Fatalf("Sign failed: %v", err)
		}

		makeRawJWT := func(headerObj, payloadObj any, signKey []byte) string {
			t.Helper()
			enc := func(v any) string {
				b, err := json.Marshal(v)
				if err != nil {
					t.Fatalf("json.Marshal failed: %v", err)
				}
				return base64.RawURLEncoding.EncodeToString(b)
			}
			unsigned := enc(headerObj) + "." + enc(payloadObj)
			mac := hmac.New(sha256.New, signKey)
			mac.Write([]byte(unsigned))
			return unsigned + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
		}

		parts := strings.Split(validTok, ".")
		tamperedPayload := parts[0] + "." + base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"9","role":"admin","exp":9999999999}`)) + "." + parts[2]
		oversizedToken := strings.Repeat("a", auth.MaxTokenBytes+1) + ".b.c"

		tests := []struct {
			name    string
			token   string
			at      time.Time
			leeway  time.Duration
			wantErr error
		}{
			{name: "empty token", token: "", at: baseNow, wantErr: auth.ErrInvalidToken},
			{name: "oversized token", token: oversizedToken, at: baseNow, wantErr: auth.ErrInvalidToken},
			{name: "two segments", token: "a.b", at: baseNow, wantErr: auth.ErrInvalidToken},
			{name: "four segments", token: validTok + ".extra", at: baseNow, wantErr: auth.ErrInvalidToken},
			{name: "alg none rejected", token: makeRawJWT(map[string]string{"alg": "none", "typ": "JWT"}, map[string]any{"sub": "1", "role": "admin", "exp": baseNow.Add(time.Hour).Unix()}, secret), at: baseNow, wantErr: auth.ErrInvalidToken},
			{name: "wrong typ rejected", token: makeRawJWT(map[string]string{"alg": "HS256", "typ": "JWE"}, map[string]any{"sub": "1", "role": "admin", "exp": baseNow.Add(time.Hour).Unix()}, secret), at: baseNow, wantErr: auth.ErrInvalidToken},
			{name: "wrong signing secret", token: makeRawJWT(map[string]string{"alg": "HS256", "typ": "JWT"}, map[string]any{"sub": "1", "role": "admin", "exp": baseNow.Add(time.Hour).Unix()}, []byte("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")), at: baseNow, wantErr: auth.ErrInvalidToken},
			{name: "tampered payload", token: tamperedPayload, at: baseNow, wantErr: auth.ErrInvalidToken},
			{name: "expired token", token: validTok, at: baseNow.Add(time.Hour + time.Second), wantErr: auth.ErrExpired},
			{name: "expired beyond leeway", token: validTok, at: baseNow.Add(time.Hour + 31*time.Second), leeway: 30 * time.Second, wantErr: auth.ErrExpired},
			{name: "not yet valid nbf", token: validTok, at: baseNow.Add(-time.Minute), wantErr: auth.ErrInvalidToken},
			{name: "missing exp", token: makeRawJWT(map[string]string{"alg": "HS256", "typ": "JWT"}, map[string]any{"sub": "1", "role": "member"}, secret), at: baseNow, wantErr: auth.ErrExpired},
			{name: "empty subject", token: makeRawJWT(map[string]string{"alg": "HS256", "typ": "JWT"}, map[string]any{"sub": "", "role": "member", "exp": baseNow.Add(time.Hour).Unix()}, secret), at: baseNow, wantErr: auth.ErrInvalidToken},
			{name: "unknown role", token: makeRawJWT(map[string]string{"alg": "HS256", "typ": "JWT"}, map[string]any{"sub": "1", "role": "superuser", "exp": baseNow.Add(time.Hour).Unix()}, secret), at: baseNow, wantErr: auth.ErrInvalidToken},
		}

		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				v, err := auth.NewHS256(secret, time.Hour)
				if err != nil {
					t.Fatalf("NewHS256 failed: %v", err)
				}
				v = v.WithClock(func() time.Time { return tc.at }).WithLeeway(tc.leeway)
				_, err = v.Verify(tc.token)
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("Verify() error = %v, want %v", err, tc.wantErr)
				}
			})
		}

		t.Run("valid within exp and nbf leeway and empty typ accepted", func(t *testing.T) {
			vExp, err := auth.NewHS256(secret, time.Hour)
			if err != nil {
				t.Fatalf("NewHS256 failed: %v", err)
			}
			vExp = vExp.WithClock(func() time.Time { return baseNow.Add(time.Hour + 10*time.Second) }).WithLeeway(30 * time.Second)
			if _, err := vExp.Verify(validTok); err != nil {
				t.Fatalf("Verify() within exp leeway failed: %v", err)
			}

			vNbf := vExp.WithClock(func() time.Time { return baseNow.Add(-10 * time.Second) }).WithLeeway(30 * time.Second)
			if _, err := vNbf.Verify(validTok); err != nil {
				t.Fatalf("Verify() within nbf leeway failed: %v", err)
			}

			noTypTok := makeRawJWT(map[string]string{"alg": "HS256"}, map[string]any{"sub": "9", "role": "member", "exp": baseNow.Add(time.Hour).Unix()}, secret)
			if _, err := signer.Verify(noTypTok); err != nil {
				t.Fatalf("Verify() with empty typ failed: %v", err)
			}
		})
	})

	t.Run("concurrent Sign and Verify are race-free", func(t *testing.T) {
		var wg sync.WaitGroup
		for i := 1; i <= 16; i++ {
			wg.Add(1)
			go func(id int64) {
				defer wg.Done()
				tok, err := signer.Sign(id, domain.RoleMember)
				if err != nil {
					t.Errorf("Sign(%d) failed: %v", id, err)
					return
				}
				if _, err := signer.Verify(tok); err != nil {
					t.Errorf("Verify(%d) failed: %v", id, err)
				}
			}(int64(i))
		}
		wg.Wait()
	})
}
