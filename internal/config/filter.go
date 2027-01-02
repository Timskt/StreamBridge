package config

import (
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// A Filter describes one shared H.264 rendition of a source. Layers run in
// order, using pixels in the current image. Final scaling runs after them.
type Filter struct {
	Enhancement        *Enhancement    `yaml:"enhancement,omitempty" json:"enhancement,omitempty"`
	Appearance         *AppearanceRule `yaml:"appearance,omitempty" json:"appearance,omitempty"`
	ID                 string          `yaml:"id" json:"id"`
	Encoder            string          `yaml:"encoder,omitempty" json:"encoder"`
	Width              int             `yaml:"width,omitempty" json:"width"`
	Height             int             `yaml:"height,omitempty" json:"height"`
	FPS                int             `yaml:"fps,omitempty" json:"fps"`
	BitrateKbps        int             `yaml:"bitrate_kbps,omitempty" json:"bitrate_kbps"`
	VAAPIQP            int             `yaml:"vaapi_qp,omitempty" json:"vaapi_qp,omitempty"`
	GOP                int             `yaml:"gop,omitempty" json:"gop"`
	Mute               bool            `yaml:"mute,omitempty" json:"mute"`
	PlaceholderSeconds int             `yaml:"placeholder_seconds,omitempty" json:"placeholder_seconds"`
	Layers             []FilterLayer   `yaml:"layers,omitempty" json:"layers"`
	Scenes             []FilterScene   `yaml:"scenes,omitempty" json:"scenes,omitempty"`
	DirectorScenes     []DirectorScene `yaml:"director_scenes,omitempty" json:"director_scenes,omitempty"`
	OutputMotions      []OutputMotion  `yaml:"output_motions,omitempty" json:"output_motions,omitempty"`
	// DirectorAudio is the winning run-time policy. Keep Mute as the audio
	// baseline to restore after a finite asset or mixed track ends.
	DirectorAudio string `yaml:"-" json:"-"`
	// Motion describes the current run only. A library entry never starts on
	// configuration apply or restart.
	Motion *MotionPlayback `yaml:"-" json:"-"`
}

// Matching scenes add layers in declaration order after the permanent layers.
// A scene cannot remove a baseline mask or replace the output settings.
type FilterScene struct {
	Schedule Schedule      `yaml:"schedule" json:"schedule"`
	Layers   []FilterLayer `yaml:"layers" json:"layers"`
}

// AllLayers includes inactive scenes for asset checks and overlay updates.
func (f Filter) AllLayers() []FilterLayer {
	layers := slices.Clip(f.Layers)
	for _, scene := range f.Scenes {
		layers = append(layers, scene.Layers...)
	}
	for _, scene := range f.DirectorScenes {
		layers = append(layers, scene.Layers...)
	}
	return layers
}

// ReferencesAsset also protects inactive layers and fonts. Use the same
// conservative comparison on case-sensitive and case-insensitive volumes.
func (c *Config) ReferencesAsset(name string) bool {
	if name == "" {
		return false
	}
	if c.AssetVersionPinned(name) || c.Branding.References(name) {
		return true
	}
	for _, source := range c.Sources {
		if source.VirtualSource != nil {
			for _, file := range source.VirtualSource.AssetFiles() {
				if strings.EqualFold(file, name) {
					return true
				}
			}
		}
	}
	for _, filter := range c.Filters {
		if filter.Enhancement != nil && strings.EqualFold(filter.Enhancement.ReferenceFile, name) {
			return true
		}
		for _, layer := range filter.AllLayers() {
			if strings.EqualFold(layer.File, name) || strings.EqualFold(layer.Font, name) {
				return true
			}
		}
	}
	return false
}

// HasAnimatedLayers lets callers avoid retaining animation state when every
// active and scheduled rendition contains only static layers.
func (f Filter) HasAnimatedLayers() bool {
	for _, layer := range f.AllLayers() {
		if layer.Keyframes != nil {
			return true
		}
	}
	return false
}

type FilterLayer struct {
	Appearance      *AppearanceRule `yaml:"appearance,omitempty" json:"appearance,omitempty"`
	VideoLoop       bool            `yaml:"-" json:"-"`
	AppearanceEpoch uint64          `yaml:"-" json:"-"`
	PlaybackEpoch   uint64          `yaml:"-" json:"-"`
	Type            string          `yaml:"type" json:"type"`
	Audio           string          `yaml:"audio,omitempty" json:"audio,omitempty"`
	Group           string          `yaml:"group,omitempty" json:"group,omitempty"`
	Disabled        bool            `yaml:"disabled,omitempty" json:"disabled"`
	FullFrame       bool            `yaml:"full_frame,omitempty" json:"full_frame,omitempty"`
	X               int             `yaml:"x,omitempty" json:"x"`
	Y               int             `yaml:"y,omitempty" json:"y"`
	XPercent        *float64        `yaml:"x_percent,omitempty" json:"x_percent,omitempty"`
	YPercent        *float64        `yaml:"y_percent,omitempty" json:"y_percent,omitempty"`
	Anchor          string          `yaml:"anchor,omitempty" json:"anchor,omitempty"`
	Opacity         *float64        `yaml:"opacity,omitempty" json:"opacity,omitempty"`
	Keyframes       *LayerKeyframes `yaml:"keyframes,omitempty" json:"keyframes,omitempty"`
	Font            string          `yaml:"font,omitempty" json:"font,omitempty"`
	Width           int             `yaml:"width,omitempty" json:"width"`
	Height          int             `yaml:"height,omitempty" json:"height"`
	Text            string          `yaml:"text,omitempty" json:"text"`
	File            string          `yaml:"file,omitempty" json:"file"`
	Data            *OverlayData    `yaml:"data,omitempty" json:"data,omitempty"`
	Widget          *CanvasWidget   `yaml:"widget,omitempty" json:"widget,omitempty"`
	Color           string          `yaml:"color,omitempty" json:"color"`
	Size            int             `yaml:"size,omitempty" json:"size"`
	Angle           int             `yaml:"angle,omitempty" json:"angle"`
	Brightness      float64         `yaml:"brightness,omitempty" json:"brightness"`
	Contrast        float64         `yaml:"contrast,omitempty" json:"contrast"`
	Saturation      float64         `yaml:"saturation,omitempty" json:"saturation"`
}

// LayerKeyframes runs on the current filter worker's presentation timeline.
// OffsetMS delays a layer track relative to the worker's first input frame.
// Loops is the total play count, with zero and one both playing once. The last
// frame remains in effect after the last loop. Text, clock, image and crop
// layers can carry keyframes. Scale and rotation are image-only. Crop
// animations pan inside a fixed output size.
type LayerKeyframes struct {
	OffsetMS int             `yaml:"offset_ms,omitempty" json:"offset_ms,omitempty"`
	Loops    int             `yaml:"loops,omitempty" json:"loops,omitempty"`
	Frames   []LayerKeyframe `yaml:"frames" json:"frames"`
}

// X and Y are normalized anchor coordinates in the picture after preceding
// transformations. On crop layers they are normalized pan positions over the
// available travel range. Scale and Rotation apply to image layers. Omitted
// values inherit the previous keyframe or the static layer configuration.
// Ease controls the transition to the following frame. Bezier supplies the
// two vertical control points when Ease is "bezier".
type LayerKeyframe struct {
	AtMS     int             `yaml:"at_ms" json:"at_ms"`
	X        *float64        `yaml:"x,omitempty" json:"x,omitempty"`
	Y        *float64        `yaml:"y,omitempty" json:"y,omitempty"`
	Opacity  *float64        `yaml:"opacity,omitempty" json:"opacity,omitempty"`
	Scale    *float64        `yaml:"scale,omitempty" json:"scale,omitempty"`
	Rotation *float64        `yaml:"rotation,omitempty" json:"rotation,omitempty"`
	Ease     string          `yaml:"ease,omitempty" json:"ease,omitempty"`
	Bezier   *KeyframeBezier `yaml:"bezier,omitempty" json:"bezier,omitempty"`
}

// Control points are ordered percentages on each axis. Omitting both time
// coordinates preserves the original linear parameterization exactly.
type KeyframeBezier struct {
	X1 *int `yaml:"x1,omitempty" json:"x1,omitempty"`
	X2 *int `yaml:"x2,omitempty" json:"x2,omitempty"`
	Y1 int  `yaml:"y1" json:"y1"`
	Y2 int  `yaml:"y2" json:"y2"`
}

func ValidateFilter(f Filter) error {
	_, err := CompileFilter(f)
	return err
}

// FilterPlan resolves one immutable template without loading time zones in
// the media path. A plan can be shared across worker restarts.
type FilterPlan struct {
	template Filter
	windows  []*ScheduleMatcher
}

func CompileFilter(f Filter) (*FilterPlan, error) {
	if err := validateTemplate(f); err != nil {
		return nil, err
	}
	plan := &FilterPlan{template: f}
	for i, scene := range f.Scenes {
		window, err := CompileSchedule(scene.Schedule)
		if err != nil {
			return nil, fmt.Errorf("filter %q scene %d schedule: %w", f.ID, i+1, err)
		}
		plan.windows = append(plan.windows, window)
	}
	return plan, nil
}

func (p *FilterPlan) Scheduled() bool { return len(p.windows) > 0 }

func (p *FilterPlan) At(now time.Time) Filter {
	active := p.template
	active.Scenes = nil
	active.DirectorScenes = nil
	active.OutputMotions = nil
	active.Layers = slices.Clip(active.Layers)
	for i, window := range p.windows {
		if window.ActiveAt(now) {
			for _, layer := range p.template.Scenes[i].Layers {
				if !layer.Disabled {
					active.Layers = append(active.Layers, layer)
				}
			}
		}
	}
	return active
}

func validateTemplate(f Filter) error {
	if err := f.Enhancement.validate(); err != nil {
		return err
	}
	if e := f.Enhancement; e != nil && (e.Stabilize || e.Model != "") {
		for _, layer := range f.AllLayers() {
			if layer.Type == "mask" || layer.Type == "blur" || layer.Type == "mosaic" {
				return errors.New("stabilization and model processing cannot precede privacy layers")
			}
		}
	}
	if err := validateOutputMotions(f.OutputMotions); err != nil {
		return err
	}
	if f.Motion != nil {
		if err := f.Motion.Validate(); err != nil {
			return err
		}
	}
	if err := validateDirectorScenes(f.DirectorScenes); err != nil {
		return err
	}
	if err := f.validateAppearances(); err != nil {
		return err
	}
	if err := validatePrivacyLayerOrder(f.Layers, f.Scenes, f.DirectorScenes); err != nil {
		return err
	}
	if !safeSIPToken.MatchString(f.ID) {
		return errors.New("filter requires an id with letters, digits, dots, underscores or hyphens")
	}
	switch f.Encoder {
	case "", "libx264", "h264_nvenc", "h264_vaapi", "h264_v4l2m2m", "h264_videotoolbox", "h264_qsv", "h264_rkmpp":
	default:
		return errors.New("filter encoder must be libx264, h264_nvenc, h264_vaapi, h264_v4l2m2m, h264_videotoolbox, h264_qsv or h264_rkmpp")
	}
	for _, dimension := range []int{f.Width, f.Height} {
		if dimension != 0 && (dimension < 16 || dimension > 8192 || dimension%2 != 0) {
			return errors.New("filter width and height must be even, 16-8192 or 0 for automatic sizing")
		}
	}
	if f.FPS < 0 || f.FPS > 120 || f.GOP < 0 || f.GOP > 1200 {
		return errors.New("filter fps must be 0-120 and gop 0-1200")
	}
	if f.PlaceholderSeconds < 0 || f.PlaceholderSeconds > 3600 {
		return errors.New("filter placeholder_seconds must be 0-3600")
	}
	if f.BitrateKbps != 0 && (f.BitrateKbps < 32 || f.BitrateKbps > 200000) {
		return errors.New("filter bitrate_kbps must be 32-200000 or 0 for the default")
	}
	if f.VAAPIQP != 0 && (f.Encoder != "h264_vaapi" || f.VAAPIQP < 1 || f.VAAPIQP > 51 || f.BitrateKbps != 0) {
		return errors.New("vaapi_qp requires h264_vaapi, a value of 1 to 51 and no bitrate_kbps")
	}
	count := len(f.Layers)
	for i, scene := range f.Scenes {
		if len(scene.Layers) == 0 {
			return fmt.Errorf("filter %q scene %d requires at least one layer", f.ID, i+1)
		}
		count += len(scene.Layers)
	}
	for _, scene := range f.DirectorScenes {
		count += len(scene.Layers)
	}
	videoLayers := 0
	for _, layer := range f.AllLayers() {
		if !layer.Disabled && layer.Type == "video" {
			videoLayers++
		}
	}
	if videoLayers > 1 {
		return errors.New("a filter can use at most one video scene layer")
	}
	if count > 32 {
		return errors.New("filter supports up to 32 layers across the baseline and all scenes")
	}
	for i, layer := range f.Layers {
		if err := validateLayer(layer); err != nil {
			return fmt.Errorf("filter %q layer %d: %w", f.ID, i+1, err)
		}
	}
	for i, scene := range f.Scenes {
		for j, layer := range scene.Layers {
			if err := validateLayer(layer); err != nil {
				return fmt.Errorf("filter %q scene %d layer %d: %w", f.ID, i+1, j+1, err)
			}
		}
	}
	if err := f.validateWidgetBudget(); err != nil {
		return err
	}
	variableFiles := make(map[string]string)
	for _, layer := range f.AllLayers() {
		if layer.Data == nil || layer.Data.Variable == "" {
			continue
		}
		if layer.Type != "text" || !strings.EqualFold(filepath.Ext(layer.File), ".json") {
			return errors.New("variable bindings require a text layer with a JSON file")
		}
		// Asset names are ASCII. Reject ambiguous bindings on case-insensitive volumes.
		asset := strings.ToLower(layer.File)
		if previous, exists := variableFiles[asset]; exists && previous != layer.Data.Variable {
			return errors.New("each JSON asset can be bound to only one variable per filter")
		}
		variableFiles[asset] = layer.Data.Variable
	}
	return nil
}

func validatePrivacyLayerOrder(base []FilterLayer, scenes []FilterScene, directorScenes []DirectorScene) error {
	validate := func(layers []FilterLayer) error {
		masked := false
		for _, layer := range layers {
			if layer.Type == "mask" {
				masked = true
			}
			if masked && (layer.Type == "image" || layer.Type == "video") && layer.FullFrame {
				return errors.New("full_frame media cannot follow a privacy mask")
			}
		}
		return nil
	}
	combined := slices.Clone(base)
	for _, scene := range scenes {
		combined = append(combined, scene.Layers...)
	}
	if err := validate(combined); err != nil {
		return err
	}
	for _, scene := range directorScenes {
		combined := append(slices.Clone(base), scene.Layers...)
		if err := validate(combined); err != nil {
			return fmt.Errorf("director scene %q: %w", scene.ID, err)
		}
	}
	preDirectorMasks := hasPrivacyMask(base)
	for _, scene := range scenes {
		preDirectorMasks = preDirectorMasks || hasPrivacyMask(scene.Layers)
	}
	for i, scene := range directorScenes {
		if !hasFullFrameMedia(scene.Layers) {
			continue
		}
		if preDirectorMasks {
			return fmt.Errorf("director scene %q: full_frame media cannot follow a privacy mask", scene.ID)
		}
		for j, other := range directorScenes {
			if i != j && hasPrivacyMask(other.Layers) {
				return fmt.Errorf("director scene %q: a full_frame image cannot be combined with privacy masks in another scene", scene.ID)
			}
		}
	}
	return nil
}

func hasPrivacyMask(layers []FilterLayer) bool {
	for _, layer := range layers {
		if !layer.Disabled && layer.Type == "mask" {
			return true
		}
	}
	return false
}

func hasFullFrameMedia(layers []FilterLayer) bool {
	for _, layer := range layers {
		if !layer.Disabled && (layer.Type == "image" || layer.Type == "video") && layer.FullFrame {
			return true
		}
	}
	return false
}

func validateLayer(l FilterLayer) error {
	if len(l.Group) > 64 || !utf8.ValidString(l.Group) || strings.TrimSpace(l.Group) != l.Group || strings.IndexFunc(l.Group, unicode.IsControl) >= 0 {
		return errors.New("group must be up to 64 UTF-8 bytes without surrounding whitespace or control characters")
	}
	if l.Audio != "" && (l.Type != "video" || !validSceneAudio(l.Audio)) {
		return errors.New("audio requires a video layer and must be camera, mute, asset or mix")
	}
	if l.X < 0 || l.X > 8192 || l.Y < 0 || l.Y > 8192 || l.Width < 0 || l.Width > 8192 || l.Height < 0 || l.Height > 8192 {
		return errors.New("coordinates and dimensions must be 0-8192")
	}
	if l.Color != "" && (len(l.Color) != 7 || l.Color[0] != '#' || strings.Trim(l.Color[1:], "0123456789abcdefABCDEF") != "") {
		return errors.New("color must be #RRGGBB")
	}
	if len(l.Text) > 1024 || !utf8.ValidString(l.Text) || strings.IndexByte(l.Text, 0) >= 0 {
		return errors.New("text must be up to 1024 bytes of UTF-8 without NUL")
	}
	if l.File != "" && !validAssetName(l.File) {
		return errors.New("file must be a plain asset filename")
	}
	if l.Data != nil {
		if l.Type != "text" || l.Text != "" || !strings.EqualFold(filepath.Ext(l.File), ".json") {
			return errors.New("data requires a text layer with a .json file and no literal text")
		}
		if err := l.Data.validate(); err != nil {
			return err
		}
	}
	if err := validateWidgetLayer(l); err != nil {
		return err
	}
	if l.FullFrame {
		if l.Type != "mask" && l.Type != "image" && l.Type != "video" {
			return errors.New("full_frame is only supported on a privacy mask, background image or video scene")
		}
		if l.X != 0 || l.Y != 0 || l.Width != 0 || l.Height != 0 || l.XPercent != nil || l.YPercent != nil || l.Anchor != "" {
			return errors.New("full_frame layers cannot define coordinates or dimensions")
		}
		if (l.Type == "image" || l.Type == "video") && (l.Opacity != nil || l.Keyframes != nil) {
			return errors.New("full_frame media do not support opacity or keyframes")
		}
		if (l.Type == "image" || l.Type == "video") && l.File == "" {
			return errors.New("full_frame media requires an asset filename")
		}
	}
	if l.Font != "" {
		if l.Type != "text" && l.Type != "clock" && l.Type != "widget" || !validAssetName(l.Font) {
			return errors.New("font must be a plain asset filename on a text, clock or widget layer")
		}
		switch strings.ToLower(filepath.Ext(l.Font)) {
		case ".ttf", ".ttc", ".otf":
		default:
			return errors.New("font must be a .ttf, .ttc or .otf asset")
		}
	}
	if err := validatePlacement(l); err != nil {
		return err
	}
	if err := validateLayerKeyframes(l); err != nil {
		return err
	}
	for _, v := range []float64{l.Brightness, l.Contrast, l.Saturation} {
		if math.IsNaN(v) || v < -1 || v > 1 {
			return errors.New("brightness, contrast and saturation must be between -1 and 1")
		}
	}
	switch l.Type {
	case "text", "clock":
		if l.Size != 0 && (l.Size < 8 || l.Size > 256) {
			return errors.New("font size must be 8-256 or 0 for the default")
		}
		if l.Type == "text" && l.Data == nil && ((l.File == "") == (l.Text == "") || l.File != "" && !strings.EqualFold(filepath.Ext(l.File), ".txt")) {
			return errors.New("text requires either literal text or a .txt asset")
		}
	case "image":
		switch strings.ToLower(filepath.Ext(l.File)) {
		case ".png", ".jpg", ".jpeg":
		default:
			return errors.New("image requires a PNG or JPEG asset")
		}
	case "video":
		if !l.FullFrame {
			return errors.New("video scene layers require full_frame")
		}
		switch strings.ToLower(filepath.Ext(l.File)) {
		case ".mp4", ".mkv", ".ts":
		default:
			return errors.New("video requires a local MP4, MKV or TS asset")
		}
	case "resize":
		if l.X != 0 || l.Y != 0 || l.Width < 16 || l.Height < 16 || (l.Width|l.Height)&1 != 0 {
			return errors.New("resize requires even dimensions of 16-8192 pixels and no position")
		}
	case "mask", "box", "crop", "mosaic", "blur":
		if !l.FullFrame && (l.Width < 2 || l.Height < 2) {
			return errors.New("region requires width and height of at least 2 pixels")
		}
		if l.Type != "mask" && l.Type != "box" && (l.X|l.Y|l.Width|l.Height)&1 != 0 {
			return errors.New("crop, mosaic and blur require even pixel coordinates and dimensions")
		}
		if l.Type == "mosaic" && (l.Size < 0 || l.Size == 1 || l.Size > 128) {
			return errors.New("mosaic size must be 2-128 or 0 for the default")
		}
		if (l.Type == "box" || l.Type == "blur") && (l.Size < 0 || l.Size > 64) {
			return errors.New("box or blur size must be 0-64")
		}
	case "rotate":
		if l.Angle != 90 && l.Angle != 180 && l.Angle != 270 {
			return errors.New("rotation must be 90, 180 or 270 degrees clockwise")
		}
	case "hflip", "vflip", "eq", "sharpen", "denoise", "dehaze", "widget":
	default:
		return errors.New("unsupported filter layer type")
	}
	return nil
}

func validateLayerKeyframes(l FilterLayer) error {
	if l.Keyframes == nil {
		return nil
	}
	if l.Type != "text" && l.Type != "clock" && l.Type != "image" && l.Type != "crop" && l.Type != "widget" {
		return errors.New("keyframes require a text, clock, image, widget or crop layer")
	}
	animation := l.Keyframes
	if animation.OffsetMS < 0 || animation.OffsetMS > 3600000 || animation.Loops < 0 || animation.Loops > 100 || len(animation.Frames) < 2 || len(animation.Frames) > 32 {
		return errors.New("keyframes require a 0-3600000 ms offset, 2-32 frames and 0-100 loops")
	}
	previous := -1
	for i, frame := range animation.Frames {
		if frame.AtMS <= previous || frame.AtMS > 3600000 || i == 0 && frame.AtMS != 0 {
			return errors.New("keyframe at_ms must start at zero and strictly increase up to 3600000")
		}
		if frame.X == nil && frame.Y == nil && frame.Opacity == nil && frame.Scale == nil && frame.Rotation == nil {
			return errors.New("keyframes require at least one animated property per frame")
		}
		for _, value := range []*float64{frame.X, frame.Y, frame.Opacity} {
			if value != nil && (math.IsNaN(*value) || *value < 0 || *value > 1) {
				return errors.New("keyframe x, y and opacity must be finite values between 0 and 1")
			}
		}
		if frame.Scale != nil && (l.Type != "image" || math.IsNaN(*frame.Scale) || math.IsInf(*frame.Scale, 0) || *frame.Scale < 0.1 || *frame.Scale > 4) {
			return errors.New("keyframe scale requires an image layer and must be between 0.1 and 4")
		}
		if frame.Rotation != nil && (l.Type != "image" || math.IsNaN(*frame.Rotation) || math.IsInf(*frame.Rotation, 0) || *frame.Rotation < -360 || *frame.Rotation > 360) {
			return errors.New("keyframe rotation requires an image layer and must be between -360 and 360 degrees")
		}
		if l.Type == "crop" && frame.Opacity != nil {
			return errors.New("crop keyframes support pan position only")
		}
		switch frame.Ease {
		case "", "linear", "in", "out", "in_out":
			if frame.Bezier != nil {
				return errors.New("keyframe bezier control points require bezier easing")
			}
		case "bezier":
			if frame.Bezier == nil || frame.Bezier.Y1 < 0 || frame.Bezier.Y1 > frame.Bezier.Y2 || frame.Bezier.Y2 > 100 {
				return errors.New("keyframe bezier control points require 0 <= y1 <= y2 <= 100")
			}
			c := frame.Bezier
			if c.X1 != nil || c.X2 != nil {
				if c.X1 == nil || c.X2 == nil || *c.X1 < 0 || *c.X1 > *c.X2 || *c.X2 > 100 {
					return errors.New("keyframe bezier time controls require 0 <= x1 <= x2 <= 100")
				}
			}
		default:
			return errors.New("keyframe ease must be linear, in, out, in_out or bezier")
		}
		previous = frame.AtMS
	}
	return nil
}

func validAssetName(name string) bool {
	return len(name) <= 128 && safeSIPToken.MatchString(name) && filepath.IsLocal(name) && !strings.HasPrefix(name, ".")
}

func validatePlacement(l FilterLayer) error {
	if l.Opacity != nil {
		alpha := *l.Opacity
		if math.IsNaN(alpha) || alpha < 0 || alpha > 1 {
			return errors.New("opacity must be between 0 and 1")
		}
		switch l.Type {
		case "mask":
			if alpha < 1 {
				return errors.New("privacy masks must be fully opaque")
			}
		case "text", "clock", "image", "box", "widget":
		default:
			return errors.New("opacity requires a text, clock, image, box, widget or mask layer")
		}
	}
	if l.XPercent == nil && l.YPercent == nil && l.Anchor == "" {
		return nil
	}
	switch l.Type {
	case "mask", "box", "mosaic", "blur", "crop", "image", "text", "clock", "widget":
	default:
		return errors.New("anchor and percentage coordinates require a positionable layer")
	}
	switch l.Anchor {
	case "", "top-left", "top", "top-right", "left", "center", "right", "bottom-left", "bottom", "bottom-right":
	default:
		return errors.New("unsupported layer anchor")
	}
	if l.XPercent != nil && l.X != 0 || l.YPercent != nil && l.Y != 0 {
		return errors.New("choose pixels or a percentage per axis")
	}
	for _, p := range []*float64{l.XPercent, l.YPercent} {
		if p != nil && (math.IsNaN(*p) || *p < 0 || *p > 100) {
			return errors.New("x_percent and y_percent must be between 0 and 100")
		}
	}
	return nil
}
