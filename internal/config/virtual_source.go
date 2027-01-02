package config

import (
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// VirtualSource plays local assets on a channel clock or a private viewer
// clock. Program items cannot supply URLs, FFmpeg options or external paths.
type VirtualSource struct {
	File            string        `yaml:"file,omitempty" json:"file,omitempty"`
	Signal          string        `yaml:"signal,omitempty" json:"signal,omitempty"`
	Background      string        `yaml:"background,omitempty" json:"background,omitempty"`
	VideoMode       string        `yaml:"video_mode,omitempty" json:"video_mode,omitempty"`
	VideoCodec      string        `yaml:"video_codec,omitempty" json:"video_codec,omitempty"`
	StartMS         int           `yaml:"start_ms,omitempty" json:"start_ms,omitempty"`
	DurationMS      int           `yaml:"duration_ms,omitempty" json:"duration_ms,omitempty"`
	Playlist        []VirtualItem `yaml:"playlist,omitempty" json:"playlist,omitempty"`
	Order           string        `yaml:"order,omitempty" json:"order,omitempty"`
	Seed            int           `yaml:"seed,omitempty" json:"seed,omitempty"`
	Clock           string        `yaml:"clock,omitempty" json:"clock,omitempty"`
	PersistProgress bool          `yaml:"persist_progress,omitempty" json:"persist_progress,omitempty"`
	StartAt         string        `yaml:"start_at,omitempty" json:"start_at,omitempty"`
	EndAction       string        `yaml:"end_action,omitempty" json:"end_action,omitempty"`
	EndFile         string        `yaml:"end_file,omitempty" json:"end_file,omitempty"`
	EndSource       string        `yaml:"end_source,omitempty" json:"end_source,omitempty"`
	EndFilter       string        `yaml:"end_filter,omitempty" json:"end_filter,omitempty"`
	BackupFile      string        `yaml:"backup_file,omitempty" json:"backup_file,omitempty"`
	Fit             string        `yaml:"fit,omitempty" json:"fit,omitempty"`
	Audio           string        `yaml:"audio,omitempty" json:"audio,omitempty"`
	FPS             int           `yaml:"fps,omitempty" json:"fps,omitempty"`
	Width           int           `yaml:"width,omitempty" json:"width,omitempty"`
	Height          int           `yaml:"height,omitempty" json:"height,omitempty"`
	BitrateKbps     int           `yaml:"bitrate_kbps,omitempty" json:"bitrate_kbps,omitempty"`
}

const (
	MaxVirtualRateStarts = 100
	MaxVirtualRateWindow = 86400 // seconds
	MaxPersistedPrograms = 256
)

type VirtualItem struct {
	File       string               `yaml:"file,omitempty" json:"file,omitempty"`
	Source     string               `yaml:"source,omitempty" json:"source,omitempty"`
	Filter     string               `yaml:"filter,omitempty" json:"filter,omitempty"`
	Variables  ProgramVariables     `yaml:"variables,omitempty" json:"variables,omitempty"`
	Condition  *AppearanceCondition `yaml:"condition,omitempty" json:"condition,omitempty"`
	StartMS    int                  `yaml:"start_ms,omitempty" json:"start_ms,omitempty"`
	DurationMS int                  `yaml:"duration_ms,omitempty" json:"duration_ms,omitempty"`
	Repeat     int                  `yaml:"repeat,omitempty" json:"repeat,omitempty"`
	Weight     int                  `yaml:"weight,omitempty" json:"weight,omitempty"`
	SpeedPct   int                  `yaml:"speed_pct,omitempty" json:"speed_pct,omitempty"`
	VolumePct  *int                 `yaml:"volume_pct,omitempty" json:"volume_pct,omitempty"`
	FadeInMS   int                  `yaml:"fade_in_ms,omitempty" json:"fade_in_ms,omitempty"`
	FadeOutMS  int                  `yaml:"fade_out_ms,omitempty" json:"fade_out_ms,omitempty"`
	Crop       *VirtualCrop         `yaml:"crop,omitempty" json:"crop,omitempty"`
	Rotate     int                  `yaml:"rotate,omitempty" json:"rotate,omitempty"`
	Mirror     string               `yaml:"mirror,omitempty" json:"mirror,omitempty"`
	ValidFrom  string               `yaml:"valid_from,omitempty" json:"valid_from,omitempty"`
	ValidUntil string               `yaml:"valid_until,omitempty" json:"valid_until,omitempty"`
	Schedule   *Schedule            `yaml:"schedule,omitempty" json:"schedule,omitempty"`
	RateLimit  *VirtualRateLimit    `yaml:"rate_limit,omitempty" json:"rate_limit,omitempty"`
	Disabled   bool                 `yaml:"disabled,omitempty" json:"disabled,omitempty"`
}

// VirtualRateLimit limits the number of starts in a rolling elapsed-time window.
type VirtualRateLimit struct {
	Starts        int `yaml:"starts" json:"starts"`
	WindowSeconds int `yaml:"window_seconds" json:"window_seconds"`
}

func (r *VirtualRateLimit) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.MappingNode {
		return errors.New("rate_limit must have starts and window_seconds")
	}
	for i := 0; i < len(node.Content); i += 2 {
		key, value := node.Content[i], node.Content[i+1]
		if (key.Value != "starts" && key.Value != "window_seconds") || value.ShortTag() != "!!int" {
			return errors.New("rate_limit requires integer starts and window_seconds")
		}
	}
	type fields VirtualRateLimit
	return node.Decode((*fields)(r))
}

