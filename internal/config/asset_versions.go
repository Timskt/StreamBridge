package config

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
)

const (
	MaxAssetVersionFamilies  = 128
	MaxAssetPreviousVersions = 8
)

// AssetFamily is local rollback metadata. Only Current.File is linked to the
// family ID for new consumers. Previous entries pin immutable files for undo,
// and can also be the current file of a different family after a selective fork.
type AssetFamily struct {
	ID       string         `yaml:"id" json:"id"`
	Current  AssetVersion   `yaml:"current" json:"current"`
	Previous []AssetVersion `yaml:"previous,omitempty" json:"previous,omitempty"`
}

type AssetVersion struct {
	File   string `yaml:"file" json:"file"`
	SHA256 string `yaml:"sha256" json:"sha256"`
}

// AssetVersionFamily compares the old filename in the OLD config with the new
// filename in the NEW config. An untracked literal path already has a stable
// implicit ID. Its first full replacement stores this same ID. Replacing only
// selected references forks a fresh family derived from the new filename.
// Previous is deliberately excluded because forks may share rollback files.
func (cfg Config) AssetVersionFamily(filename string) string {
	if filename == "" {
		return ""
	}
	for _, family := range cfg.AssetVersions {
		if strings.EqualFold(family.Current.File, filename) {
			return family.ID
		}
	}
	return initialAssetFamilyID(filename)
}

func initialAssetFamilyID(filename string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(filename)))
	return "asset-" + hex.EncodeToString(sum[:16])
}

// AssetVersionSuccessor also recognises a selective fork, so an active clip
// can finish its old immutable file even when only that layer was replaced.
func (cfg Config) AssetVersionSuccessor(oldFile, newFile string) bool {
	for _, f := range cfg.AssetVersions {
		if strings.EqualFold(f.Current.File, newFile) {
			for _, v := range f.Previous {
				if strings.EqualFold(v.File, oldFile) {
					return true
				}
			}
		}
	}
	return false
}

func (cfg Config) AssetVersionPinned(name string) bool {
	for _, f := range cfg.AssetVersions {
		if strings.EqualFold(f.Current.File, name) {
			return true
		}
		for _, v := range f.Previous {
			if strings.EqualFold(v.File, name) {
				return true
			}
		}
	}
	return false
}

func (cfg Config) ValidateAssetVersions() error {
	if len(cfg.AssetVersions) == 0 {
		return nil
	}
	invalid := errors.New("invalid asset_versions identity, file, digest or version budget")
	if len(cfg.AssetVersions) > MaxAssetVersionFamilies {
		return invalid
	}
	ids := make(map[string]bool)
	current := make(map[string]bool)
	digests := make(map[string]string)
	for _, f := range cfg.AssetVersions {
		name := strings.ToLower(f.Current.File)
		if ids[f.ID] || current[name] || len(f.Previous) > MaxAssetPreviousVersions || !strings.HasPrefix(f.ID, "asset-") || !validAssetHex(strings.TrimPrefix(f.ID, "asset-"), 32) {
			return invalid
		}
		ids[f.ID], current[name] = true, true
		seen := make(map[string]bool)
		kind := assetVersionKind(f.Current.File)
		if kind == "" {
			return invalid
		}
		check := func(v AssetVersion) bool {
			key := strings.ToLower(v.File)
			if seen[key] || assetVersionKind(v.File) != kind || !validAssetHex(v.SHA256, 64) || digests[key] != "" && digests[key] != v.SHA256 {
				return false
			}
			seen[key] = true
			digests[key] = v.SHA256
			return true
		}
		if !check(f.Current) {
			return invalid
		}
		for _, v := range f.Previous {
			if !check(v) {
				return invalid
			}
		}
	}
	return nil
}

func validAssetHex(value string, n int) bool {
	if len(value) != n || strings.ToLower(value) != value {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func assetVersionKind(file string) string {
	if !validAssetName(file) {
		return ""
	}
	i := strings.LastIndexByte(file, '.')
	if i < 1 {
		return ""
	}
	switch strings.ToLower(file[i:]) {
	case ".png", ".jpg", ".jpeg":
		return "image"
	case ".mp4", ".mkv", ".ts":
		return "video"
	}
	return ""
}
