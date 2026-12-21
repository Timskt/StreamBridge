package status

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

func (s Snapshot) Healthy() bool {
	if !s.Running || len(s.Alerts) > 0 {
		return false
	}
	for _, src := range s.Sources {
		if src.State != "streaming" && src.State != "idle" {
			return false
		}
		for _, target := range src.Targets {
			if target.State != "registered" {
				return false
			}
		}
	}
	return true
}

func (s Snapshot) Metrics(w io.Writer) error {
	var out bytes.Buffer
	flag := func(v bool) int {
		if v {
			return 1
		}
		return 0
	}
	fmt.Fprintf(&out, "streambridge_healthy %d\nstreambridge_uptime_seconds %d\nstreambridge_alerts %d\n", flag(s.Healthy()), s.UptimeSeconds, len(s.Alerts))
	sample := func(labels string, name string, value any) {
		fmt.Fprintf(&out, "streambridge_%s{%s} %v\n", name, labels, value)
	}
	flow := func(labels string, f Flow) {
		sample(labels, "video_frames_total", f.VideoFrames)
		sample(labels, "payload_bytes_total", f.Bytes)
		sample(labels, "video_fps", f.FPS)
		sample(labels, "kilobits_per_second", f.Kbps)
		sample(labels, "connected_seconds", f.ConnectedSeconds)
		sample(labels, "pts_90k", f.PTS90k)
	}
	for _, s := range s.Sources {
		input := fmt.Sprintf(`source=%q,direction="input"`, s.ID)
		flow(input, s.Flow)
		sample(input, "input_streaming", flag(s.State == "streaming"))
		sample(input, "lost_packets_total", s.LostPackets)
		sample(input, "keyframe_requests_total", s.KeyframeRequests)
		sample(input, "queue_overflows_total", s.Overflows)
		sample(input, "oversized_frames_total", s.OversizedFrames)
		sample(input, "retries_total", s.Retries)
		sample(input, "last_frame_seconds", s.LastFrameSeconds)
		for i, t := range s.Targets {
			// A DeviceID and target name may be reused on different registrars.
			output := fmt.Sprintf(`source=%q,direction="output",target=%q,device=%q,index="%d"`, s.ID, t.ID, t.DeviceID, i)
			flow(output, t.Flow)
			sample(output, "registered", flag(t.State == "registered"))
			sample(output, "expires_in_seconds", t.ExpiresIn)
			sample(output, "sessions", t.Sessions)
			sample(output, "queued_frames", t.QueuedFrames)
			sample(output, "first_frame_wait_seconds", t.FirstFrameWait)
			sample(output, "first_video_seconds", float64(t.FirstVideoMS)/1000)
			sample(output, "video_gap_seconds", t.VideoGap)
			sample(output, "max_video_gap_seconds", float64(t.MaxVideoGapMS)/1000)
		}
	}
	_, err := out.WriteTo(w)
	return err
}

const diagnosticsFormat = "streambridge/diagnostics-1"

// WriteHistory replaces only an existing StreamBridge diagnostics export.
// A mistyped flag must never replace the configuration or executable.
func (m *Monitor) WriteHistory(path string) error {
	const prefix = `{"format":"` + diagnosticsFormat + `","samples":`
	info, err := os.Lstat(path)
	if err == nil {
		if !info.Mode().IsRegular() {
			return errors.New("diagnostics path must be a regular file")
		}
		old, err := os.Open(path)
		if err != nil {
			return err
		}
		header := make([]byte, len(prefix))
		_, err = io.ReadFull(old, header)
		if errors.Join(err, old.Close()) != nil || string(header) != prefix {
			return errors.New("diagnostics path contains an unrelated file")
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".streambridge-history-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(m.Diagnostics())
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