// Restricted entries must never be aliased as an unrestricted safe picture.
func (item VirtualItem) Restricted() bool {
	return item.ValidFrom != "" || item.ValidUntil != "" || item.Schedule != nil || item.RateLimit != nil || item.Condition != nil
}

func (item VirtualItem) AllowsUnfilteredStill() bool {
	return !item.Restricted() && item.Filter == ""
}

// A still can also be selected as a manual backup. Recreate the transport
// when that permission changes to revoke an already selected backup.
func (item VirtualItem) CanRebindProgramFilter(old VirtualItem) bool {
	return item.File != "" && item.File == old.File &&
		(!isVirtualStill(item.File) || item.AllowsUnfilteredStill() == old.AllowsUnfilteredStill())
}

// VirtualCrop is measured in file pixels for stills and in display-oriented
// pixels for video, before the item's own rotation, mirror and channel fit.
type VirtualCrop struct {
	X      int `yaml:"x,omitempty" json:"x,omitempty"`
	Y      int `yaml:"y,omitempty" json:"y,omitempty"`
	Width  int `yaml:"width" json:"width"`
	Height int `yaml:"height" json:"height"`
}

func (r VirtualCrop) Fits(width, height int) bool {
	return r.X >= 0 && r.Y >= 0 && r.Width > 0 && r.Height > 0 &&
		r.Width <= width && r.Height <= height && r.X <= width-r.Width && r.Y <= height-r.Height
}

func (r *VirtualCrop) UnmarshalYAML(node *yaml.Node) error {
	// yaml.v3 would otherwise truncate floating point values to integers.
	if node.Kind != yaml.MappingNode {
		return errors.New("crop must be a pixel rectangle")
	}
	for i := 0; i < len(node.Content); i += 2 {
		key, value := node.Content[i], node.Content[i+1]
		if key.Value != "x" && key.Value != "y" && key.Value != "width" && key.Value != "height" {
			return errors.New("unknown crop field")
		}
		if value.ShortTag() != "!!int" {
			return errors.New("crop fields require integer pixels")
		}
	}
	type rectangle VirtualCrop
	return node.Decode((*rectangle)(r))
}

// AssetFiles includes disabled entries, the ending still and backup still. A disabled item
// can be re-enabled without editing the file, so it still owns a reference.
func (v VirtualSource) AssetFiles() []string {
	files := make([]string, 0, len(v.Playlist)+3)
	if v.File != "" {
		files = append(files, v.File)
	}
	for _, item := range v.Playlist {
		if item.File != "" {
			files = append(files, item.File)
		}
	}
	if v.EndFile != "" {
		files = append(files, v.EndFile)
	}
	if v.BackupFile != "" {
		files = append(files, v.BackupFile)
	}
	return files
}

