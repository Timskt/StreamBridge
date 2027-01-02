//go:build !lite && !liteweb

package filter

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"

	assetcatalog "streambridge/internal/assets"
	"streambridge/internal/config"
	"streambridge/internal/media"
)

type videoInfo struct {
	codec         media.Codec
	width, height int
	fps           float64
}

// Inspect every new SPS before giving FFmpeg the corresponding pictures.
// drawbox and crop otherwise silently clip or move privacy regions on resize.
func inspect(u media.AccessUnit, prev videoInfo) (videoInfo, error) {
	if u.Codec != prev.codec || u.Random {
		prev = videoInfo{codec: u.Codec}
	}
	seen := false
	for _, nalu := range u.NALUs {
		if len(nalu) == 0 {
			return videoInfo{}, errors.New("empty input NAL unit")
		}
		var width, height int
		switch {
		case u.Codec == media.CodecH264 && nalu[0]&31 == 7:
			var sps h264.SPS
			if sps.Unmarshal(nalu) != nil {
				return videoInfo{}, errors.New("invalid H.264 SPS")
			}
			width, height = sps.Width(), sps.Height()
			prev.fps = sps.FPS()
		case u.Codec == media.CodecH265 && nalu[0]>>1&63 == 33:
			var sps h265.SPS
			if sps.Unmarshal(nalu) != nil {
				return videoInfo{}, errors.New("invalid H.265 SPS")
			}
			width, height = sps.Width(), sps.Height()
			prev.fps = sps.FPS()
		default:
			continue
		}
		if seen && (width != prev.width || height != prev.height) {
			return videoInfo{}, errors.New("conflicting input dimensions")
		}
		prev.width, prev.height, seen = width, height, true
	}
	if prev.width <= 0 || prev.height <= 0 || prev.width > 8192 || prev.height > 8192 {
		return videoInfo{}, errors.New("missing or invalid input dimensions")
	}
	if !(prev.fps > 0 && prev.fps <= 240) {
		prev.fps = 0
	}
	return prev, nil
}

func dimensions(w, h, width, height int) (int, int, error) {
	switch {
	case width == 0 && height == 0:
		width, height = w, h
	case width == 0:
		width = ((height*w + h) / (2 * h)) * 2
	case height == 0:
		height = ((width*h + w) / (2 * w)) * 2
	}
	if width < 1 || height < 1 || width > 8192 || height > 8192 {
		return 0, 0, errors.New("scaled image dimensions out of range")
	}
	return width, height, nil
}

func animationFrameRate(fps float64, configuredFPS int) string {
	if math.IsNaN(fps) || math.IsInf(fps, 0) {
		fps = 0
	}
	if configuredFPS > 0 && (fps <= 0 || float64(configuredFPS) < fps) {
		fps = float64(configuredFPS)
	}
	if fps <= 0 {
		fps = 25
	}
	if fps > 240 {
		fps = 240
	}
	return strconv.FormatFloat(fps, 'f', 6, 64)
}

// Coordinates apply to the current picture, after preceding crops/rotations.
// Anchor weights are in halves of the layer size. Text and image dimensions
// can change at runtime, so FFmpeg evaluates those offsets on every picture.
func anchorWeights(anchor string) (int, int) {
	var x, y int
	switch anchor {
	case "top", "center", "bottom":
		x = 1
	case "top-right", "right", "bottom-right":
		x = 2
	}
	switch anchor {
	case "left", "center", "right":
		y = 1
	case "bottom-left", "bottom", "bottom-right":
		y = 2
	}
	return x, y
}

func anchoredCoordinate(position, weight int, size string) string {
	return anchoredExpression(strconv.Itoa(position), weight, size)
}

func anchoredExpression(value string, weight int, size string) string {
	switch weight {
	case 1:
		return value + "-" + size + "/2"
	case 2:
		return value + "-" + size
	}
	return value
}

func graph(spec config.Filter, info videoInfo, font string) (string, error) {
	return graphWithPhase(spec, info, font, 0)
}

func graphWithPhase(spec config.Filter, info videoInfo, font string, phaseOffset90k int64) (string, error) {
	return liveGraph(spec, info, font, phaseOffset90k, false)
}

