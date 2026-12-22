// Package overlaydata renders a bounded JSON sensor snapshot into plain
// text. Neither the JSON nor its selected values become FFmpeg arguments.
package overlaydata

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"

	"streambridge/internal/config"
)

const MaxBytes = 1024

type Object map[string]any

func Parse(raw []byte) (Object, error) {
	var object Object
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if len(raw) > MaxBytes || !utf8.Valid(raw) || decoder.Decode(&object) != nil || object == nil || decoder.Decode(new(any)) != io.EOF {
		return nil, errors.New("overlay data must be a UTF-8 JSON object up to 1024 bytes")
	}
	return object, nil
}

// Text emits a single space for missing or out-of-range values. drawtext
// reloads non-empty files, including when a threshold just turned inactive.
func (o Object) Text(d *config.OverlayData) string {
	var value any = map[string]any(o)
	for key := range strings.SplitSeq(d.Field, ".") {
		obj, _ := value.(map[string]any)
		value = obj[key]
	}
	var text string
	switch v := value.(type) {
	case string:
		text = v
	case bool:
		text = strconv.FormatBool(v)
	case json.Number:
		text = v.String()
	default:
		return " "
	}
	if d.Min != nil || d.Max != nil {
		number, ok := value.(json.Number)
		if !ok {
			return " "
		}
		n, err := number.Float64()
		if err != nil || d.Min != nil && n < *d.Min || d.Max != nil && n >= *d.Max {
			return " "
		}
	}
	if text == "" || strings.IndexByte(text, 0) >= 0 || len(text)+len(d.Prefix)+len(d.Suffix) > MaxBytes {
		return " "
	}
	return d.Prefix + text + d.Suffix
}