func (v VirtualSource) WithDefaults() VirtualSource {
	if v.Signal == "solid" && v.Background == "" {
		v.Background = "#000000"
	}
	if v.Clock == "" {
		v.Clock = "shared"
	}
	if v.EndAction == "" {
		v.EndAction = "loop"
	}
	if v.Fit == "" {
		v.Fit = "contain"
	}
	v.Playlist = slices.Clone(v.Playlist)
	if len(v.Playlist) != 0 && v.Order == "" {
		v.Order = "sequence"
	}
	if (v.Order == "shuffle" || v.Order == "weighted") && v.Seed == 0 {
		v.Seed = 1
	}
	for i := range v.Playlist {
		item := &v.Playlist[i]
		item.Variables = maps.Clone(item.Variables)
		if item.Condition != nil {
			if plan, err := item.Condition.Compile(); err == nil {
				item.Condition = plan.Rule.Variable
			}
		}
		if item.Repeat == 0 {
			item.Repeat = 1
		}
		if item.Weight == 0 && v.Order == "weighted" {
			item.Weight = 1
		}
		if item.SpeedPct == 0 && !isVirtualStill(item.File) {
			item.SpeedPct = 100
		}
		if item.VolumePct != nil {
			volume := *item.VolumePct
			item.VolumePct = &volume
		}
		if item.Crop != nil {
			crop := *item.Crop
			item.Crop = &crop
		}
		if item.RateLimit != nil {
			limit := *item.RateLimit
			item.RateLimit = &limit
		}
		if item.Schedule != nil {
			schedule := *item.Schedule
			schedule.Days = slices.Clone(schedule.Days)
			schedule.IncludeDates = slices.Clone(schedule.IncludeDates)
			schedule.ExcludeDates = slices.Clone(schedule.ExcludeDates)
			item.Schedule = &schedule
		}
	}
	if v.Audio == "" {
		v.Audio = "mute"
	}
	if v.VideoMode == "" {
		v.VideoMode = "encode"
	}
	if v.VideoMode == "copy" {
		// Zero requests the original stream parameters. Applying encoder
		// defaults here would silently require every input to be 720p10.
		return v
	}
	if v.VideoCodec == "" {
		v.VideoCodec = "h264"
	}
	if v.FPS == 0 {
		v.FPS = 10
	}
	if v.Width == 0 {
		v.Width = 1280
	}
	if v.Height == 0 {
		v.Height = 720
	}
	if v.BitrateKbps == 0 {
		v.BitrateKbps = 1500
	}
	return v
}

