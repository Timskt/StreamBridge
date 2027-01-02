package gb28181

import (
	"net"
	"sync"
	"time"

	"streambridge/internal/media"
	"streambridge/internal/status"
)

// Entries own only scalar observations and the live queue while active. Never
// retain a closed session, credentials, network endpoints or a media buffer.
type playbackHistory struct {
	mu             sync.Mutex
	count          uint64
	recent         [64]*playbackCall
	frozenSnapshot []status.Playback
}

type playbackCall struct {
	mu                   sync.Mutex
	data                 status.Playback
	start, last, writing time.Time
	videoWriteStart      time.Time
	writeEpoch           uint64 // the input epoch owned by the current write
	lastAudioMS          int64
	queue                media.QueueMonitor
	marks                *playbackMilestones
}

// Milestones are immutable once published. Keep them in one allocation,
// separate from the call so exported snapshots don't retain the live queue.
type playbackMilestones struct {
	sdp, answer, ack, connected, wait, key, first, second, last, closed int64
}

func (h *playbackHistory) begin(target *targetState, start time.Time) *playbackCall {
	p := &playbackCall{start: start, marks: new(playbackMilestones)}
	p.data = status.Playback{StartedUnixMS: start.UnixMilli(), Stage: "invite", ExternalDecode: "unknown"}
	if target != nil {
		p.data.Source, p.data.Target = target.sourceID, target.cfg.ID
		p.data.TargetGeneration = target.generation
	}
	h.mu.Lock()
	p.data.ID = h.count + 1
	h.recent[h.count%uint64(len(h.recent))] = p
	h.count++
	h.frozenSnapshot = nil
	h.mu.Unlock()
	return p
}

func (h *playbackHistory) snapshot(now time.Time) []status.Playback {
	h.mu.Lock()
	if h.frozenSnapshot != nil {
		rows := h.frozenSnapshot
		h.mu.Unlock()
		return rows
	}
	recent, count := h.recent, h.count
	h.mu.Unlock()
	if count == 0 {
		return nil
	}
	rows := make([]status.Playback, min(count, uint64(len(recent))))
	var activeLast *[len(recent)]int64
	closed := true
	for i := range rows {
		p := recent[(count-1-uint64(i))%uint64(len(recent))]
		p.mu.Lock()
		if p.data.ClosedMS == nil {
			closed = false
			if activeLast == nil {
				activeLast = new([len(recent)]int64)
			}
			rows[i] = p.snapshotLocked(now, &activeLast[i])
		} else {
			rows[i] = p.snapshotLocked(now, nil)
		}
		p.mu.Unlock()
	}
	// Closed calls never change. Reuse one immutable view until the next
	// INVITE without keeping queues or sessions alive. Never publish a cache
	// for a ring that changed while we were reading the calls.
	if closed {
		h.mu.Lock()
		if h.count == count {
			h.frozenSnapshot = rows
		}
		h.mu.Unlock()
	}
	return rows
}

func (p *playbackCall) mark(dst *int64, at time.Time) *int64 {
	*dst = max(0, at.Sub(p.start).Milliseconds())
	return dst
}

func (p *playbackCall) sdp(tcp bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.data.ClosedMS != nil {
		return
	}
	p.data.SDPMS = p.mark(&p.marks.sdp, time.Now())
	p.data.Stage, p.data.Transport = "sdp", "udp"
	if tcp {
		p.data.Transport = "tcp"
	}
}

func (p *playbackCall) answer(queue media.QueueMonitor, route status.PlaybackRoute, mode string, sameEndpoint bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.data.ClosedMS != nil {
		return
	}
	p.queue = queue
	p.data.MediaRoute = route
	p.data.ContactMode = mode
	p.data.ResponseRoute = "source"
	if !sameEndpoint {
		p.data.ResponseRoute = "via"
	}
	p.data.AnswerMS = p.mark(&p.marks.answer, time.Now())
	p.data.Stage, p.data.SIPStatus = "waiting_ack", 200
}

func (p *playbackCall) retryAnswer() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.data.ClosedMS == nil {
		p.data.ResponseRetries++
	}
}

func (p *playbackCall) ackTimeout(datagrams uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.data.ClosedMS == nil {
		p.data.ACKDatagrams = datagrams
	}
}

func (p *playbackCall) ack(at time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.data.ClosedMS != nil {
		return
	}
	p.data.ACKMS = p.mark(&p.marks.ack, at)
	if p.data.Transport == "tcp" {
		p.data.Stage = "connecting"
	}
}

func (p *playbackCall) ready(wait bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.data.ClosedMS != nil {
		return
	}
	now := time.Now()
	if p.data.Transport == "tcp" {
		p.data.ConnectedMS = p.mark(&p.marks.connected, now)
	}
	p.data.Stage = "waiting_video"
	// A queued rebind can commit between the writer's input check and ready.
	if wait || p.data.MediaEpoch != 0 {
		p.waitKeyframeLocked()
	}
}

