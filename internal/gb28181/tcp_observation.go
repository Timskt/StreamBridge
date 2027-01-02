package gb28181

import (
	"net"
	"sync"
	"time"

	"streambridge/internal/status"
)

const (
	tcpSampleLifetime = 2 * time.Second
	tcpSampleInterval = 250 * time.Millisecond
)

// Only an explicit live query uses this lock. A second reader never queues
// behind the first one's OS call. The cache owns only immutable numbers.
type tcpObserver struct {
	mu    sync.Mutex
	cache *tcpSampleCache
}

type tcpSampleCache struct {
	last    time.Time
	next    int
	entries [tcpSampleLifetime / tcpSampleInterval]struct {
		at          time.Time
		observation status.TCPObservation
	}
}

func inspectTCP(conn *net.TCPConn) *status.TCPSample {
	raw, err := conn.SyscallConn()
	if err != nil {
		return nil
	}
	var sample *status.TCPSample
	if err := raw.Control(func(fd uintptr) { sample = sampleTCP(fd) }); err != nil {
		return nil
	}
	return sample
}

// Resolve only an invitation still visible in the authorized status ring.
// A copied or cached row must still describe this same active TCP call.
func (h *playbackHistory) connectedTCP(row *status.Playback) *playbackCall {
	h.mu.Lock()
	call := h.recent[(row.ID-1)%uint64(len(h.recent))]
	h.mu.Unlock()
	if call == nil {
		return nil
	}
	call.mu.Lock()
	defer call.mu.Unlock()
	d := &call.data
	if d.ID != row.ID || d.StartedUnixMS != row.StartedUnixMS || d.Source != row.Source || d.Target != row.Target ||
		d.TargetGeneration != row.TargetGeneration || d.Transport != "tcp" || d.ConnectedMS == nil || d.ClosedMS != nil {
		return nil
	}
	return call
}

// serveTCP installs the writer once, before ready publishes ConnectedMS
// under call.mu. The caller observed that milestone in connectedTCP. In
// particular, do not take writeMu, which a blocked network writer owns.
func (r *dialogRegistry) playbackSocket(call *playbackCall) *net.TCPConn {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, entry := range r.entries {
		session := entry.session
		if session != nil && session.playback == call && session.ctx != nil && session.ctx.Err() == nil && session.writer != nil {
			conn, _ := session.writer.tcp.(*net.TCPConn)
			return conn
		}
	}
	return nil
}

// SamplePlaybackTCP borrows the connection only for this call. Neither the
// cache nor the playback history can keep a socket or a session alive.
func (m *Manager) SamplePlaybackTCP(row *status.Playback) *status.TCPObservation {
	return m.samplePlaybackTCP(row, inspectTCP)
}

func (m *Manager) samplePlaybackTCP(row *status.Playback, inspect func(*net.TCPConn) *status.TCPSample) *status.TCPObservation {
	out := &status.TCPObservation{State: "inactive"}
	if row == nil {
		return out
	}
	out.PlaybackID, out.StartedUnixMS = row.ID, row.StartedUnixMS
	if m == nil || m.dialogs == nil || row.ID == 0 || row.Transport != "tcp" || row.ConnectedMS == nil || row.ClosedMS != nil {
		return out
	}
	observer := &m.tcpObserver
	if !observer.mu.TryLock() {
		out.State = "busy"
		return out
	}
	defer observer.mu.Unlock()
	call := m.playbacks.connectedTCP(row)
	if call == nil {
		return out
	}
	now := time.Now()
	cache := observer.cache
	if cache != nil {
		for i := range cache.entries {
			e := &cache.entries[i]
			if e.observation.PlaybackID == row.ID && now.Sub(e.at) < tcpSampleLifetime {
				if m.dialogs.playbackSocket(call) != nil {
					*out = e.observation
				}
				return out
			}
		}
		if now.Sub(cache.last) < tcpSampleInterval {
			out.State = "busy"
			return out
		}
	}
	conn := m.dialogs.playbackSocket(call)
	if conn == nil {
		return out
	}
	if cache == nil {
		cache = new(tcpSampleCache)
		observer.cache = cache
	}
	sample := inspect(conn)
	cache.last = time.Now()
	// A BYE, target replacement or ring eviction may race the system call.
	if m.playbacks.connectedTCP(row) != call || m.dialogs.playbackSocket(call) != conn {
		return out
	}
	out.SampledUnixMS = cache.last.UnixMilli()
	out.State = "unavailable"
	if sample != nil {
		out.State, out.Socket = "sampled", sample
	}
	e := &cache.entries[cache.next]
	e.at, e.observation = cache.last, *out
	cache.next = (cache.next + 1) % len(cache.entries)
	return out
}
