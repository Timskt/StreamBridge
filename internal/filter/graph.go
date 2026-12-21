//go:build !lite && !liteweb

package filter

import (
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"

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

func graph(spec config.Filter, info videoInfo, font string) (string, error) {
	width, height := info.width, info.height
	var chain strings.Builder
	chain.WriteString("[0:v]setpts=PTS-STARTPTS")
	if spec.FPS > 0 {
		// One picture per time window. Unlike fps=, this never duplicates
		// frames during a stall or magnifies a jump in the source clock.
		// Allow for the MPEG-PS millisecond rounding at frame boundaries.
		fmt.Fprintf(&chain, ",select='isnan(prev_selected_t)+gt(floor((t+0.001)*%d),floor((prev_selected_t+0.001)*%d))'", spec.FPS, spec.FPS)
	}
	imageIndex := 0
	for i, l := range spec.Layers {
		if l.Disabled {
			continue
		}
		switch l.Type {
		case "mask", "box", "mosaic", "blur", "crop":
			if l.X+l.Width > width || l.Y+l.Height > height {
				return "", fmt.Errorf("filter region on layer %d exceeds %dx%d input", i+1, width, height)
			}
		}
		switch l.Type {
		case "mask", "box":
			color, thickness := "black", "fill"
			if l.Type == "box" {
				color, thickness = "red", strconv.Itoa(nonzero(l.Size, 3))
			}
			fmt.Fprintf(&chain, ",drawbox=x=%d:y=%d:w=%d:h=%d:color=%s:t=%s", l.X, l.Y, l.Width, l.Height, layerColor(l.Color, color), thickness)
		case "mosaic", "blur":
			fmt.Fprintf(&chain, ",split[b%d][p%d];[p%d]crop=%d:%d:%d:%d", i, i, i, l.Width, l.Height, l.X, l.Y)
			if l.Type == "mosaic" {
				block := nonzero(l.Size, 16)
				fmt.Fprintf(&chain, ",scale=%d:%d:flags=area,scale=%d:%d:flags=neighbor", max(1, l.Width/block), max(1, l.Height/block), l.Width, l.Height)
			} else {
				fmt.Fprintf(&chain, ",gblur=sigma=%d", nonzero(l.Size, 8))
			}
			fmt.Fprintf(&chain, "[r%d];[b%d][r%d]overlay=x=%d:y=%d:shortest=1", i, i, i, l.X, l.Y)
		case "crop":
			fmt.Fprintf(&chain, ",crop=%d:%d:%d:%d", l.Width, l.Height, l.X, l.Y)
			width, height = l.Width, l.Height
		case "text", "clock":
			fmt.Fprintf(&chain, ",drawtext=x=%d:y=%d:fontsize=%d:fontcolor=%s:bordercolor=black:borderw=1", l.X, l.Y, nonzero(l.Size, 24), layerColor(l.Color, "white"))
			if font != "" {
				fmt.Fprintf(&chain, ":fontfile='%s'", strings.ReplaceAll(filepath.ToSlash(font), ":", "\\:"))
			}
			if l.Type == "clock" {
				chain.WriteString(":text='%{localtime}'")
			} else {
				fmt.Fprintf(&chain, ":textfile=%s:expansion=none", assetName(i, l))
				if l.File != "" {
					chain.WriteString(":reload=1")
				}
			}
		case "image":
			imageIndex++
			fmt.Fprintf(&chain, "[base%d];[%d:v]setpts=PTS-STARTPTS", i, imageIndex)
			if l.Width != 0 || l.Height != 0 {
				fmt.Fprintf(&chain, ",scale=%d:%d", nonzero(l.Width, -2), nonzero(l.Height, -2))
			}
			fmt.Fprintf(&chain, "[img%d];[base%d][img%d]overlay=x=%d:y=%d:eof_action=repeat", i, i, i, l.X, l.Y)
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
	chain.WriteString(",setsar=1,format=yuv420p[out]")
	return chain.String(), nil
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

func arguments(spec config.Filter, info videoInfo, graph string) []string {
	decoder := "h264"
	if info.codec == media.CodecH265 {
		decoder = "hevc"
	}
	args := []string{"-nostdin", "-hide_banner", "-loglevel", "error", "-xerror", "-copyts", "-vsync", "0", "-filter_complex_threads", "2",
		"-protocol_whitelist", "pipe", "-probesize", "32", "-fpsprobesize", "0", "-analyzeduration", "1", "-threads", "4", "-thread_type", "slice", "-noautorotate"}
	if spec.Encoder == "h264_nvenc" {
		args = append(args, "-hwaccel", "cuda")
	}
	args = append(args, "-f", "mpeg", "-c:v", decoder, "-i", "pipe:0")
	for i, l := range spec.Layers {
		if !l.Disabled && l.Type == "image" {
			args = append(args, "-protocol_whitelist", "file", "-threads", "1", "-f", "image2", "-pattern_type", "none", "-i", assetName(i, l))
		}
	}
	args = append(args, "-filter_complex", graph, "-map", "[out]", "-an", "-sn", "-dn", "-map_metadata", "-1")
	if spec.Encoder == "h264_nvenc" {
		args = append(args, "-c:v", "h264_nvenc", "-preset", "p2", "-tune", "ull", "-rc", "cbr", "-rc-lookahead", "0", "-delay", "0", "-zerolatency", "1")
	} else {
		args = append(args, "-c:v", "libx264", "-threads", "4", "-preset", "ultrafast", "-tune", "zerolatency", "-sc_threshold", "0")
	}
	rate := strconv.Itoa(nonzero(spec.BitrateKbps, 2500)) + "k"
	args = append(args, "-b:v", rate, "-maxrate", rate, "-bufsize", rate, "-bf", "0", "-g", strconv.Itoa(nonzero(spec.GOP, 240)), "-forced-idr", "1", "-enc_time_base", "1:1000")
	if spec.GOP == 0 {
		args = append(args, "-force_key_frames", "expr:gte(t,n_forced*2)")
	}
	// select keeps the input's nominal cadence. Make the SPS agree with
	// the reduced rate for players that consult VUI instead of packet PTS.
	if spec.FPS > 0 && (info.fps == 0 || float64(spec.FPS) < info.fps) {
		args = append(args, "-bsf:v", fmt.Sprintf("h264_metadata=tick_rate=%d/1", 2*spec.FPS))
	}
	return append(args, "-flush_packets", "1", "-f", "flv", "-flvflags", "no_metadata+no_duration_filesize+no_sequence_end", "pipe:1")
}
