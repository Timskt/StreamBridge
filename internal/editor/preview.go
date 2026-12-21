package editor

import (
	"encoding/binary"
	"errors"
	"net/http"
	"time"

	"streambridge/internal/media"
)

// videoParts returns slices into a single ProgramMuxer frame. PES boundaries
// can fall inside Annex B start codes, so use lengths and preserve every byte.
func videoParts(ps []byte, parts [][]byte) ([][]byte, int) {
	if len(ps) < 14 || binary.BigEndian.Uint32(ps) != 0x000001ba || uint64(len(ps)) > 1<<32-1 {
		return parts, 0
	}
	offset := 14 + int(ps[13]&7) // MPEG-2 pack header and stuffing
	size := 0
	for offset < len(ps) {
		packet := ps[offset:]
		if len(packet) < 6 {
			return parts, 0
		}
		end := 6 + int(binary.BigEndian.Uint16(packet[4:6]))
		if end > len(packet) {
			return parts, 0
		}
		switch binary.BigEndian.Uint32(packet) {
		case 0x000001bb, 0x000001bc: // system header, program stream map
			if size != 0 {
				return parts, 0
			}
		case 0x000001e0: // video PES
			if end < 9 {
				return parts, 0
			}
			start := 9 + int(packet[8])
			if start >= end {
				return parts, 0
			}
			parts = append(parts, packet[start:end])
			size += end - start
		default:
			return parts, 0
		}
		offset += end
	}
	return parts, size
}

func streamPreview(w http.ResponseWriter, r *http.Request, sub media.Subscriber) {
	defer sub.Stop()
	w.Header().Set("Content-Type", "application/octet-stream")
	ctrl := http.NewResponseController(w)
	deadline := func(t time.Time) bool {
		err := ctrl.SetWriteDeadline(t)
		return err == nil || errors.Is(err, http.ErrNotSupported)
	}
	// Flush headers immediately. The first keyframe (or a reconnect) can
	// take longer than the server's request-wide WriteTimeout.
	if !deadline(time.Now().Add(5*time.Second)) || ctrl.Flush() != nil || !deadline(time.Time{}) {
		return
	}
	var header [10]byte
	var current media.Codec
	parts := make([][]byte, 0, 4)
	for {
		select {
		case <-r.Context().Done():
			return
		case frame, ok := <-sub.C:
			if !ok || r.Context().Err() != nil {
				return
			}
			if frame.Expired() {
				current = ""
				continue
			}
			// A queue overflow can mark the first audio packet after a drop.
			if frame.Discontinuity || frame.RecoveryRequired {
				current = ""
			}
			switch frame.Codec {
			case media.CodecH264:
				header[4] = 1
			case media.CodecH265:
				header[4] = 2
			default:
				continue
			}
			if frame.Codec != current && !frame.Random {
				continue
			}
			var size int
			parts, size = videoParts(frame.Payload, parts[:0])
			if size == 0 {
				clear(parts)
				current = ""
				continue
			}
			current = frame.Codec
			binary.BigEndian.PutUint32(header[:4], uint32(size))
			header[5] = 0
			if frame.Random {
				header[5] = 1
			}
			binary.BigEndian.PutUint32(header[6:], frame.Timestamp90k)
			if !deadline(time.Now().Add(5 * time.Second)) {
				return
			}
			if n, err := w.Write(header[:]); err != nil || n != len(header) {
				return
			}
			for _, part := range parts {
				if n, err := w.Write(part); err != nil || n != len(part) {
					return
				}
			}
			clear(parts)
			if ctrl.Flush() != nil || !deadline(time.Time{}) {
				return
			}
		}
	}
}
