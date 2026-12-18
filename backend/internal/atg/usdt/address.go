// Package usdt reads finalized deposits. It has no signing or transfer API.
package usdt

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"math/big"
	"strings"

	"golang.org/x/crypto/sha3"
)

const (
	TRON          = "usdt_trc20"
	BSC           = "usdt_bep20"
	tronContract  = "TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t"
	bscContract   = "0x55d398326f99059ff775485246999027b3197955"
	transferTopic = "ddf252ad1be2c89b69c2b068fc378daa952ba7f163c4a11628f55a4df523b3ef"
)

func Supported(provider string) bool { return provider == TRON || provider == BSC }

// Canonicalization also prevents two case variants sharing a checkout amount.
func Address(provider, raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	switch provider {
	case TRON:
		_, ok := tronHex(raw)
		return raw, ok && raw != tronContract
	case BSC:
		if len(raw) != 42 || !strings.HasPrefix(raw, "0x") {
			return "", false
		}
		a := raw[2:]
		lower := strings.ToLower(a)
		if _, err := hex.DecodeString(a); err != nil || lower == strings.Repeat("0", 40) || "0x"+lower == bscContract {
			return "", false
		}
		h := sha3.NewLegacyKeccak256()
		h.Write([]byte(lower))
		digest := hex.EncodeToString(h.Sum(nil))
		result := []byte(lower)
		for i, c := range result {
			if c >= 'a' && digest[i] >= '8' {
				result[i] = c - 'a' + 'A'
			}
		}
		canonical := "0x" + string(result)
		return canonical, a == lower || a == strings.ToUpper(a) || raw == canonical
	}
	return "", false
}

// Decode the 0x41-prefixed Base58Check address to the 20 bytes used in logs.
func tronHex(address string) (string, bool) {
	const alphabet = "123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz"
	if len(address) != 34 || address[0] != 'T' {
		return "", false
	}
	n := new(big.Int)
	for i := range address {
		d := strings.IndexByte(alphabet, address[i])
		if d < 0 {
			return "", false
		}
		n.Mul(n, big.NewInt(58)).Add(n, big.NewInt(int64(d)))
	}
	b := n.Bytes()
	if len(b) != 25 || b[0] != 0x41 || bytes.Equal(b[1:21], make([]byte, 20)) {
		return "", false
	}
	first := sha256.Sum256(b[:21])
	sum := sha256.Sum256(first[:])
	return hex.EncodeToString(b[1:21]), bytes.Equal(sum[:4], b[21:])
}