func (v VirtualSource) Validate() error {
	if len(v.Playlist) > 32 {
		return errors.New("virtual_source.playlist allows up to 32 items")
	}
	v = v.WithDefaults()
	if v.PersistProgress && (v.Clock != "resume" && v.Clock != "advance" || v.Signal != "" || v.VideoMode != "encode" ||
		len(v.Playlist) == 0 && isVirtualStill(v.File) && v.DurationMS == 0) {
		return errors.New("virtual_source.persist_progress requires a timed program with a resume or advance clock")
	}
	if v.Background != "" && (v.Signal != "solid" || !brandAccent.MatchString(v.Background)) {
		return errors.New("virtual_source.background requires a solid signal and #RRGGBB")
	}
	if v.Signal != "" {
		if v.Signal != "solid" && v.Signal != "bars" && v.Signal != "test" {
			return errors.New("virtual_source.signal must be solid, bars or test")
		}
		if len(v.Playlist) != 0 || v.File != "" || v.Order != "" || v.Seed != 0 || v.StartMS != 0 || v.DurationMS != 0 ||
			v.VideoMode != "encode" || v.EndAction != "loop" || v.BackupFile != "" {
			return errors.New("virtual_source.signal requires encode, loop and no file, playlist, clip or backup options")
		}
	} else if len(v.Playlist) == 0 {
		if v.Order != "" || v.Seed != 0 {
			return errors.New("virtual_source.order and seed require a playlist")
		}
		item := VirtualItem{File: v.File, StartMS: v.StartMS, DurationMS: v.DurationMS, Repeat: 1}
		if err := item.validate(v.EndAction == "loop"); err != nil {
			return fmt.Errorf("virtual_source.%w", err)
		}
	} else {
		if v.File != "" || v.StartMS != 0 || v.DurationMS != 0 {
			return errors.New("virtual_source.playlist cannot be combined with file, start_ms or duration_ms")
		}
		if v.Order != "sequence" && v.Order != "shuffle" && v.Order != "weighted" {
			return errors.New("virtual_source.order must be sequence, shuffle or weighted")
		}
		if v.Seed < 0 || v.Seed > 2147483647 || v.Order == "sequence" && v.Seed != 0 {
			return errors.New("virtual_source.seed must be 1 to 2147483647 with shuffle or weighted order")
		}
		enabled := false
		for i, item := range v.Playlist {
			if item.Weight < 0 || item.Weight > 100 || v.Order != "weighted" && item.Weight != 0 {
				return fmt.Errorf("virtual_source.playlist[%d].weight must be 1 to 100 with weighted order", i)
			}
			if err := item.validate(false); err != nil {
				return fmt.Errorf("virtual_source.playlist[%d].%w", i, err)
			}
			if item.Source != "" && (v.Clock == "viewer" || v.EndAction == "hold" || item.DurationMS*v.FPS < 1000) {
				return fmt.Errorf("virtual_source.playlist[%d].source needs at least one video frame and cannot use viewer or hold", i)
			}
			if _, err := item.CompileWindow(); err != nil {
				return fmt.Errorf("virtual_source.playlist[%d].%w", i, err)
			} else if !item.AllowsUnfilteredStill() && item.File != "" && (strings.EqualFold(v.BackupFile, item.File) || strings.EqualFold(v.EndFile, item.File)) {
				return fmt.Errorf("virtual_source.playlist[%d].file with limited availability or a filter cannot serve as the permanent backup or ending still", i)
			}
			if item.Source == "" && item.Filter != "" && v.Clock == "viewer" {
				return fmt.Errorf("virtual_source.playlist[%d].filter requires a shared program clock for file assets", i)
			}
			if item.RateLimit != nil && (v.Clock == "viewer" || v.EndAction == "hold") {
				return fmt.Errorf("virtual_source.playlist[%d].rate_limit requires a shared channel clock without a held ending frame", i)
			}
			if item.Condition != nil {
				if err := v.validateItemCondition(i, item); err != nil {
					return fmt.Errorf("virtual_source.playlist[%d].condition: %w", i, err)
				}
			}
			enabled = enabled || !item.Disabled
		}
		if !enabled {
			return errors.New("virtual_source.playlist needs at least one enabled item")
		}
	}
	if v.Clock == "wall" {
		if _, ok := parseAppearanceStart(v.StartAt); !ok {
			return errors.New("virtual_source.clock wall requires a valid RFC3339 start_at")
		}
	} else if v.StartAt != "" || v.Clock != "shared" && v.Clock != "resume" && v.Clock != "advance" && v.Clock != "viewer" {
		return errors.New("virtual_source.clock must be shared, viewer, resume, advance or wall with start_at")
	}
	if v.EndAction == "source" {
		if !validProgramInput(v.EndSource, v.EndFilter) || v.EndFile != "" || v.Clock == "viewer" {
			return errors.New("virtual_source.end_action source requires an end_source, optional end_filter, no end_file and a shared channel clock")
		}
	} else if v.EndSource != "" || v.EndFilter != "" {
		return errors.New("virtual_source.end_source and end_filter require end_action source")
	} else if v.EndAction == "image" {
		if !validAssetName(v.EndFile) || !isVirtualStill(v.EndFile) {
			return errors.New("virtual_source.end_file must be a PNG or JPEG asset")
		}
	} else if v.EndFile != "" || v.EndAction != "loop" && v.EndAction != "stop" && v.EndAction != "hold" {
		return errors.New("virtual_source.end_action must be loop, stop, hold, source with end_source or image with end_file")
	}
	if v.BackupFile != "" && (!validAssetName(v.BackupFile) || !isVirtualStill(v.BackupFile)) {
		return errors.New("virtual_source.backup_file must be a PNG or JPEG asset")
	}
	if v.Fit != "contain" && v.Fit != "cover" {
		return errors.New("virtual_source.fit must be contain or cover")
	}
	if v.Audio != "mute" && v.Audio != "g711a" && v.Audio != "g711u" {
		return errors.New("virtual_source.audio must be mute, g711a or g711u")
	}
	if v.VideoCodec != "" && v.VideoCodec != "h264" && v.VideoCodec != "h265" {
		return errors.New("virtual_source.video_codec must be h264 or h265")
	}
	if v.VideoMode == "copy" {
		if v.File == "" || isVirtualStill(v.File) || v.StartMS != 0 || v.DurationMS != 0 || v.EndAction != "loop" ||
			v.BackupFile != "" || v.Clock != "shared" && v.Clock != "viewer" {
			return errors.New("virtual_source.video_mode copy requires one complete video, loop, shared or viewer clock and no backup_file")
		}
		if v.Fit != "contain" || v.BitrateKbps != 0 {
			return errors.New("virtual_source.video_mode copy requires contain and no bitrate_kbps")
		}
		if (v.VideoCodec == "h265" || v.Audio != "mute") && !strings.HasSuffix(strings.ToLower(v.File), ".mkv") {
			return errors.New("virtual_source.video_mode copy with H.265 or G.711 requires an MKV asset")
		}
	} else if v.VideoMode != "encode" {
		return errors.New("virtual_source.video_mode must be encode or copy")
	}
	if v.FPS < 0 || v.FPS > 30 {
		return errors.New("virtual_source.fps must be between 1 and 30")
	}
	if v.Width != 0 && (v.Width < 16 || v.Width > 3840 || v.Width%2 != 0) ||
		v.Height != 0 && (v.Height < 16 || v.Height > 2160 || v.Height%2 != 0) {
		return errors.New("virtual_source dimensions must be even and between 16x16 and 3840x2160")
	}
	if v.Width*v.Height*v.FPS > 3840*2160*15 {
		return errors.New("virtual_source pixel rate exceeds 3840x2160 at 15 fps")
	}
	if v.VideoMode == "encode" && (v.BitrateKbps < 32 || v.BitrateKbps > 64000) {
		return errors.New("virtual_source.bitrate_kbps must be between 32 and 64000")
	}
	return nil
}

