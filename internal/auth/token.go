package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"strings"
)

// TokenPrefix starts every API token, so one is recognised for what it is
// in a configuration file, a log line or a secret scanner.
const TokenPrefix = "aop_"

// NewAPIToken mints a personal API token: the prefix and 32 random bytes.
// The token is shown to its owner once; only the hash is stored.
func NewAPIToken() (token, hash string, err error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", "", err
	}
	token = TokenPrefix + base64.RawURLEncoding.EncodeToString(b)
	return token, HashAPIToken(token), nil
}

// HashAPIToken is what the store keeps of a token and finds it by: its
// SHA-256, hex. A plain hash is enough here, unlike for a password: the
// token is 256 random bits, so there is nothing to guess from the hash, and
// looking a token up by its hash never compares secrets byte by byte.
func HashAPIToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// BearerToken returns the credential of an "Authorization: Bearer" header.
// ok says that the request presents one, even an empty one: such a request
// is authenticated by it alone.
func BearerToken(r *http.Request) (token string, ok bool) {
	scheme, rest, _ := strings.Cut(strings.TrimSpace(r.Header.Get("Authorization")), " ")
	if !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	return strings.TrimSpace(rest), true
}
