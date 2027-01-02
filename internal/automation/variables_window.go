package automation

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"math/big"
	"time"

	"streambridge/internal/jsonvalue"
)

const maxWindowUnixMS = 253402300799999 // End of year 9999, the JSON timestamp limit.

// Keep the ordinary JSON object contract. Only the canonical, versioned
// representation opts into window operations. The first sample has an
// absolute timestamp; subsequent millisecond gaps use unsigned varints.
// Three hundred 1 Hz readings need 800 base64 characters for the gaps.
type variableWindow struct {
	Version  int             `json:"$window"`
	Capacity int             `json:"capacity"`
	Seconds  int             `json:"seconds"`
	StartMS  int64           `json:"start_ms"`
	Gaps     []byte          `json:"gaps"`
	Samples  json.RawMessage `json:"samples"`
	count    int
}

// Trim expired samples and optionally make room for the next one. Work on
// a private copy. Reads never move the revision, TTL or observation cursor.
func activeWindow(raw []byte, now int64, adding bool) (variableWindow, int64, error) {
	var w variableWindow
	if !bytes.HasPrefix(raw, []byte(`{"$window":1,`)) || json.Unmarshal(raw, &w) != nil ||
		w.Capacity < 1 || w.Capacity > maxCollectionItems || w.Seconds < 1 || w.Seconds > 86400 ||
		len(w.Samples) < 3 || w.Samples[0] != '[' || w.StartMS < 0 || w.StartMS > maxWindowUnixMS || w.Gaps == nil {
		return w, 0, ErrVariableCollection
	}
	// Reject duplicate or unknown fields and quoted numbers. Ordinary set,
	// CAS, persistence and history keep all other objects byte-for-byte.
	canonical, err := json.Marshal(w)
	if err != nil || !bytes.Equal(canonical, raw) {
		return w, 0, ErrVariableCollection
	}
	duration := int64(w.Seconds) * 1000
	at := w.StartMS
	gaps := w.Gaps
	// Samples are a flat decimal array. Scan the owned RawMessage in place
	// instead of allocating a string and a JSON decoder token per sample.
	values := w.Samples[1 : len(w.Samples)-1]
	w.count = bytes.Count(values, []byte(",")) + 1
	if w.count > w.Capacity {
		return w, 0, ErrVariableCollection
	}
	dropped := 0
	first := w.StartMS
	for i := range w.count {
		sample, rest, _ := bytes.Cut(values, []byte(","))
		if !jsonvalue.ValidNumber(sample) {
			return w, 0, ErrVariableCollection
		}
		if i > 0 {
			gap, n := binary.Uvarint(gaps)
			if n <= 0 || gap >= uint64(duration) || at+int64(gap)-w.StartMS >= duration {
				return w, 0, ErrVariableCollection
			}
			at += int64(gap)
			gaps = gaps[n:]
		}
		if now-at >= duration || adding && i == 0 && w.count == w.Capacity {
			dropped++
		} else if i == dropped {
			first, w.Gaps = at, gaps
			// Reuse the delimiter just before the first live item as '['.
			w.Samples = w.Samples[len(w.Samples)-len(values)-2:]
			w.Samples[0] = '['
		}
		values = rest
	}
	if len(gaps) != 0 {
		return w, 0, ErrVariableCollection
	}
	if at > now {
		return w, 0, ErrVariableClock
	}
	w.count -= dropped
	w.StartMS = first
	return w, at, nil
}

func appendWindow(raw, item []byte, capacity, seconds int, now int64) ([]byte, error) {
	if now < 0 || now > maxWindowUnixMS {
		return nil, ErrVariableClock
	}
	var w variableWindow
	if raw != nil {
		var last int64
		var err error
		w, last, err = activeWindow(raw, now, true)
		if err != nil {
			return nil, err
		}
		if w.Seconds != seconds || w.Capacity != capacity {
			return nil, ErrVariableCollection
		}
		if w.count > 0 {
			w.Gaps = binary.AppendUvarint(w.Gaps, uint64(now-last))
		}
	}
	if w.count == 0 {
		w = variableWindow{Version: 1, Capacity: capacity, Seconds: seconds, StartMS: now, Gaps: []byte{}, Samples: json.RawMessage{'['}}
	} else {
		w.Samples[len(w.Samples)-1] = ','
	}
	w.Samples = append(w.Samples, item...)
	w.Samples = append(w.Samples, ']')
	return json.Marshal(w)
}