func (v VirtualSource) validateItemCondition(index int, item VirtualItem) error {
	if v.Clock == "viewer" {
		return errors.New("variable selection requires a shared program clock")
	}
	if _, err := item.Condition.Compile(); err != nil {
		return err
	}
	if item.Source != "" && item.Source == v.EndSource {
		return errors.New("a conditional program cannot serve as the permanent ending source")
	}
	for i, other := range v.Playlist {
		if i == index || other.Condition != nil {
			continue
		}
		if item.Source != "" && item.Source == other.Source || item.File != "" && strings.EqualFold(item.File, other.File) {
			return fmt.Errorf("playlist[%d] uses the same input without a condition", i)
		}
	}
	return nil
}

// VirtualWindow intersects absolute availability with a recurring local
// schedule. A nil window puts no time restriction on an item.
type VirtualWindow struct {
	from, until time.Time
	schedule    *ScheduleMatcher
}

func (item VirtualItem) CompileWindow() (*VirtualWindow, error) {
	if item.ValidFrom == "" && item.ValidUntil == "" && item.Schedule == nil {
		return nil, nil
	}
	var w VirtualWindow
	var ok bool
	if item.ValidFrom != "" {
		if w.from, ok = parseAppearanceStart(item.ValidFrom); !ok {
			return nil, errors.New("valid_from must be a valid RFC3339 timestamp")
		}
	}
	if item.ValidUntil != "" {
		if w.until, ok = parseAppearanceStart(item.ValidUntil); !ok || !w.from.Before(w.until) {
			return nil, errors.New("valid_until must be a valid RFC3339 timestamp after valid_from")
		}
	}
	if item.Schedule != nil {
		matcher, err := CompileSchedule(*item.Schedule)
		if err != nil {
			return nil, fmt.Errorf("schedule: %w", err)
		}
		w.schedule = matcher
	}
	return &w, nil
}

func (w *VirtualWindow) ActiveAt(now time.Time) bool {
	return w == nil || !now.Before(w.from) && (w.until.IsZero() || now.Before(w.until)) && (w.schedule == nil || w.schedule.ActiveAt(now))
}

// Change returns the current eligibility and the next instant it can change.
// A zero instant means that no future transition remains.
func (w *VirtualWindow) Change(now time.Time) (bool, time.Time) {
	if w == nil {
		return true, time.Time{}
	}
	if !w.until.IsZero() && !now.Before(w.until) {
		return false, time.Time{}
	}
	from, until := w.from, w.until
	if w.schedule != nil {
		at := now
		if at.Before(from) {
			at = from
		}
		start, end := w.schedule.Window(at)
		if start.IsZero() || !until.IsZero() && !start.Before(until) {
			return false, time.Time{}
		}
		if from.Before(start) {
			from = start
		}
		if until.IsZero() || end.Before(until) {
			until = end
		}
	}
	if now.Before(from) {
		return false, from
	}
	return true, until
}