// Stage follows the current route. The first wait and first video milestones
// belong to the whole INVITE and must never move when a route is replaced.
func (p *playbackCall) waitKeyframeLocked() {
	d := &p.data
	if d.RouteVideoFrames > 0 {
		if d.Stage != "recovering" {
			d.Stage = "recovering"
			d.Recoveries++
		}
		return
	}
	d.Stage = "waiting_keyframe"
	if d.WaitKeyframeMS == nil && d.KeyframeMS == nil && d.FirstVideoMS == nil {
		d.WaitKeyframeMS = p.mark(&p.marks.wait, time.Now())
	}
}

// Initial activation after ACK is still the same route and media epoch.
func (p *playbackCall) attachQueue(queue media.QueueMonitor) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.data.ClosedMS == nil {
		p.queue = queue
	}
}

// replaceQueue retires the old subscription after the media switch has
// drained it. Media writes never need to lock the queue to update playback.
func (p *playbackCall) replaceQueue(next media.QueueMonitor, route status.PlaybackRoute) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.data.ClosedMS != nil {
		return
	}
	p.data.Queue = p.queueStats()
	p.data.Queue.QueuedFrames = 0
	p.data.MediaEpoch++
	p.data.MediaRoute = route
	p.data.RouteVideoFrames = 0
	p.data.RouteSlowWrites = 0
	p.queue = next
	if p.data.Stage != "waiting_ack" && p.data.Stage != "connecting" {
		p.waitKeyframeLocked()
	}
}

// An alias can change even when its fanout is reused by the new route.
func (p *playbackCall) updateMediaRoute(route status.PlaybackRoute) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.data.ClosedMS == nil {
		p.data.MediaRoute = route
	}
}

func (p *playbackCall) queueStats() media.QueueStats {
	stats := p.data.Queue
	stats.Accumulate(p.queue.QueueStats())
	return stats
}

func (p *playbackCall) beforeWrite(unit media.PSFrame, skipped bool, epoch uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	d := &p.data
	if d.ClosedMS != nil {
		return
	}
	if skipped {
		if epoch == d.MediaEpoch {
			p.waitKeyframeLocked()
		}
		return
	}
	if !unit.Marker && d.Transport != "tcp" {
		return
	}
	now := time.Now()
	p.writeEpoch = epoch
	if d.Transport == "tcp" {
		p.writing = now
	}
	if unit.Marker {
		p.videoWriteStart = now
	}
	if unit.Marker && unit.Random && d.KeyframeMS == nil {
		d.KeyframeMS = p.mark(&p.marks.key, now)
	}
}

func (p *playbackCall) finishWrite(now time.Time) {
	if p.writing.IsZero() {
		return
	}
	ms := now.Sub(p.writing).Milliseconds()
	p.data.MaxTCPWriteMS = max(p.data.MaxTCPWriteMS, ms)
	if ms >= 100 {
		p.data.TCPSlowWrites++
		if p.writeEpoch == p.data.MediaEpoch {
			p.data.RouteSlowWrites++
		}
	}
	p.writing = time.Time{}
}

func (p *playbackCall) discardWrite() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.finishWrite(time.Now())
	p.videoWriteStart = time.Time{}
	if p.data.ClosedMS == nil && p.writeEpoch == p.data.MediaEpoch {
		p.waitKeyframeLocked()
	}
}