// VariableWindowStats exposes exact decimal text to JavaScript. A repeating
// average gets a rounded decimal and its exact fraction. Empty windows have
// a zero sum and no extrema or average.
type VariableWindowStats struct {
	Capacity        int    `json:"capacity"`
	Seconds         int    `json:"window_seconds"`
	Count           int    `json:"count"`
	Sum             string `json:"sum,omitempty"`
	Min             string `json:"min,omitempty"`
	Max             string `json:"max,omitempty"`
	Average         string `json:"average,omitempty"`
	AverageFraction string `json:"average_fraction,omitempty"`
	ClockSkew       bool   `json:"clock_skew,omitempty"`
}

func (v Variable) WindowStats(now time.Time) *VariableWindowStats {
	if v.Type != VariableObject || !bytes.HasPrefix(v.JSON, []byte(`{"$window":1,`)) {
		return nil
	}
	w, _, err := activeWindow(v.JSON, now.UnixMilli(), false)
	if err == ErrVariableClock {
		return &VariableWindowStats{Capacity: w.Capacity, Seconds: w.Seconds, ClockSkew: true}
	}
	if err != nil {
		return nil
	}
	stats := &VariableWindowStats{Capacity: w.Capacity, Seconds: w.Seconds, Count: w.count, Sum: "0"}
	if stats.Count == 0 {
		return stats
	}
	samples := w.Samples[1 : len(w.Samples)-1]
	sum := stats.fixedPointSum(samples)
	if sum == nil {
		sum = stats.rationalSum(samples)
		if sum == nil {
			return nil
		}
	}
	places, _ := sum.FloatPrec()
	stats.Sum = sum.FloatString(places)
	mean := sum.Quo(sum, big.NewRat(int64(stats.Count), 1))
	precision, exact := mean.FloatPrec()
	if !exact {
		precision = max(12, places+9)
		stats.AverageFraction = mean.RatString()
	}
	stats.Average = mean.FloatString(precision)
	return stats
}

// Common meter readings need a single rational for the final division.
// Seven whole and nine fractional digits times at most 300 samples fit in
// int64. The full JSON decimal path handles larger values and exponents.
func (s *VariableWindowStats) fixedPointSum(samples []byte) *big.Rat {
	var total, low, high int64
	var minRaw, maxRaw []byte
	for sample := range bytes.SplitSeq(samples, []byte(",")) {
		digits, negative := bytes.CutPrefix(sample, []byte("-"))
		whole, fraction, _ := bytes.Cut(digits, []byte("."))
		if len(whole) > 7 || len(fraction) > 9 || bytes.IndexAny(digits, "eE") >= 0 {
			return nil
		}
		var value int64
		for _, digit := range digits {
			if digit != '.' {
				value = value*10 + int64(digit-'0')
			}
		}
		for i := len(fraction); i < 9; i++ {
			value *= 10
		}
		if negative {
			value = -value
		}
		if minRaw == nil || value < low {
			low, minRaw = value, sample
		}
		if maxRaw == nil || value > high {
			high, maxRaw = value, sample
		}
		total += value
	}
	s.Min, s.Max = string(minRaw), string(maxRaw)
	return big.NewRat(total, 1_000_000_000)
}

func (s *VariableWindowStats) rationalSum(samples []byte) *big.Rat {
	var sum big.Rat
	var low, high *big.Rat
	for sample := range bytes.SplitSeq(samples, []byte(",")) {
		number, ok := jsonvalue.Number(string(sample))
		if !ok {
			return nil
		}
		if low == nil || number.Cmp(low) < 0 {
			low, s.Min = number, string(sample)
		}
		if high == nil || number.Cmp(high) > 0 {
			high, s.Max = number, string(sample)
		}
		sum.Add(&sum, number)
	}
	return &sum
}
