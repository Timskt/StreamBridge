package virtualsource

import (
	"crypto/sha256"
	"errors"
	"slices"
	"strings"

	"streambridge/internal/config"
	"streambridge/internal/status"
)

// ProgramCommand controls the shared channel. ItemIndex is the one-based
// configuration index, including disabled items when counting positions.
type ProgramCommand struct {
	Action          string          `json:"action"`
	ItemIndex       int             `json:"item_index,omitempty"`
	PositionMS      *int64          `json:"position_ms,omitempty"`
	BackupFile      string          `json:"backup_file,omitempty"`
	ControlRevision string          `json:"control_revision,omitempty"`
	Takeover        bool            `json:"takeover,omitempty"`
	Operator        ProgramOperator `json:"-"`
}

// ProgramOperator is supplied by the authenticated transport, never by JSON.
type ProgramOperator struct {
	Credential [sha256.Size]byte
	LeaseToken string
}

// A newly issued token is returned only to its requester. Snapshots never
// contain it, including authenticated reads by the current owner.
type ProgramResult struct {
	status.VirtualProgram
	LeaseToken string `json:"lease_token,omitempty"`
}

// ProgramBackupFile resolves a live override to an existing configuration
// reference so the asset library can protect it from edits and deletion.
func ProgramBackupFile(spec config.VirtualSource, file string) (string, error) {
	if file == "" {
		file = spec.BackupFile
	}
	if file == "" {
		file = spec.EndFile
	}
	if !imageFile(file) || !slices.Contains(spec.AssetFiles(), file) {
		return "", ErrProgramCommand
	}
	for _, item := range spec.Playlist {
		if strings.EqualFold(item.File, file) && !item.AllowsUnfilteredStill() {
			return "", ErrProgramCommand
		}
	}
	return file, nil
}

func imageFile(name string) bool {
	name = strings.ToLower(name)
	return strings.HasSuffix(name, ".png") || strings.HasSuffix(name, ".jpg") || strings.HasSuffix(name, ".jpeg")
}

var (
	ErrProgramCommand     = errors.New("invalid virtual program command")
	ErrProgramUnavailable = errors.New("virtual program control is unavailable")
	ErrProgramLocked      = errors.New("another operator holds the program lease")
	ErrProgramLeaseLost   = errors.New("program lease is no longer valid")
	ErrProgramConflict    = errors.New("program control revision has changed")
	ErrViewerClock        = errors.New("virtual source requires the viewer clock for independent playback")
	ErrViewerCapacity     = errors.New("virtual source viewer capacity exhausted")
	ErrClipCrop           = errors.New("virtual crop exceeds the displayed asset dimensions")
)
