package jsonvalue

import (
	"bytes"
	"encoding/json"
	"math/big"
)

// Number parses a bounded JSON decimal exactly. Restrict exponent size before
// constructing the rational so event data cannot request a large allocation.
func Number(value string) (*big.Rat, bool) {
	if !ValidNumber([]byte(value)) {
		return nil, false
	}
	return new(big.Rat).SetString(value)
}

// ValidNumber checks the decimal budget without materializing a rational.
func ValidNumber(value []byte) bool {
	if len(value) == 0 || len(value) > 64 || value[0] != '-' && (value[0] < '0' || value[0] > '9') || !json.Valid(value) {
		return false
	}
	if i := bytes.IndexAny(value, "eE"); i >= 0 && len(bytes.TrimLeft(value[i+1:], "+-0")) > 2 {
		return false
	}
	return true
}
