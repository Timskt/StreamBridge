package recording

import (
	"errors"
	"time"
)

const MaxCatalogPage = 100

var (
	ErrRecordingUnavailable = errors.New("recording catalog is unavailable")
	ErrRecordingNotFound    = errors.New("completed recording not found")
	ErrRecordingQuery       = errors.New("invalid recording catalog query")
	ErrRecordingScanBudget  = errors.New("recording directory exceeds its scan budget")
)

// File is the public metadata for a completed segment. StartedAt is the UTC
// time the recorder created the segment, taken from its filename.
type File struct {
	Name      string    `json:"name"`
	Kind      string    `json:"kind"`
	Size      int64     `json:"size"`
	StartedAt time.Time `json:"started_at"`
}

type CatalogPage struct {
	Files      []File `json:"files"`
	NextBefore string `json:"next_before,omitempty"`
}