// Sample only on failure, before the TCP socket is closed. No OS calls
// are made under the history lock or during normal video delivery.
func (p *playbackCall) writeFailure(writer *RTPWriter, frame media.PSFrame) {
	now := time.Now()
	packets := (len(frame.Payload) + rtpMaxPayload - 1) / rtpMaxPayload
	failure := &status.TCPWriteFailure{
		FrameBytes:   len(frame.Payload) + packets*(rtpRecordSize-rtpMaxPayload),
		WrittenBytes: writer.frameWritten,
		Video:        frame.Marker,
		Keyframe:     frame.Random && frame.Marker,
	}
	if conn, ok := writer.tcp.(*net.TCPConn); ok {
		if raw, err := conn.SyscallConn(); err == nil {
			if err := raw.Control(func(fd uintptr) { failure.Socket = sampleTCP(fd) }); err != nil {
				failure.Socket = nil
			}
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.data.ClosedMS == nil {
		p.finishWrite(now)
		p.data.TCPFailure = failure
	}
}

func (p *playbackCall) sent(unit media.PSFrame, now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	d := &p.data
	if d.ClosedMS != nil {
		return
	}
	p.finishWrite(now)
	d.Bytes += uint64(len(unit.Payload))
	if !unit.Marker {
		d.AudioPackets++
		p.lastAudioMS = max(0, now.Sub(p.start).Milliseconds())
		if d.VideoFrames != 0 {
			// Sample at audio writes. This is the difference between the two
			// latest media timestamps, not a receiver's measured lip sync.
			d.AudioLeadMS = int64(int32(unit.Timestamp90k-d.VideoPTS90k)) / 90
		}
		return
	}
	if d.VideoFrames > 0 && !unit.Discontinuity {
		// Signed deltas handle RTP clock wrap. B pictures can make PTS go
		// backwards while DTS continues to increase in decode order.
		if int32(unit.Timestamp90k-d.VideoPTS90k) < 0 {
			d.ReorderedPTS++
		}
		if int32(unit.DecodeTime90k-d.VideoDTS90k) < 0 {
			d.DTSRegressions++
		}
	}
	d.VideoPTS90k, d.VideoDTS90k = unit.Timestamp90k, unit.DecodeTime90k
	gap := now.Sub(p.last).Milliseconds()
	longest := d.VideoFrames > 0 && gap > d.MaxVideoGapMS
	timing := &d.VideoTiming
	if longest {
		d.MaxVideoGapMS = gap
		timing.GapAtMS, timing.GapProcessingMS, timing.GapQueueMS, timing.GapWriteMS = 0, 0, 0, 0
	}
	if processing, queued, ok := unit.VideoTiming(p.videoWriteStart); ok {
		write := now.Sub(p.videoWriteStart)
		timing.Samples++
		timing.MaxProcessingMS = max(timing.MaxProcessingMS, processing.Milliseconds())
		timing.MaxQueueMS = max(timing.MaxQueueMS, queued.Milliseconds())
		timing.MaxTotalMS = max(timing.MaxTotalMS, (processing + queued + write).Milliseconds())
		if longest {
			timing.GapAtMS = now.Sub(p.start).Milliseconds()
			timing.GapProcessingMS = processing.Milliseconds()
			timing.GapQueueMS = queued.Milliseconds()
			timing.GapWriteMS = write.Milliseconds()
		}
	}
	p.videoWriteStart = time.Time{}
	d.VideoFrames++
	if d.VideoFrames == 1 {
		d.FirstVideoMS = p.mark(&p.marks.first, now)
	} else if d.VideoFrames == 2 {
		d.SecondVideoMS = p.mark(&p.marks.second, now)
	}
	p.last = now
	// A blocked write can complete on a retired route. It still reached the
	// socket, but tells us nothing about the new route's first picture.
	if p.writeEpoch != d.MediaEpoch {
		return
	}
	d.RouteVideoFrames++
	if d.RouteVideoFrames == 1 {
		d.Stage = "first_video"
	} else {
		d.Stage = "streaming"
	}
}

func (p *playbackCall) end(code int, reason string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	d := &p.data
	if d.ClosedMS != nil {
		return
	}
	now := time.Now()
	d.Queue = p.queueStats()
	d.Queue.QueuedFrames = 0
	p.queue = media.QueueMonitor{}
	p.finishWrite(now)
	d.ClosedMS = p.mark(&p.marks.closed, now)
	if !p.last.IsZero() {
		d.LastVideoMS = p.mark(&p.marks.last, p.last)
	}
	d.Reason, d.Stage = reason, "closed"
	if code != 0 || reason == "response_failed" {
		d.SIPStatus, d.Stage = code, "rejected"
		d.AnswerMS = nil
	}
}

func (p *playbackCall) writeDuration(now time.Time) int64 {
	if p.writing.IsZero() {
		return 0
	}
	return max(0, now.Sub(p.writing).Milliseconds())
}

func (p *playbackCall) addStats(count *sessionStats, now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.data.VideoFrames > 0 {
		count.playback.Producing++
		count.playback.VideoFrames += p.data.VideoFrames
		count.playback.Bytes += p.data.Bytes
	}
	queue := p.queueStats()
	count.queued += queue.QueuedFrames
	count.queuePeakFrames = max(count.queuePeakFrames, queue.PeakFrames)
	count.tcpWriteMS = max(count.tcpWriteMS, p.writeDuration(now))
	count.maxTCPWriteMS = max(count.maxTCPWriteMS, p.data.MaxTCPWriteMS, count.tcpWriteMS)
	count.tcpSlowWrites += p.data.TCPSlowWrites
}

func (p *playbackCall) snapshot(now time.Time, last *int64) status.Playback {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.snapshotLocked(now, last)
}

func (p *playbackCall) snapshotLocked(now time.Time, last *int64) status.Playback {
	d := p.data
	d.Queue = p.queueStats()
	d.QueuedFrames, d.QueuePeakFrames = d.Queue.QueuedFrames, d.Queue.PeakFrames
	d.ElapsedMS = max(0, now.Sub(p.start).Milliseconds())
	if d.ClosedMS != nil {
		d.ElapsedMS = *d.ClosedMS
	} else if !p.last.IsZero() {
		d.LastVideoMS = p.mark(last, p.last)
	}
	if d.LastVideoMS != nil {
		d.VideoGapMS = max(0, d.ElapsedMS-*d.LastVideoMS)
	}
	if d.AudioPackets > 0 {
		d.AudioGapMS = max(0, d.ElapsedMS-p.lastAudioMS)
	}
	d.TCPWriteMS = p.writeDuration(now)
	d.PreviousWrite = !p.writing.IsZero() && p.writeEpoch != d.MediaEpoch
	d.MaxTCPWriteMS = max(d.MaxTCPWriteMS, d.TCPWriteMS)
	// UDP output may start before ACK. Keep the outstanding exchange visible.
	if d.ClosedMS == nil && d.AnswerMS != nil && d.ACKMS == nil {
		d.Stage = "waiting_ack"
	}
	return d
}
