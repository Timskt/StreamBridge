// Package assets validates local scene media without exposing filesystem paths
// or starting background workers. Imports publish complete validated files.
package assets

import (
	"errors"
	"path/filepath"
	"strings"
)

// VideoInput returns FFmpeg input arguments restricted to a single local
// container format and generated staging filename.
func VideoInput(name string) (string, []string) {
	demuxer := "mov"
	switch strings.ToLower(filepath.Ext(name)) {
	case ".mkv":
		demuxer = "matroska"
	case ".ts":
		demuxer = "mpegts"
	}
	args := []string{"-protocol_whitelist", "file", "-format_whitelist", demuxer, "-f", demuxer,
		"-threads", "1", "-probesize", "8388608", "-analyzeduration", "3000000", "-max_streams", "8"}
	if demuxer == "mov" {
		args = append(args, "-enable_drefs", "0", "-use_absolute_path", "0")
	}
	return demuxer, append(args, "-i", name)
}

var (
	ErrDisabled         = errors.New("media assets require the standard edition")
	ErrNotConfigured    = errors.New("STREAMBRIDGE_ASSETS is not configured")
	ErrDirectory        = errors.New("asset directory is unavailable")
	ErrName             = errors.New("asset requires a plain local filename")
	ErrType             = errors.New("asset type is unsupported")
	ErrNotFound         = errors.New("asset was not found")
	ErrNotRegular       = errors.New("asset must be a regular file without symlinks")
	ErrInvalid          = errors.New("asset metadata exceeds limits or is invalid")
	ErrChanged          = errors.New("asset changed during inspection")
	ErrBusy             = errors.New("another media probe is running")
	ErrProbeUnavailable = errors.New("local ffprobe is unavailable")
	ErrProbeFailed      = errors.New("local ffprobe could not inspect the asset")
	ErrProbeTimeout     = errors.New("local ffprobe exceeded the time limit")
	ErrImportBusy       = errors.New("another media import is running")
	ErrReadBusy         = errors.New("media content readers are at capacity")
	ErrExists           = errors.New("asset filename already exists")
	ErrTooLarge         = errors.New("asset exceeds the file size limit")
	ErrQuota            = errors.New("asset directory is at capacity")
	ErrImportRead       = errors.New("asset import could not read the request")
	ErrImportWrite      = errors.New("asset import could not write the file")
	ErrImportPublish    = errors.New("asset import could not publish atomically")
	ErrInUse            = errors.New("asset is referenced by the current configuration")
	ErrVerifiedCleanup  = errors.New("optimized asset requires verified cleanup")
)

const (
	MaxEntries            = 128
	MaxDirectoryEntries   = 1024
	MaxFilenameBytes      = 128
	MaxImageBytes         = 8 << 20
	MaxImageHeaderBytes   = 1 << 20
	MaxTextBytes          = 1024
	MaxFontBytes          = 8 << 20
	MaxVideoBytes         = 256 << 20
	MaxDimension          = 4096
	MaxDurationSeconds    = 600
	MaxFPS                = 60
	MaxBitrate            = 64_000_000
	MaxProbeOutputBytes   = 32 << 10
	ProbeTimeoutSeconds   = 5
	MaxConcurrentProbes   = 1
	MaxConcurrentImports  = 1
	MaxConcurrentReads    = 2
	MaxDirectoryBytes     = 1 << 30
	ImportTimeoutSeconds  = 120
	ContentTimeoutSeconds = 30
	MaxProbeCacheEntries  = 32
	ProbeCacheSeconds     = 30
)

// Limits describes the catalog's bounded inspection budget. These defaults
// can evolve independently of the source and output streaming budgets.
type Limits struct {
	Entries           int   `json:"entries"`
	DirectoryEntries  int   `json:"directory_entries"`
	FilenameBytes     int   `json:"filename_bytes"`
	ImageBytes        int64 `json:"image_bytes"`
	ImageHeaderBytes  int64 `json:"image_header_bytes"`
	TextBytes         int64 `json:"text_bytes"`
	FontBytes         int64 `json:"font_bytes"`
	VideoBytes        int64 `json:"video_bytes"`
	Width             int   `json:"width"`
	Height            int   `json:"height"`
	DurationSeconds   int   `json:"duration_seconds"`
	FPS               int   `json:"fps"`
	Bitrate           int64 `json:"bitrate"`
	ProbeOutputBytes  int   `json:"probe_output_bytes"`
	ProbeSeconds      int   `json:"probe_seconds"`
	ConcurrentProbes  int   `json:"concurrent_probes"`
	ConcurrentImports int   `json:"concurrent_imports"`
	ConcurrentReads   int   `json:"concurrent_reads"`
	DirectoryBytes    int64 `json:"directory_bytes"`
	ImportSeconds     int   `json:"import_seconds"`
	ContentSeconds    int   `json:"content_seconds"`
}

func DefaultLimits() Limits {
	return Limits{
		Entries: MaxEntries, DirectoryEntries: MaxDirectoryEntries, FilenameBytes: MaxFilenameBytes,
		ImageBytes: MaxImageBytes, ImageHeaderBytes: MaxImageHeaderBytes,
		TextBytes: MaxTextBytes, FontBytes: MaxFontBytes, VideoBytes: MaxVideoBytes,
		Width: MaxDimension, Height: MaxDimension, DurationSeconds: MaxDurationSeconds,
		FPS: MaxFPS, Bitrate: MaxBitrate, ProbeOutputBytes: MaxProbeOutputBytes,
		ProbeSeconds: ProbeTimeoutSeconds, ConcurrentProbes: MaxConcurrentProbes,
		ConcurrentImports: MaxConcurrentImports, ConcurrentReads: MaxConcurrentReads,
		DirectoryBytes: MaxDirectoryBytes, ImportSeconds: ImportTimeoutSeconds, ContentSeconds: ContentTimeoutSeconds,
	}
}

type AudioTrack struct {
	Index      int    `json:"index"`
	Codec      string `json:"codec"`
	SampleRate int    `json:"sample_rate"`
	Channels   int    `json:"channels"`
}

// Metadata contains only selected media properties and a relative filename.
// Validated covers metadata and budgets. Rendering still needs to validate
// the opened bytes and the destination's codec and audio capabilities.
type Metadata struct {
	File                 string       `json:"file"`
	Kind                 string       `json:"kind"`
	MediaType            string       `json:"media_type"`
	SizeBytes            int64        `json:"size_bytes"`
	Validated            bool         `json:"validated"`
	ProbeRequired        bool         `json:"probe_required"`
	Issue                string       `json:"issue,omitempty"`
	Width                int          `json:"width,omitempty"`
	Height               int          `json:"height,omitempty"`
	DurationSeconds      float64      `json:"duration_seconds,omitempty"`
	VideoStartSeconds    float64      `json:"video_start_seconds,omitempty"`
	VideoDurationSeconds float64      `json:"video_duration_seconds,omitempty"`
	VideoRotation        int          `json:"video_rotation,omitempty"`
	VideoSampleAspect    float64      `json:"-"`
	FPS                  float64      `json:"fps,omitempty"`
	Bitrate              int64        `json:"bitrate,omitempty"`
	VideoCodec           string       `json:"video_codec,omitempty"`
	HasBFrames           int          `json:"has_b_frames,omitempty"`
	Audio                []AudioTrack `json:"audio,omitempty"`
}

type Inventory struct {
	Items     []Metadata `json:"items"`
	Truncated bool       `json:"truncated"`
}

type Usage struct {
	Bytes    int64 `json:"bytes"`
	Entries  int   `json:"entries"`
	Complete bool  `json:"complete"`
}
