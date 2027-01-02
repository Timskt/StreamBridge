//go:build !lite && !liteweb

package editor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"streambridge/internal/assets"
	"streambridge/internal/config"
	"streambridge/internal/ffmpeginfo"
	"streambridge/internal/virtualsource"
)

const optimizationTimeout = 10 * time.Minute

type optimizationPreset struct {
	ID              string `json:"id"`
	VideoCodec      string `json:"video_codec"`
	Audio           string `json:"-"`
	Width           int    `json:"width"`
	Height          int    `json:"height"`
	FPS             int    `json:"fps"`
	BitrateKbps     int    `json:"bitrate_kbps"`
	PixelsPerSecond int    `json:"pixels_per_second"`
	EstimatedBytes  int64  `json:"estimated_bytes"`
}

type optimizationPlan struct {
	CopyCandidate bool                 `json:"copy_candidate"`
	Reason        string               `json:"reason,omitempty"`
	Presets       []optimizationPreset `json:"presets"`
}

func assetOptimizationPlan(item assets.Metadata) optimizationPlan {
	if item.Kind != "video" || !item.Validated {
		return optimizationPlan{Reason: "仅可优化已校验的视频素材"}
	}
	copy := config.VirtualSource{File: item.File, VideoMode: "copy"}
	if item.VideoCodec == "hevc" {
		copy.VideoCodec = "h265"
	}
	plan := optimizationPlan{CopyCandidate: virtualsource.ValidateCopy(copy, item) == nil}
	if !plan.CopyCandidate {
		switch {
		case item.VideoCodec != "h264" && item.VideoCodec != "hevc":
			plan.Reason = "原码直传需要 H.264 或 H.265 视频"
		case item.VideoCodec == "hevc" && !strings.EqualFold(filepath.Ext(item.File), ".mkv"):
			plan.Reason = "H.265 直传需要 MKV 素材"
		case item.HasBFrames != 0:
			plan.Reason = "含 B 帧，直传前需重新编码"
		case item.VideoRotation != 0:
			plan.Reason = "有旋转标记，需先校正方向"
		case item.FPS < 1 || item.FPS > 30 || math.Trunc(item.FPS) != item.FPS:
			plan.Reason = "直传需要 1 至 30 的整数帧率"
		default:
			plan.Reason = "尺寸或像素率超出原码直传范围"
		}
	}
	w, h := float64(item.Width), float64(item.Height)
	// Convert anamorphic samples to square pixels without enlarging either axis.
	if item.VideoSampleAspect > 1 {
		h /= item.VideoSampleAspect
	} else if item.VideoSampleAspect > 0 {
		w *= item.VideoSampleAspect
	}
	if item.VideoRotation == 90 || item.VideoRotation == 270 {
		w, h = h, w
	}
	for _, preset := range []optimizationPreset{
		{ID: "eco", VideoCodec: "h264", Width: 640, Height: 360, FPS: 12, BitrateKbps: 500},
		{ID: "balanced", VideoCodec: "h264", Width: 1280, Height: 720, FPS: 25, BitrateKbps: 1500},
		{ID: "low_bandwidth", VideoCodec: "h265", Width: 640, Height: 360, FPS: 12, BitrateKbps: 300},
	} {
		if h > w {
			preset.Width, preset.Height = preset.Height, preset.Width
		}
		scale := min(1, float64(preset.Width)/w, float64(preset.Height)/h)
		preset.Width = 2 * int(math.Round(w*scale/2))
		preset.Height = 2 * int(math.Round(h*scale/2))
		if preset.Width < 16 || preset.Height < 16 {
			continue
		}
		preset.FPS = min(preset.FPS, max(1, int(math.Round(item.FPS))))
		preset.PixelsPerSecond = preset.Width * preset.Height * preset.FPS
		preset.EstimatedBytes = int64(math.Ceil(item.VideoDurationSeconds * float64(preset.BitrateKbps*125)))
		plan.Presets = append(plan.Presets, preset)
	}
	return plan
}

// Generation and explicit cleanup each have one slot. They never start a
// worker at launch. Provenance is kept in the corresponding asset directory.
var optimizations sync.Mutex

var (
	errOptimizeTool  = errors.New("optimization needs ffmpeg")
	errOptimizeRun   = errors.New("optimization failed")
	errOptimizeCopy  = errors.New("optimized output failed verification")
	errOptimizeStale = errors.New("optimized asset was replaced")
	errOptimizeAudio = errors.New("optimization requires an audio track")
	errOptimizeIndex = errors.New("optimization index is unavailable")
)

