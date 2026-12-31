// Package id generates prefixed, time-sortable identifiers such as
// "evt_01jfz3k6x8q9w2m4n5p7r8s9t0".
package id

import (
	"crypto/rand"
	"math/big"
	"time"
)

// Crockford base32, lowercase.
const alphabet = "0123456789abcdefghjkmnpqrstvwxyz"

// New returns prefix + "_" + a 26-character ULID-style value: 48 bits of
// millisecond timestamp followed by 80 random bits.
func New(prefix string) string {
	var b [16]byte
	ms := uint64(time.Now().UnixMilli())
	for i := 0; i < 6; i++ {
		b[i] = byte(ms >> (40 - 8*i))
	}
	_, _ = rand.Read(b[6:])

	n := new(big.Int).SetBytes(b[:])
	base := big.NewInt(32)
	mod := new(big.Int)
	out := make([]byte, 26)
	for i := len(out) - 1; i >= 0; i-- {
		n.DivMod(n, base, mod)
		out[i] = alphabet[mod.Int64()]
	}
	return prefix + "_" + string(out)
}