// ValidateViewer keeps each private timeline owned by a single transport
// session. A permanent consumer or a shared transform has no viewer clock.
func (s Source) ValidateViewer(compositeInput bool) error {
	if s.VirtualSource == nil || s.VirtualSource.Clock != "viewer" {
		return nil
	}
	if compositeInput || s.Recording.Enabled() || s.History.Enabled || len(s.VirtualChannels) > 0 ||
		len(s.SRTOutputs) > 0 || len(s.WHIPOutputs) > 0 {
		return errors.New("virtual_source.clock viewer requires direct GB28181 or RTSP playback without shared channels, history, recording or composite")
	}
	for _, out := range s.RTSPOutputs {
		if out.PublishURL != "" || out.Filter != "" {
			return errors.New("virtual_source.clock viewer accepts only unfiltered RTSP server paths")
		}
	}
	for _, out := range s.Targets {
		if out.Filter != "" || len(out.VirtualChannels) != 0 {
			return errors.New("virtual_source.clock viewer requires an unfiltered direct GB28181 channel")
		}
	}
	return nil
}

func isVirtualStill(file string) bool {
	switch strings.ToLower(filepath.Ext(file)) {
	case ".png", ".jpg", ".jpeg":
		return true
	}
	return false
}

func validProgramInput(source, filter string) bool {
	return ValidAppearanceToken(source, 128) && (filter == "" || ValidAppearanceToken(filter, 128))
}

func (item VirtualItem) validate(infiniteStill bool) error {
	if err := item.validateProgramVariables(); err != nil {
		return err
	}
	if item.Source != "" {
		if !validProgramInput(item.Source, item.Filter) || item.File != "" || item.StartMS != 0 || item.DurationMS < 1 || item.SpeedPct != 100 {
			return errors.New("source requires a plain source id, optional filter, positive duration_ms, normal speed, no file or start_ms")
		}
	} else if !validAssetName(item.File) {
		return errors.New("file must be a plain asset filename")
	} else if item.Filter != "" && !ValidAppearanceToken(item.Filter, 128) {
		return errors.New("file filter requires a plain filter id")
	}
	if item.StartMS < 0 || item.StartMS >= 600000 || item.DurationMS < 0 || item.DurationMS > 600000-item.StartMS {
		return errors.New("start_ms and duration_ms must fit within 10 minutes")
	}
	if item.Repeat < 1 || item.Repeat > 100 {
		return errors.New("repeat must be between 1 and 100")
	}
	if item.FadeInMS < 0 || item.FadeInMS > 5000 || item.FadeOutMS < 0 || item.FadeOutMS > 5000 {
		return errors.New("fade_in_ms and fade_out_ms must be between 0 and 5000")
	}
	if item.Crop != nil && (item.Source != "" || !item.Crop.Fits(4096, 4096)) {
		return errors.New("crop requires a file and an integer pixel rectangle within 4096x4096")
	}
	if r := item.RateLimit; r != nil && (item.Source != "" || r.Starts < 1 || r.Starts > MaxVirtualRateStarts || r.WindowSeconds < 1 || r.WindowSeconds > MaxVirtualRateWindow) {
		return errors.New("rate_limit requires a file, 1 to 100 starts and a 1 to 86400 second window")
	}
	if item.Rotate != 0 && item.Rotate != 90 && item.Rotate != 180 && item.Rotate != 270 {
		return errors.New("rotate must be 0, 90, 180 or 270 degrees clockwise")
	}
	if item.Mirror != "" && item.Mirror != "none" && item.Mirror != "horizontal" && item.Mirror != "vertical" && item.Mirror != "both" {
		return errors.New("mirror must be none, horizontal, vertical or both")
	}
	if item.SpeedPct != 0 && (item.SpeedPct < 50 || item.SpeedPct > 200) {
		return errors.New("speed_pct must be between 50 and 200")
	}
	if item.VolumePct != nil && (*item.VolumePct < 0 || *item.VolumePct > 200) {
		return errors.New("volume_pct must be between 0 and 200")
	}
	if item.Source != "" {
		return nil
	}
	if isVirtualStill(item.File) {
		if item.SpeedPct != 0 || item.VolumePct != nil {
			return errors.New("speed_pct and volume_pct require video")
		}
		if item.StartMS != 0 || !infiniteStill && item.DurationMS == 0 {
			return errors.New("image requires zero start_ms and a positive duration_ms unless permanently looped")
		}
		return nil
	}
	switch strings.ToLower(filepath.Ext(item.File)) {
	case ".mp4", ".mkv", ".ts":
		return nil
	}
	return errors.New("file must be PNG, JPEG, MP4, MKV or TS")
}