// Compare elapsed wall time with media time after decoding. Ignore long
// stalls and clock corrections. Keep the first picture and at least one per
// 160 ms of advancing input. Once the decoder catches up, full cadence
// resumes without replacing the process or changing the source timestamps.
const adaptiveSelect = ",select='st(0,time(0));" +
	"st(1,if(isnan(prev_t)+lt(ld(0),ld(2))+gt(ld(0)-ld(2),1),0," +
	"clip(ld(1)+ld(0)-ld(2)-(t-prev_t),0,0.4)));" +
	"st(2,ld(0));isnan(prev_selected_t)+lt(ld(1),0.12)+gte(t-prev_selected_t,0.159)'"

const frameWindowSelect = ",select='isnan(prev_selected_t)+gt(floor((t+0.001)*%d),floor((prev_selected_t+0.001)*%d))'"

func liveGraph(spec config.Filter, info videoInfo, font string, phaseOffset90k int64, adaptive bool) (string, error) {
	return composeLiveGraph(spec, info, font, phaseOffset90k, adaptive, nil)
}

func composeLiveGraph(spec config.Filter, info videoInfo, font string, phaseOffset90k int64, adaptive bool, assets *assets) (string, error) {
	if err := config.ValidateFilter(spec); err != nil {
		return "", err
	}
	var selection strings.Builder
	if spec.FPS > 0 {
		// One picture per time window. Unlike fps=, this never duplicates
		// frames during a stall or magnifies a jump in the source clock.
		// Allow for the MPEG-PS millisecond rounding at frame boundaries.
		fmt.Fprintf(&selection, frameWindowSelect, spec.FPS, spec.FPS)
	}
	if adaptive {
		selection.WriteString(adaptiveSelect)
	}
	initial, err := enhancementGraph(spec.Enhancement, info.width, info.height, selection.String())
	if err != nil {
		return "", err
	}
	return composeLayerGraph(spec, info, font, phaseOffset90k, initial, assets)
}

