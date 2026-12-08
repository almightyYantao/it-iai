package auth

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const testIssuer = "https://keycloak.example/realms/test"

type testKey struct {
	kid string
	key *rsa.PrivateKey
}

func newTestKey(t *testing.T, kid string, bits int) testKey {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, bits)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	return testKey{kid: kid, key: k}
}

// jwksServer serves the public halves of *keys as a JWKS document. The slice
// is read on every request so tests can rotate keys mid-test.
func jwksServer(t *testing.T, keys *[]testKey, hits *int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(hits, 1)
		var set jwkSet
		for _, k := range *keys {
			set.Keys = append(set.Keys, jwk{
				Kty: "RSA",
				Kid: k.kid,
				Use: "sig",
				N:   base64.RawURLEncoding.EncodeToString(k.key.N.Bytes()),
				E:   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(k.key.E)).Bytes()),
			})
		}
		_ = json.NewEncoder(w).Encode(set)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func signToken(t *testing.T, method jwt.SigningMethod, kid string, key interface{}) string {
	t.Helper()
	claims := &Claims{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    testIssuer,
			Subject:   "u-1",
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(5 * time.Minute)),
			IssuedAt:  jwt.NewNumericDate(time.Now()),
		},
		Email: "alice@example.com",
	}
	tok := jwt.NewWithClaims(method, claims)
	tok.Header["kid"] = kid
	s, err := tok.SignedString(key)
	if err != nil {
		t.Fatalf("sign %s: %v", method.Alg(), err)
	}
	return s
}

func TestVerifyAcceptsRS256AndPS256(t *testing.T) {
	rsKey := newTestKey(t, "rs-kid", 2048)
	psKey := newTestKey(t, "ps-kid", 4096)
	keys := []testKey{rsKey, psKey}
	var hits int32
	srv := jwksServer(t, &keys, &hits)
	v := NewJWTVerifier(testIssuer, "", srv.URL)

	for _, tc := range []struct {
		name   string
		method jwt.SigningMethod
		k      testKey
	}{
		{"RS256", jwt.SigningMethodRS256, rsKey},
		{"PS256", jwt.SigningMethodPS256, psKey},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := signToken(t, tc.method, tc.k.kid, tc.k.key)
			c, err := v.Verify(context.Background(), raw)
			if err != nil {
				t.Fatalf("Verify: %v", err)
			}
			if c.Email != "alice@example.com" {
				t.Fatalf("email = %q", c.Email)
			}
		})
	}
}

func TestVerifyRejectsOtherAlgorithms(t *testing.T) {
	k := newTestKey(t, "kid-1", 2048)
	keys := []testKey{k}
	var hits int32
	srv := jwksServer(t, &keys, &hits)
	v := NewJWTVerifier(testIssuer, "", srv.URL)

	cases := map[string]string{
		// HS256 keyed with the public modulus — the classic alg-confusion attack.
		"HS256": signToken(t, jwt.SigningMethodHS256, k.kid, k.key.N.Bytes()),
		// RSA family but outside the allow-list.
		"RS512": signToken(t, jwt.SigningMethodRS512, k.kid, k.key),
		"PS512": signToken(t, jwt.SigningMethodPS512, k.kid, k.key),
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := v.Verify(context.Background(), raw); err == nil {
				t.Fatalf("%s token was accepted", name)
			}
		})
	}
}

func TestVerifyRefreshesJWKSOnUnknownKid(t *testing.T) {
	oldKey := newTestKey(t, "old-rs256", 2048)
	keys := []testKey{oldKey}
	var hits int32
	srv := jwksServer(t, &keys, &hits)
	v := NewJWTVerifier(testIssuer, "", srv.URL)

	if _, err := v.Verify(context.Background(), signToken(t, jwt.SigningMethodRS256, oldKey.kid, oldKey.key)); err != nil {
		t.Fatalf("RS256 before rotation: %v", err)
	}

	// Keycloak switches the client to PS256 with a new key → new kid.
	newKey := newTestKey(t, "new-ps256", 2048)
	keys = append(keys, newKey)
	before := atomic.LoadInt32(&hits)
	if _, err := v.Verify(context.Background(), signToken(t, jwt.SigningMethodPS256, newKey.kid, newKey.key)); err != nil {
		t.Fatalf("PS256 after rotation: %v", err)
	}
	if atomic.LoadInt32(&hits) == before {
		t.Fatalf("expected JWKS refetch for unknown kid")
	}
}