func (s *Server) optimizeAsset(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		fail(w, http.StatusMethodNotAllowed, "请使用 POST 生成直播副本")
		return
	}
	kind, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if !sameOrigin(r) || err != nil || kind != "application/json" {
		fail(w, http.StatusForbidden, "仅允许同源 JSON 播放优化请求")
		return
	}
	var command struct {
		File   string `json:"file"`
		Preset string `json:"preset"`
		Audio  string `json:"audio"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&command) != nil || decoder.Decode(new(any)) != io.EOF || command.File == "" ||
		(command.Preset != "eco" && command.Preset != "balanced" && command.Preset != "low_bandwidth") ||
		(command.Audio != "" && command.Audio != "mute" && command.Audio != "g711a" && command.Audio != "g711u") {
		fail(w, http.StatusBadRequest, "请检查视频文件名、播放优化预设与音轨")
		return
	}
	if command.Audio == "" {
		command.Audio = "mute"
	}
	if !optimizations.TryLock() {
		w.Header().Set("Retry-After", "2")
		fail(w, http.StatusTooManyRequests, "已有视频正在优化，请稍后重试以复用成品")
		return
	}
	defer optimizations.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), optimizationTimeout)
	defer cancel()
	release, admitted := s.gateway.ReserveBackgroundEncoding(cancel)
	if !admitted {
		w.Header().Set("Retry-After", "2")
		fail(w, http.StatusTooManyRequests, "编码资源忙，请在直播或滤镜预览空闲后重试")
		return
	}
	defer release()
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(optimizationTimeout + 10*time.Second))
	item, reused, err := optimizeVideo(ctx, command.File, command.Preset, command.Audio)
	switch {
	case err == nil:
		status := http.StatusCreated
		if reused {
			status = http.StatusOK
		}
		respond(w, status, map[string]any{"asset": item, "preset": command.Preset, "audio": command.Audio, "reused": reused, "copy_verified": true})
	case r.Context().Err() != nil:
		assetFailure(w, assets.Metadata{}, r.Context().Err())
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		fail(w, http.StatusGatewayTimeout, "优化超过 10 分钟，请改用节能预设或更短的素材")
	case ctx.Err() != nil:
		fail(w, http.StatusTooManyRequests, "已让出编码资源给直播，请稍后重试")
	case errors.Is(err, errOptimizeTool):
		fail(w, http.StatusServiceUnavailable, "请安装 FFmpeg。H.264 需要 libx264，H.265 需要 libx265")
	case errors.Is(err, errOptimizeAudio):
		fail(w, http.StatusUnprocessableEntity, "原视频没有音轨，请选择静音")
	case errors.Is(err, errOptimizeRun):
		fail(w, http.StatusUnprocessableEntity, "优化失败，请检查视频完整性、编码器和暂存空间")
	case errors.Is(err, errOptimizeCopy):
		fail(w, http.StatusUnprocessableEntity, "成品尺寸、时长或原码直传检查未通过，请更换预设或素材")
	case errors.Is(err, errOptimizeStale):
		fail(w, http.StatusConflict, "同名成品内容已变化，请检查并移走冲突文件后再生成")
	case errors.Is(err, errOptimizeIndex):
		fail(w, http.StatusConflict, "无法登记直播副本，请检查素材目录及索引权限、完整性和剩余空间。若成品已入库，可在修复后重新验证登记。")
	default:
		assetFailure(w, assets.Metadata{}, err)
	}
}

func optimizeVideo(ctx context.Context, file, preset, audio string) (assets.Metadata, bool, error) {
	var empty assets.Metadata
	catalog, err := assets.FromEnvironment()
	if err != nil {
		return empty, false, err
	}
	defer catalog.Close()
	work, err := os.MkdirTemp("", "streambridge-optimize-")
	if err != nil {
		return empty, false, assets.ErrImportWrite
	}
	defer os.RemoveAll(work)
	input, original, revision, err := catalog.StageLiveRevision(ctx, file, work)
	if err != nil {
		return empty, false, err
	}
	var target optimizationPreset
	for _, candidate := range assetOptimizationPlan(original).Presets {
		if candidate.ID == preset {
			target = candidate
		}
	}
	if target.ID == "" {
		return empty, false, assets.ErrInvalid
	}
	target.Audio = audio
	if audio != "mute" {
		if len(original.Audio) == 0 {
			return empty, false, errOptimizeAudio
		}
		target.EstimatedBytes += int64(math.Ceil(original.VideoDurationSeconds * 8000))
	}
	executable, err := ffmpeginfo.Executable()
	if err != nil {
		return empty, false, errOptimizeTool
	}
	inputDigest, err := stagedAssetDigest(ctx, filepath.Join(work, input), original.SizeBytes)
	if err != nil {
		return empty, false, err
	}
	// Bump the version when encoding parameters or their interpretation change.
	name := fmt.Sprintf("live-v1-%s-%x.mp4", preset, inputDigest[:16])
	if target.VideoCodec == "h265" || audio != "mute" {
		name = fmt.Sprintf("live-v2-%s-%s-%x.mkv", preset, audio, inputDigest[:16])
	}
	sourceDigest := hex.EncodeToString(inputDigest[:])
	index, err := catalog.OptimizationIndex()
	if err != nil {
		return empty, false, errOptimizeIndex
	}
	entry := index[name]
	existing := filepath.Join(work, "existing")
	if err := os.Mkdir(existing, 0700); err != nil {
		return empty, false, assets.ErrImportWrite
	}
	oldName, oldItem, oldRevision, err := catalog.StageLiveRevision(ctx, name, existing)
	found := err == nil
	if !found && !errors.Is(err, assets.ErrNotFound) {
		if errors.Is(err, assets.ErrInvalid) || errors.Is(err, assets.ErrNotRegular) || errors.Is(err, assets.ErrProbeFailed) {
			return empty, false, errOptimizeStale
		}
		return empty, false, err
	}
	if !found {
		usage := catalog.Usage(ctx)
		if !usage.Complete || usage.Entries >= assets.MaxEntries || usage.Bytes > assets.MaxDirectoryBytes-target.EstimatedBytes {
			return empty, false, assets.ErrQuota
		}
	}
	// A filename alone cannot prove provenance. An older copy without a
	// registration must be regenerated privately and compared byte for byte.
	digest := entry.Digest
	output := "output" + filepath.Ext(name)
	if !found || entry.SourceDigest != sourceDigest {
		if err := encodeOptimizedVideo(ctx, executable, work, input, output, target, original); err != nil {
			return empty, false, err
		}
		info, err := os.Stat(filepath.Join(work, output))
		if err != nil || info.Size() < 1 || info.Size() >= assets.MaxOptimizedBytes {
			return empty, false, errOptimizeRun
		}
		encoded, err := stagedAssetDigest(ctx, filepath.Join(work, output), info.Size())
		if err != nil {
			return empty, false, err
		}
		digest = hex.EncodeToString(encoded[:])
	}
	var item assets.Metadata
	var publishedRevision assets.FileRevision
	if found {
		if oldItem.SizeBytes >= assets.MaxOptimizedBytes || entry.SourceDigest == sourceDigest && oldItem.SizeBytes != entry.Bytes {
			return empty, false, errOptimizeStale
		}
		current, err := stagedAssetDigest(ctx, filepath.Join(existing, oldName), oldItem.SizeBytes)
		if err != nil || hex.EncodeToString(current[:]) != digest {
			return empty, false, errOptimizeStale
		}
		if err := checkOptimizedVideo(ctx, executable, existing, oldName, oldItem, target, original.VideoDurationSeconds); err != nil {
			return empty, false, err
		}
		if catalog.CheckRevision(revision) != nil || catalog.CheckRevision(oldRevision) != nil {
			return empty, false, assets.ErrChanged
		}
		item = oldItem
		publishedRevision = oldRevision
	} else {
		private, err := assets.Open(work)
		if err != nil {
			return empty, false, assets.ErrImportWrite
		}
		defer private.Close()
		rendered, err := private.ProbeForPlayback(ctx, output)
		if err != nil {
			return empty, false, err
		}
		if err := checkOptimizedVideo(ctx, executable, work, output, rendered, target, original.VideoDurationSeconds); err != nil {
			return empty, false, err
		}
		stream, err := os.Open(filepath.Join(work, output))
		if err != nil {
			return empty, false, assets.ErrImportRead
		}
		defer stream.Close()
		item, err = catalog.ImportDerivative(ctx, name, stream, revision)
		if err != nil {
			return empty, false, err
		}
		// Verify the public file before recording provenance. Publishing has
		// already completed, so a dropped browser request need not undo it.
		registerCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		var current string
		current, publishedRevision, err = catalog.OptimizedFingerprint(registerCtx, name)
		if err != nil || current != digest {
			return empty, false, errOptimizeIndex
		}
	}
	if err := catalog.RecordOptimizedCopy(assets.OptimizedCopy{
		File: name, Bytes: item.SizeBytes, SourceDigest: sourceDigest, Digest: digest,
	}, publishedRevision); err != nil {
		return empty, false, errOptimizeIndex
	}
	return item, found, nil
}

func stagedAssetDigest(ctx context.Context, path string, expected int64) ([sha256.Size]byte, error) {
	var digest [sha256.Size]byte
	if expected <= 0 || expected > assets.MaxVideoBytes {
		return digest, assets.ErrImportRead
	}
	file, err := os.Open(path)
	if err != nil {
		return digest, assets.ErrImportRead
	}
	defer file.Close()
	h := sha256.New()
	buf := make([]byte, 32<<10)
	for left := expected; left > 0; {
		if err := ctx.Err(); err != nil {
			return digest, err
		}
		n, err := io.ReadFull(file, buf[:min(left, int64(len(buf)))])
		if err != nil {
			return digest, assets.ErrChanged
		}
		h.Write(buf[:n])
		left -= int64(n)
	}
	h.Sum(digest[:0])
	return digest, nil
}

func encodeOptimizedVideo(ctx context.Context, executable, dir, input, output string, preset optimizationPreset, original assets.Metadata) error {
	_, source := assets.VideoInput(input)
	args := []string{"-nostdin", "-n", "-hide_banner", "-v", "error", "-xerror", "-max_alloc", "67108864", "-filter_threads", "1"}
	if preset.Audio != "mute" {
		// Normalize audio against the original picture start, preserving
		// any intentional leading silence and trimming audio preroll.
		args = append(args, "-copyts", "-itsoffset", fmt.Sprintf("%.9f", -original.VideoStartSeconds))
	}
	args = append(args, source...)
	filters := fmt.Sprintf("setpts=PTS-STARTPTS,fps=%d,scale=%d:%d:flags=bilinear,setsar=1,format=yuv420p", preset.FPS, preset.Width, preset.Height)
	rate := strconv.Itoa(preset.BitrateKbps) + "k"
	args = append(args, "-map", "0:V:0", "-map_metadata", "-1", "-map_chapters", "-1")
	if preset.Audio == "mute" {
		args = append(args, "-an")
	} else {
		// One clock for both tracks, even when the source audio is shorter
		// or the final frame falls between two 20 ms audio packets.
		frames := max(1, int(math.Round(original.VideoDurationSeconds*float64(preset.FPS))))
		samples := frames * 8000 / preset.FPS
		filters += fmt.Sprintf(",tpad=stop_mode=clone:stop=1,trim=end_frame=%d", frames)
		audioFilter := fmt.Sprintf("aresample=8000:async=1:first_pts=0,apad=whole_len=%d,atrim=end_sample=%d,asetnsamples=n=160:p=0", samples, samples)
		codec := "pcm_alaw"
		if preset.Audio == "g711u" {
			codec = "pcm_mulaw"
		}
		args = append(args, "-map", "0:a:0", "-af", audioFilter, "-c:a", codec, "-ar", "8000", "-ac", "1")
	}
	args = append(args, "-dn", "-sn", "-vf", filters)
	gop := strconv.Itoa(preset.FPS)
	if preset.VideoCodec == "h265" {
		if virtualsource.CheckHEVC() != nil {
			return errOptimizeTool
		}
		params := "pools=none:frame-threads=1:log-level=error:repeat-headers=1:open-gop=0:scenecut=0:info=0"
		if min(preset.Width, preset.Height) < 32 {
			params += ":ctu=16"
		}
		if preset.FPS == 1 {
			gop = "2"
			args = append(args, "-force_key_frames", "expr:1", "-forced-idr", "1")
		}
		args = append(args, "-c:v", "libx265", "-preset", "veryfast", "-profile:v", "main", "-x265-params", params)
	} else {
		args = append(args, "-c:v", "libx264", "-preset", "veryfast", "-profile:v", "baseline", "-sc_threshold", "0")
	}
	args = append(args, "-pix_fmt", "yuv420p", "-threads", "1", "-bf", "0", "-g", gop, "-b:v", rate, "-maxrate", rate, "-bufsize", rate,
		"-fs", strconv.Itoa(assets.MaxOptimizedBytes))
	if filepath.Ext(output) == ".mkv" {
		// Omit random Matroska identifiers so cold-cache verification
		// can compare files generated by the same encoder byte for byte.
		args = append(args, "-fflags", "+bitexact", "-f", "matroska", output)
	} else {
		args = append(args, "-movflags", "+faststart", "-f", "mp4", output)
	}
	cmd := exec.CommandContext(ctx, executable, args...)
	cmd.Dir, cmd.Env = dir, ffmpeginfo.ChildEnv()
	cmd.WaitDelay = 250 * time.Millisecond
	if err := cmd.Run(); err != nil {
		return errOptimizeRun
	}
	return nil
}

func checkOptimizedVideo(ctx context.Context, executable, dir, name string, item assets.Metadata, target optimizationPreset, duration float64) error {
	audioTracks := 0
	if target.Audio != "mute" {
		audioTracks = 1
	}
	if item.Width != target.Width || item.Height != target.Height || item.FPS != float64(target.FPS) || len(item.Audio) != audioTracks {
		return errOptimizeCopy
	}
	spec := config.VirtualSource{File: name, VideoMode: "copy", VideoCodec: target.VideoCodec, Audio: target.Audio}
	pictures, err := virtualsource.ValidateCopyStream(ctx, executable, dir, name, spec, item)
	if err != nil || math.Abs(float64(pictures)-duration*item.FPS) > 1.001 {
		return errOptimizeCopy
	}
	return nil
}