func composeLayerGraph(spec config.Filter, info videoInfo, font string, phaseOffset90k int64, initial string, assets *assets) (string, error) {
	phaseClock := "t"
	imagePhaseClock := "T"
	if phaseOffset90k != 0 {
		seconds := float64(phaseOffset90k) / 90000
		phaseClock = fmt.Sprintf("(t+(%.9f))", seconds)
		imagePhaseClock = fmt.Sprintf("(T+(%.9f))", seconds)
	}
	width, height := info.width, info.height
	var chain strings.Builder
	chain.WriteString(initial)
	inputIndex := 1
	for i, l := range spec.Layers {
		if l.Disabled {
			continue
		}
		var valid bool
		l, valid = positionLayer(l, width, height)
		if !valid {
			return "", fmt.Errorf("filter region on layer %d exceeds %dx%d input", i+1, width, height)
		}
		ax, ay := anchorWeights(l.Anchor)
		alpha := ""
		if l.Opacity != nil && *l.Opacity < 1 {
			alpha = strconv.FormatFloat(*l.Opacity, 'f', 6, 64)
		}
		switch l.Type {
		case "mask", "box":
			color, thickness := "black", "fill"
			if l.Type == "box" {
				color, thickness = "red", strconv.Itoa(nonzero(l.Size, 3))
			}
			color = layerColor(l.Color, color)
			if alpha != "" {
				if l.Type == "mask" {
					return "", errors.New("privacy masks must be fully opaque")
				}
				color += "@" + alpha
			}
			if l.FullFrame {
				fmt.Fprintf(&chain, ",drawbox=x=0:y=0:w=%d:h=%d:color=%s:t=%s", width, height, color, thickness)
			} else {
				fmt.Fprintf(&chain, ",drawbox=x=%d:y=%d:w=%d:h=%d:color=%s:t=%s", l.X, l.Y, l.Width, l.Height, color, thickness)
			}
		case "mosaic", "blur":
			fmt.Fprintf(&chain, ",split[b%d][p%d];[p%d]crop=%d:%d:%d:%d", i, i, i, l.Width, l.Height, l.X, l.Y)
			if l.Type == "mosaic" {
				block := nonzero(l.Size, 16)
				fmt.Fprintf(&chain, ",scale=%d:%d:flags=area,scale=%d:%d:flags=neighbor", max(1, l.Width/block), max(1, l.Height/block), l.Width, l.Height)
			} else {
				fmt.Fprintf(&chain, ",gblur=sigma=%d", nonzero(l.Size, 8))
			}
			fmt.Fprintf(&chain, "[r%d];[b%d][r%d]overlay=x=%d:y=%d:shortest=1", i, i, i, l.X, l.Y)
		case "resize":
			if l.Width < 16 || l.Height < 16 || (l.Width|l.Height)&1 != 0 || l.Width > width || l.Height > height {
				return "", fmt.Errorf("resize layer %d requires even dimensions between 16x16 and %dx%d", i+1, width, height)
			}
			if l.Width != width || l.Height != height {
				width, height = l.Width, l.Height
				fmt.Fprintf(&chain, ",scale=%d:%d:flags=fast_bilinear", width, height)
			}
		case "crop":
			cropX, cropY := strconv.Itoa(l.X), strconv.Itoa(l.Y)
			if l.Keyframes != nil {
				if value, _ := keyframeValue(l, "x", float64(l.X), float64(max(0, width-l.Width)), phaseClock); value != "" {
					cropX = "'" + value + "'"
				}
				if value, _ := keyframeValue(l, "y", float64(l.Y), float64(max(0, height-l.Height)), phaseClock); value != "" {
					cropY = "'" + value + "'"
				}
			}
			fmt.Fprintf(&chain, ",crop=w=%d:h=%d:x=%s:y=%s", l.Width, l.Height, cropX, cropY)
			width, height = l.Width, l.Height
		case "text", "clock":
			x, y := anchoredCoordinate(l.X, ax, "text_w"), anchoredCoordinate(l.Y, ay, "text_h")
			if value, _ := keyframeValue(l, "x", float64(l.X), float64(width), phaseClock); value != "" {
				x = anchoredExpression("("+value+")", ax, "text_w")
			}
			if value, _ := keyframeValue(l, "y", float64(l.Y), float64(height), phaseClock); value != "" {
				y = anchoredExpression("("+value+")", ay, "text_h")
			}
			initialAlpha := 1.0
			if l.Opacity != nil {
				initialAlpha = *l.Opacity
			}
			if value, _ := keyframeValue(l, "opacity", initialAlpha, 1, phaseClock); value != "" {
				alpha = value
			}
			fmt.Fprintf(&chain, ",drawtext=x='%s':y='%s':fontsize=%d:fontcolor=%s:bordercolor=black:borderw=1", x, y, nonzero(l.Size, 24), layerColor(l.Color, "white"))
			if alpha != "" {
				chain.WriteString(":alpha='" + alpha + "'")
			}
			face := font
			if l.Font != "" {
				face, _ = stagedFont(spec.Layers, i)
			}
			if face != "" {
				fmt.Fprintf(&chain, ":fontfile='%s'", strings.ReplaceAll(filepath.ToSlash(face), ":", "\\:"))
			}
			if l.Type == "clock" {
				chain.WriteString(":text='%{localtime}'")
			} else {
				fmt.Fprintf(&chain, ":textfile=%s:expansion=none", assetName(i, l))
				if l.File != "" {
					chain.WriteString(":reload=1")
				}
			}
		case "image", "widget":
			scale, animatedScale := keyframeValue(l, "scale", 1, 1, phaseClock)
			rotation, animatedRotation := keyframeValue(l, "rotation", 0, 1, phaseClock)
			hasScale := scale != "" && scale != "1.000000"
			hasRotation := rotation != "" && rotation != "0.000000"
			hasTransform := hasScale || hasRotation
			animatedTransform := animatedScale || animatedRotation
			imageTimeline := "setpts=PTS-STARTPTS"
			if animatedTransform {
				imageTimeline = fmt.Sprintf("loop=loop=-1:size=1:start=0,setpts=N/(%s*TB)", animationFrameRate(info.fps, spec.FPS))
			}
			initialAlpha := 1.0
			if l.Opacity != nil {
				initialAlpha = *l.Opacity
			}
			imageAlpha, animatedAlpha := keyframeValue(l, "opacity", initialAlpha, 1, imagePhaseClock)
			if imageAlpha != "" {
				alpha = imageAlpha
			}
			if animatedAlpha {
				fmt.Fprintf(&chain, ",split[keep%d][base%d];[%d:v]%s", i, i, inputIndex, imageTimeline)
			} else {
				fmt.Fprintf(&chain, "[base%d];[%d:v]%s", i, inputIndex, imageTimeline)
			}
			inputIndex++
			if l.FullFrame {
				fmt.Fprintf(&chain, ",scale=%d:%d:force_original_aspect_ratio=decrease:flags=fast_bilinear,pad=%d:%d:(ow-iw)/2:(oh-ih)/2:color=black,format=rgba[img%d];[base%d]drawbox=x=0:y=0:w=%d:h=%d:color=black:t=fill[background%d];[background%d][img%d]overlay=x=0:y=0:eof_action=repeat",
					width, height, width, height, i, i, width, height, i, i, i)
				continue
			}
			if l.Type == "image" && (l.Width != 0 || l.Height != 0) {
				fmt.Fprintf(&chain, ",scale=%d:%d", nonzero(l.Width, -2), nonzero(l.Height, -2))
			}
			if hasTransform {
				limit := fmt.Sprintf("min(1,min(%.0f/iw,%.0f/ih))", float64(width), float64(height))
				if hasRotation {
					limit = fmt.Sprintf("min(%s,min(%.0f,hypot(iw,ih))/hypot(iw,ih))", limit, float64(min(width, height)))
				}
				fmt.Fprintf(&chain, ",scale=w='max(2,trunc(iw*(%s)/2)*2)':h='max(2,trunc(ih*(%s)/2)*2)'", limit, limit)
			}
			if hasRotation {
				fmt.Fprintf(&chain, ",format=rgba,rotate=angle='(%s)*PI/180':c=black@0:ow='ceil(sqrt(iw*iw+ih*ih)/2)*2':oh='ceil(sqrt(iw*iw+ih*ih)/2)*2'", rotation)
			}
			if hasScale {
				factor := fmt.Sprintf("min(%.0f/iw,min(%.0f/ih,(%s)))", float64(width), float64(height), scale)
				fmt.Fprintf(&chain, ",scale=w='max(2,trunc(iw*(%s)/2)*2)':h='max(2,trunc(ih*(%s)/2)*2)':eval=frame", factor, factor)
			}
			if alpha != "" && !animatedAlpha {
				chain.WriteString(",format=rgba,colorchannelmixer=aa=" + alpha)
			}
			x, y := anchoredCoordinate(l.X, ax, "overlay_w"), anchoredCoordinate(l.Y, ay, "overlay_h")
			if value, _ := keyframeValue(l, "x", float64(l.X), float64(width), phaseClock); value != "" {
				x = anchoredExpression("("+value+")", ax, "overlay_w")
			}
			if value, _ := keyframeValue(l, "y", float64(l.Y), float64(height), phaseClock); value != "" {
				y = anchoredExpression("("+value+")", ay, "overlay_h")
			}
			overlayEnd := "eof_action=repeat"
			if animatedTransform || l.Type == "widget" && !l.Widget.FixedQR() {
				overlayEnd += ":shortest=1"
			}
			fmt.Fprintf(&chain, "[img%d];[base%d][img%d]overlay=x='%s':y='%s':%s", i, i, i, x, y, overlayEnd)
			if animatedAlpha {
				// Both branches retain every preceding privacy layer. Main-picture
				// timestamps drive opacity, including irregular and low frame rates.
				// Cache the frame-wide alpha per expression instance. N+1 differs
				// from the initial zero register even on the first picture.
				fmt.Fprintf(&chain, "[paint%d];[keep%d][paint%d]blend=all_expr='ifnot(eq(ld(8),N+1),st(9,(%s));st(8,N+1));A+(B-A)*ld(9)'", i, i, i, alpha)
			}
		case "video":
			if !l.FullFrame {
				return "", errors.New("video scene layers require full_frame")
			}
			end := "eof_action=pass:repeatlast=0:shortest=0"
			clock, adjust, position := "setpts=PTS-STARTPTS", "", "0"
			if l.VideoLoop {
				// A looping input must not reveal the camera if the file fails.
				end = "eof_action=endall:repeatlast=0:shortest=1"
				adjust = assets.loopRotation()
			} else if assets != nil && assets.video != nil {
				// framesync passes through the camera immediately after the last
				// secondary PTS. Keep that picture for its display interval, but
				// never repeat it indefinitely on unexpectedly early EOF.
				// FFmpeg 4 evaluates generic enable on either input. Overlay's
				// position expression follows the live picture clock instead.
				adjust = ",tpad=stop_mode=clone:stop=1"
				position = fmt.Sprintf("'if(lt(t,%.9f),0,W+2)'", assets.videoRemaining())
				if assets.videoOffset > 0 {
					// Keep the preceding picture on its original interval. Framesync
					// selects that picture at the first live PTS, even for VFR assets.
					clock = fmt.Sprintf("settb=AVTB,setpts=PTS-(%.9f)/TB", assets.videoOrigin())
				}
			}
			fmt.Fprintf(&chain, ",null[base%d];[%d:v]%s%s,scale=%d:%d:force_original_aspect_ratio=decrease:flags=fast_bilinear,pad=%d:%d:(ow-iw)/2:(oh-ih)/2:color=black,format=yuv420p[clip%d];[base%d][clip%d]overlay=x=%s:y=0:%s",
				i, inputIndex, clock, adjust, width, height, width, height, i, i, i, position, end)
			inputIndex++
		case "rotate":
			switch l.Angle {
			case 90:
				chain.WriteString(",transpose=clock")
			case 180:
				chain.WriteString(",hflip,vflip")
			case 270:
				chain.WriteString(",transpose=cclock")
			}
			if l.Angle != 180 {
				width, height = height, width
			}
		case "hflip", "vflip":
			chain.WriteString("," + l.Type)
		case "eq":
			fmt.Fprintf(&chain, ",eq=brightness=%.6f:contrast=%.6f:saturation=%.6f", l.Brightness, 1+l.Contrast, 1+l.Saturation)
		case "sharpen":
			chain.WriteString(",unsharp=5:5:0.8:5:5:0")
		case "denoise":
			chain.WriteString(",hqdn3d=3:2:4:3")
		case "dehaze":
			// Lightweight visibility enhancement through local and global contrast.
			chain.WriteString(",unsharp=11:11:0.6:5:5:0,eq=contrast=1.12:saturation=1.05")
		default:
			return "", errors.New("unsupported filter layer")
		}
	}
	finalW, finalH, err := dimensions(width, height, spec.Width, spec.Height)
	if err != nil || finalW%2 != 0 || finalH%2 != 0 {
		return "", errors.New("H.264 output requires even dimensions up to 8192")
	}
	if width != finalW || height != finalH {
		fmt.Fprintf(&chain, ",scale=%d:%d:flags=fast_bilinear", finalW, finalH)
	}
	if spec.Motion != nil {
		// Apply the view only to the already protected output canvas.
		// The terminal scale holds the dimensions constant for receivers.
		// The link between crop and scale must retain the old input geometry
		// until scale observes a changed frame on FFmpeg 4.4. The passthrough
		// null filter keeps crop's command handler from updating that link
		// before scale can notice and rebuild its scaling context.
		if assets == nil {
			return "", errors.New("output motion requires a staged command file")
		}
		crop, err := assets.stageMotion(&spec.Motion.MotionTrack, finalW, finalH)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&chain, ",%s,null,scale=%d:%d:flags=fast_bilinear", crop, finalW, finalH)
	}
	// Apply the complete CPU graph, including every mask, before uploading
	// to the VAAPI device. VideoToolbox accepts NV12 from system memory.
	switch spec.Encoder {
	case "h264_vaapi":
		chain.WriteString(",setsar=1,format=nv12,hwupload[out]")
	case "h264_videotoolbox", "h264_qsv", "h264_rkmpp":
		chain.WriteString(",setsar=1,format=nv12[out]")
	default:
		chain.WriteString(",setsar=1,format=yuv420p[out]")
	}
	return chain.String(), nil
}

