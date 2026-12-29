package jsonvalue

import (
	"encoding/json"
	"math/big"
	"strings"
)

// Number parses a bounded JSON decimal exactly. Restrict exponent size before
// constructing the rational so event data cannot request a large allocation.
func Number(value string) (*big.Rat, bool) {
	if len(value) == 0 || len(value) > 64 || value[0] != '-' && (value[0] < '0' || value[0] > '9') || !json.Valid([]byte(value)) {
		return nil, false
	}
	if i := strings.IndexAny(value, "eE"); i >= 0 && len(strings.TrimLeft(value[i+1:], "+-0")) > 2 {
		return nil, false
	}
	return new(big.Rat).SetString(value)
}
