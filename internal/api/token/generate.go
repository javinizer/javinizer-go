package token

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
)

// TokenPrefix is the prefix prepended to every generated API token.
const TokenPrefix = "jv_"

// GenerateToken creates a new random API token, returning the full token and its 8-char display prefix.
func GenerateToken() (fullToken string, tokenPrefix string, err error) {
	fullToken, tokenPrefix = generateTokenMaterial()
	return fullToken, tokenPrefix, nil
}

func generateTokenMaterial() (fullToken string, tokenPrefix string) {
	bytes := make([]byte, 16)
	rand.Read(bytes)
	hexStr := hex.EncodeToString(bytes)
	return TokenPrefix + hexStr, hexStr[:8]
}

// HashToken returns the SHA-256 hex hash of a token for secure storage.
func HashToken(token string) string {
	hash := sha256.Sum256([]byte(token))
	return hex.EncodeToString(hash[:])
}