// Only graph construction allocates animation state. FFmpeg evaluates the
// bounded expression on decoded presentation timestamps relative to STARTPTS.
func keyframeValue(layer config.FilterLayer, property string, initial, scale float64, clock string) (string, bool) {
	if layer.Keyframes == nil {
		return "", false
	}
	frames := layer.Keyframes.Frames
	var values [32]float64
	value, mentioned, dynamic := initial, false, false
	for i, frame := range frames {
		var next *float64
		switch property {
		case "x":
			next = frame.X
		case "y":
			next = frame.Y
		case "opacity":
			next = frame.Opacity
		case "scale":
			next = frame.Scale
		case "rotation":
			next = frame.Rotation
		}
		if next != nil {
			value, mentioned = *next*scale, true
		}
		values[i] = value
		dynamic = dynamic || i > 0 && value != values[i-1]
	}
	if !mentioned {
		return "", false
	}
	lastValue := strconv.FormatFloat(values[len(frames)-1], 'f', 6, 64)
	if !dynamic {
		return lastValue, false
	}
	duration := float64(frames[len(frames)-1].AtMS) / 1000
	clock = "if(isnan(" + clock + "),0,max(" + clock + ",0))"
	if layer.Keyframes.OffsetMS > 0 {
		clock = fmt.Sprintf("max(%s-%.6f,0)", clock, float64(layer.Keyframes.OffsetMS)/1000)
	}
	if layer.Keyframes.Loops > 1 {
		clock = fmt.Sprintf("if(gte(%s,%.6f),%.6f,mod(%s,%.6f))", clock, duration*float64(layer.Keyframes.Loops), duration, clock, duration)
	} else {
		clock = fmt.Sprintf("min(%s,%.6f)", clock, duration)
	}
	// Append the nested if branches in evaluation order. Wrapping the
	// expression from the end would copy its growing suffix for each frame.
	var expression strings.Builder
	size := len(clock) + 32 + (len(frames)-1)*174
	for _, frame := range frames[:len(frames)-1] {
		if frame.Bezier != nil && frame.Bezier.X1 != nil {
			size += 280
		}
	}
	expression.Grow(size)
	// Format directly into a reusable stack buffer. Long tracks otherwise
	// allocate boxed numbers and an intermediate progress string per segment.
	var scratch [48]byte
	number := func(v float64) {
		expression.Write(strconv.AppendFloat(scratch[:0], v, 'f', 6, 64))
	}
	expression.WriteString("st(0," + clock + " );")
	for i := 0; i < len(frames)-1; i++ {
		expression.WriteString("if(lt(ld(0),")
		number(float64(frames[i+1].AtMS) / 1000)
		expression.WriteString("),")
		number(values[i])
		if values[i+1] == values[i] {
			expression.WriteByte(',')
			continue
		}
		expression.WriteString("+(")
		number(values[i+1] - values[i])
		expression.WriteString(")*(")
		progress := func() {
			expression.WriteString("clip((ld(0)-")
			number(float64(frames[i].AtMS) / 1000)
			expression.WriteString(")/")
			number(float64(frames[i+1].AtMS-frames[i].AtMS) / 1000)
			expression.WriteString(",0,1)")
		}
		switch frames[i].Ease {
		case "in":
			expression.WriteString("pow(")
			progress()
			expression.WriteString(",2)")
		case "out":
			expression.WriteString("1-pow(1-")
			progress()
			expression.WriteString(",2)")
		case "in_out":
			expression.WriteString("st(1,")
			progress()
			expression.WriteString(");if(lt(ld(1),0.5),2*pow(ld(1),2),1-2*pow(1-ld(1),2))")
		case "bezier":
			curve := frames[i].Bezier
			// Invert monotone x(t) with a fixed iteration cap, even at a flat
			// endpoint. Keep the original direct polynomial for legacy tracks.
			if curve.X1 != nil && curve.X2 != nil {
				x1, x2 := float64(*curve.X1)/100, float64(*curve.X2)/100
				expression.WriteString("st(2,")
				progress()
				expression.WriteString(");st(3,0);st(4,1);st(5,18);")
				expression.WriteString("while(gt(ld(5),0),st(6,(ld(3)+ld(4))/2);")
				fmt.Fprintf(&expression, "if(lt(ld(6)*(%.6f+ld(6)*(%.6f+ld(6)*(%.6f))),ld(2)),st(3,ld(6)),st(4,ld(6)));", 3*x1, 3*(x2-2*x1), 1+3*(x1-x2))
				expression.WriteString("st(5,ld(5)-1));")
				expression.WriteString("st(1,if(eq(ld(2),0),0,if(eq(ld(2),1),1,(ld(3)+ld(4))/2)))")
			} else {
				expression.WriteString("st(1,")
				progress()
				expression.WriteByte(')')
			}
			first, second := float64(curve.Y1)/100, float64(curve.Y2)/100
			fmt.Fprintf(&expression, ";ld(1)*(%.6f+ld(1)*(%.6f+ld(1)*(%.6f)))",
				3*first, 3*(second-2*first), 1+3*(first-second))
		default:
			progress()
		}
		expression.WriteString("),")
	}
	expression.WriteString(lastValue)
	for i := 1; i < len(frames); i++ {
		expression.WriteByte(')')
	}
	return expression.String(), true
}

func layerColor(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return "0x" + value[1:]
}

func nonzero(value, fallback int) int {
	if value == 0 {
		return fallback
	}
	return value
}

func arguments(spec config.Filter, info videoInfo, graph string) ([]string, error) {
	return argumentsWithAudio(spec, info, graph, nil, nil)
}

// FFmpeg 4 loses MP4 display matrices on a stream-copy remux to MKV,
// whereas newer releases can preserve them. Apply right-angle rotations
// once, at decode time, without an intermediate video encode.
func (a *assets) loopRotation() string {
	if a != nil && a.video != nil {
		switch a.video.VideoRotation {
		case 90:
			return ",transpose=cclock"
		case 180:
			return ",hflip,vflip"
		case 270:
			return ",transpose=clock"
		}
	}
	return ""
}

func appendLayerInputs(args []string, spec config.Filter, info videoInfo, staged *assets) ([]string, int, int) {
	inputIndex, clipInput := 1, 0
	for i, l := range spec.Layers {
		if l.Disabled {
			continue
		}
		switch l.Type {
		case "widget":
			if l.Widget.FixedQR() {
				args = append(args, "-protocol_whitelist", "file", "-threads", "1", "-f", "image2", "-c:v", "pam",
					"-pattern_type", "none", "-i", assetName(i, l))
				inputIndex++
				continue
			}
			// Re-open the atomically replaced raster. Pace reads as well as
			// bounding the demuxer queue, since newer FFmpeg schedulers can
			// prefetch several old rasters before the live graph needs them.
			args = append(args, "-protocol_whitelist", "file", "-re", "-thread_queue_size", "1", "-threads", "1",
				"-probesize", "32", "-fpsprobesize", "0", "-analyzeduration", "1", "-f", "image2", "-c:v", "pam",
				"-loop", "1", "-framerate", "8", "-pattern_type", "none", "-i", assetName(i, l))
			inputIndex++
		case "image":
			args = append(args, "-protocol_whitelist", "file", "-threads", "1", "-framerate", animationFrameRate(info.fps, spec.FPS),
				"-f", "image2", "-pattern_type", "none", "-i", assetName(i, l))
			inputIndex++
		case "video":
			name := assetName(i, l)
			if l.VideoLoop {
				name = loopAssetName
				args = append(args, "-stream_loop", "-1")
				if staged.loopRotation() != "" {
					args = append(args, "-noautorotate")
				}
			}
			demuxer, input := assetcatalog.VideoInput(name)
			const prerollTicks = 90000 / 4 // 250 ms retains the leading audio and decoder preroll
			if staged != nil && staged.videoOffset > prerollTicks && demuxer != "mpegts" {
				// File inputs with a GOP index can seek to the preceding random
				// access point. TS timestamp seeks can skip to the following GOP,
				// so decode its prefix using the same picture/audio clock instead.
				seek := staged.videoOrigin() - prerollTicks/90000.0
				args = append(args, "-seek_timestamp", "1", "-ss", fmt.Sprintf("%.6f", seek), "-noaccurate_seek")
			}
			args = append(args, input...)
			clipInput = inputIndex
			inputIndex++
		}
	}
	return args, inputIndex, clipInput
}

func argumentsWithAudio(spec config.Filter, info videoInfo, graph string, clip *clipAudio, staged *assets) ([]string, error) {
	decoder := "h264"
	if info.codec == media.CodecH265 {
		decoder = "hevc"
	}
	// Some FFmpeg builds share blend expression registers between slices.
	// Serialize this graph only when the per-frame opacity cache is present;
	// concurrent bisection in the same registers corrupts the computed alpha.
	graphThreads := "2"
	if strings.Contains(graph, "blend=all_expr=") {
		graphThreads = "1"
	}
	args := []string{"-nostdin", "-hide_banner", "-loglevel", "error", "-xerror", "-copyts", "-vsync", "0", "-filter_complex_threads", graphThreads,
		"-protocol_whitelist", "pipe", "-probesize", "32", "-fpsprobesize", "0", "-analyzeduration", "1", "-threads", "4", "-thread_type", "slice", "-noautorotate"}
	encoder := cmp.Or(spec.Encoder, "libx264")
	switch encoder {
	case "h264_nvenc":
		args = append(args, "-hwaccel", "cuda")
	case "h264_vaapi":
		device, err := vaapiDevice()
		if err != nil {
			return nil, err
		}
		args = append(args, "-vaapi_device", device)
	}
	args = append(args, "-f", "matroska", "-c:v", decoder, "-i", "pipe:0")
	args, _, clipInput := appendLayerInputs(args, spec, info, staged)
	args = append(args, "-filter_complex", graph, "-map", "[out]")
	timeBase := "-enc_time_base"
	if clip != nil {
		args = append(args, clip.arguments(clipInput)...)
		timeBase = "-enc_time_base:v"
	} else {
		args = append(args, "-an")
	}
	args = append(args, "-sn", "-dn", "-map_metadata", "-1", "-c:v", encoder)
	var bitstream []string
	switch encoder {
	case "libx264":
		threads := "4"
		if spec.Motion != nil {
			// x264 core 163 can flatten full horizontal slices on the first
			// zoomed IDR under VBV. Use one encoder thread for motion views.
			threads = "1"
		}
		args = append(args, "-threads", threads, "-preset", "ultrafast", "-tune", "zerolatency", "-sc_threshold", "0", "-forced-idr", "1")
	case "h264_nvenc":
		args = append(args, "-preset", "p2", "-tune", "ull", "-rc", "cbr", "-rc-lookahead", "0", "-delay", "0", "-zerolatency", "1", "-forced-idr", "1")
	case "h264_vaapi":
		args = append(args, "-idr_interval", "0")
	case "h264_videotoolbox":
		args = append(args, "-realtime", "1", "-allow_sw", "0")
	case "h264_qsv":
		args = append(args, "-preset", "veryfast", "-async_depth", "1", "-look_ahead", "0", "-forced_idr", "1")
	case "h264_rkmpp":
		// Use generic FFmpeg rate/GOP controls across vendor builds.
		bitstream = append(bitstream, "extract_extradata")
	case "h264_v4l2m2m":
		args = append(args, "-num_output_buffers", "6", "-num_capture_buffers", "4")
		// Some drivers only supply in-band SPS/PPS on their first IDR.
		bitstream = append(bitstream, "extract_extradata")
	default:
		return nil, errors.New("unsupported filter encoder")
	}
	limitFPS := spec.FPS > 0 && (info.fps == 0 || float64(spec.FPS) < info.fps)
	gop := nonzero(spec.GOP, 240)
	if spec.GOP == 0 && (encoder == "h264_v4l2m2m" || encoder == "h264_rkmpp") {
		// Drivers may ignore per-picture requests. Also set their GOP size
		// to about two seconds at the expected output cadence.
		fps := cmp.Or(info.fps, 25)
		if limitFPS {
			fps = float64(spec.FPS)
		}
		gop = max(1, int(2*fps+0.5))
	}
	if spec.VAAPIQP != 0 {
		// Some drivers expose only constant-QP mode. Selecting it explicitly
		// prevents silently replacing a deployment's configured bitrate cap.
		args = append(args, "-rc_mode", "CQP", "-qp", strconv.Itoa(spec.VAAPIQP))
	} else {
		rate := strconv.Itoa(nonzero(spec.BitrateKbps, 2500)) + "k"
		args = append(args, "-b:v", rate, "-maxrate", rate, "-bufsize", rate)
	}
	args = append(args, "-bf", "0", "-g", strconv.Itoa(gop), timeBase, "1:1000")
	if spec.GOP == 0 {
		args = append(args, "-force_key_frames", "expr:gte(t,n_forced*2)")
	}
	// select keeps the input's nominal cadence. FFmpeg 8 can also infer
	// twice the frame rate from our low-latency Matroska AVC input. Keep
	// VUI timing accurate for raw H.264 readers without retiming packets.
	if limitFPS {
		bitstream = append(bitstream, fmt.Sprintf("h264_metadata=tick_rate=%d/1", 2*spec.FPS))
	} else if encoder == "libx264" && info.codec == media.CodecH264 && info.fps > 0 {
		bitstream = append(bitstream, "h264_metadata=tick_rate="+strconv.FormatFloat(2*info.fps, 'f', -1, 64))
	}
	if len(bitstream) > 0 {
		args = append(args, "-bsf:v", strings.Join(bitstream, ","))
	}
	args = append(args, "-flush_packets", "1", "-f", "flv", "-flvflags", "no_metadata+no_duration_filesize+no_sequence_end", "pipe:1")
	return enhancementOutput(args, spec.Enhancement), nil
}
