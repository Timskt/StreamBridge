package gb28181

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"sync"
	"time"

	"github.com/emiago/sipgo/sip"

	"streambridge/internal/status"
)

// An initial INVITE has no local To tag yet. CANCEL must repeat that
// INVITE's addressing and top Via, including the branch and sent-by.
type inviteID struct {
	target    *targetState
	callID    string
	remoteTag string
}

type pendingInvite struct {
	id        inviteID
	sequence  uint32
	uri       string
	from      string
	to        string
	via       string
	cancelTag string // written under the registry lock, read only after finish
}

type cancelResponse struct {
	key     [sha256.Size]byte
	tag     string
	expires time.Time
}

// Successful UDP CANCEL transactions stay replayable for Timer J. Bound the
// retained state even during bursts and keep no targets or packet data alive.
const cancelHistorySize = 64

func (p *pendingInvite) cancelKey() [sha256.Size]byte {
	h := sha256.New()
	var buf [12]byte
	binary.BigEndian.PutUint64(buf[:8], p.id.target.generation)
	binary.BigEndian.PutUint32(buf[8:], p.sequence)
	h.Write(buf[:])
	for _, field := range [...]string{p.id.callID, p.id.remoteTag, p.uri, p.from, p.to, p.via} {
		binary.BigEndian.PutUint32(buf[:4], uint32(len(field)))
		h.Write(buf[:4])
		h.Write([]byte(field))
	}
	var key [sha256.Size]byte
	h.Sum(key[:0])
	return key
}

type dialogID struct {
	inviteID
	localTag string
}

type dialogEntry struct {
	id         dialogID
	inviteCSeq uint32
	acked      chan struct{}
	confirmed  time.Time
	session    *outputSession
}

type dialogRegistry struct {
	mu         sync.Mutex
	pending    map[inviteID]*pendingInvite
	entries    map[dialogID]*dialogEntry
	cancelled  *[cancelHistorySize]cancelResponse
	nextCancel int
}

func newDialogRegistry() *dialogRegistry {
	return &dialogRegistry{pending: make(map[inviteID]*pendingInvite), entries: make(map[dialogID]*dialogEntry)}
}

func requestID(req *sip.Request, target *targetState) (dialogID, error) {
	if target == nil || req.CallID() == nil || req.From() == nil || req.To() == nil || req.CSeq() == nil || req.CSeq().MethodName != req.Method {
		return dialogID{}, fmt.Errorf("incomplete SIP identity or invalid CSeq method")
	}
	remote, _ := headerParam(req.From().Params, "tag")
	local, _ := headerParam(req.To().Params, "tag")
	callID := req.CallID().Value()
	if remote == "" || callID == "" {
		return dialogID{}, fmt.Errorf("missing From tag or Call-ID")
	}
	return dialogID{inviteID: inviteID{target: target, callID: callID, remoteTag: remote}, localTag: local}, nil
}

func inviteIdentity(req *sip.Request, target *targetState) (*pendingInvite, error) {
	id, err := requestID(req, target)
	if err != nil || req.Via() == nil {
		return nil, fmt.Errorf("invalid INVITE transaction identity")
	}
	return &pendingInvite{
		id: id.inviteID, sequence: req.CSeq().SeqNo, uri: req.Recipient.String(),
		from: req.From().Value(), to: req.To().Value(), via: req.Via().Value(),
	}, nil
}

func (r *dialogRegistry) begin(invite *pendingInvite) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.pending[invite.id] != nil {
		return false
	}
	for id := range r.entries {
		if id.inviteID == invite.id {
			return false
		}
	}
	r.pending[invite.id] = invite
	return true
}

// Requires r.mu. Check completed transactions first so a retransmission
// cannot affect a newer INVITE while its original reply is still replayable.
func (r *dialogRegistry) lookupCancel(cancel *pendingInvite, now time.Time) (*pendingInvite, string) {
	if r.cancelled != nil {
		key := cancel.cancelKey()
		for i := range r.cancelled {
			cached := &r.cancelled[i]
			if cached.key == key && now.Before(cached.expires) {
				return nil, cached.tag
			}
		}
	}
	pending := r.pending[cancel.id]
	if pending == nil || *pending != *cancel {
		return nil, ""
	}
	return pending, ""
}

func (r *dialogRegistry) matchesCancel(req *sip.Request, target *targetState) bool {
	cancel, err := inviteIdentity(req, target)
	if err != nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	pending, replay := r.lookupCancel(cancel, time.Now())
	return pending != nil || replay != ""
}

func (r *dialogRegistry) cancel(req *sip.Request, target *targetState, now time.Time) string {
	cancel, err := inviteIdentity(req, target)
	if err != nil || req.Method != sip.CANCEL {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	pending, replay := r.lookupCancel(cancel, now)
	if pending == nil {
		return replay
	}
	delete(r.pending, cancel.id)
	pending.cancelTag = rand.Text()
	if r.cancelled == nil {
		r.cancelled = new([cancelHistorySize]cancelResponse)
	}
	r.cancelled[r.nextCancel] = cancelResponse{key: cancel.cancelKey(), tag: pending.cancelTag, expires: now.Add(sip.Timer_J)}
	r.nextCancel = (r.nextCancel + 1) % len(r.cancelled)
	return pending.cancelTag
}

// finish arbitrates the final INVITE response against CANCEL. Pointer
// equality also prevents an old handler from committing a new transaction.
func (r *dialogRegistry) finish(invite *pendingInvite, entry *dialogEntry) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.pending[invite.id] != invite {
		return false
	}
	delete(r.pending, invite.id)
	if entry != nil {
		r.entries[entry.id] = entry
	}
	return true
}

func (r *dialogRegistry) matchesChannel(id dialogID, channel string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.entries[id]
	if entry == nil || channel == "" {
		return entry != nil
	}
	if channel == id.target.cfg.ChannelID {
		return entry.session == nil || entry.session.channelID == ""
	}
	return entry.session != nil && entry.session.channelID == channel
}

func (r *dialogRegistry) sessionsForTarget(target *targetState) []*outputSession {
	r.mu.Lock()
	defer r.mu.Unlock()
	var sessions []*outputSession
	for id, entry := range r.entries {
		if id.target == target && entry.session != nil {
			sessions = append(sessions, entry.session)
		}
	}
	return sessions
}

func (r *dialogRegistry) detachTargetSessions(target *targetState, closing []*outputSession) []*outputSession {
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, entry := range r.entries {
		if id.target != target {
			continue
		}
		delete(r.entries, id)
		if entry.session != nil {
			closing = append(closing, entry.session)
		}
	}
	return closing
}

type sessionStats struct {
	since                       time.Time
	playback                    status.PlaybackSample
	confirmed                   uint64
	active                      int
	pending                     int
	awaitingVideo               int
	queued                      int
	wait, gap                   int64
	firstVideoMS, maxVideoGapMS int64
	queuePeakFrames             int
	tcpWriteMS, maxTCPWriteMS   int64
	tcpSlowWrites               uint64
}

func (r *dialogRegistry) sessionCounts(now time.Time, targets int) map[*targetState]sessionStats {
	r.mu.Lock()
	defer r.mu.Unlock()
	counts := make(map[*targetState]sessionStats, min(targets, len(r.entries)))
	for id, entry := range r.entries {
		count := counts[id.target]
		select {
		case <-entry.acked:
			count.active++
			if count.active == 1 {
				count.confirmed = id.target.confirmed.Load() // Ack changes this under r.mu.
			}
			if count.since.IsZero() || entry.confirmed.Before(count.since) {
				count.since = entry.confirmed
			}
			if entry.session != nil {
				if call := entry.session.playback; call != nil {
					call.addStats(&count, now)
				} else {
					count.queued += len(entry.session.currentInput().C)
				}
				if last := entry.session.lastVideo.Load(); !last.IsZero() {
					first := entry.session.firstVideo.Load()
					count.firstVideoMS = max(count.firstVideoMS, first.Sub(entry.confirmed).Milliseconds())
					count.gap = max(count.gap, int64(now.Sub(last)/time.Second))
					count.maxVideoGapMS = max(count.maxVideoGapMS, entry.session.maxVideoGapMS.Load())
				} else {
					count.awaitingVideo++
					count.wait = max(count.wait, int64(now.Sub(entry.confirmed)/time.Second))
				}
			}
		default:
			count.pending++
		}
		counts[id.target] = count
	}
	return counts
}

func (r *dialogRegistry) Ack(req *sip.Request, target *targetState) error {
	id, err := requestID(req, target)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.entries[id]
	if entry == nil || req.Method != sip.ACK || req.CSeq().SeqNo != entry.inviteCSeq {
		return fmt.Errorf("ACK does not match an INVITE")
	}
	select {
	case <-entry.acked:
	default:
		entry.confirmed = time.Now()
		if entry.session != nil && entry.session.playback != nil {
			entry.session.playback.ack(entry.confirmed)
		}
		target.confirmed.Add(1)
		close(entry.acked)
	}
	return nil
}

func (r *dialogRegistry) Close(req *sip.Request, target *targetState) (*dialogEntry, error) {
	id, err := requestID(req, target)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.entries[id]
	if entry == nil || req.Method != sip.BYE || req.CSeq().SeqNo <= entry.inviteCSeq {
		return nil, fmt.Errorf("BYE does not match an active dialog or advance its CSeq")
	}
	delete(r.entries, id)
	return entry, nil
}

func (r *dialogRegistry) remove(entry *dialogEntry, onlyUnacked bool) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.entries[entry.id] != entry {
		return false
	}
	if onlyUnacked {
		select {
		case <-entry.acked:
			return false
		default:
		}
	}
	delete(r.entries, entry.id)
	return true
}

func (r *dialogRegistry) stopAll() {
	r.mu.Lock()
	entries := r.entries
	r.entries = make(map[dialogID]*dialogEntry)
	r.mu.Unlock()
	for _, entry := range entries {
		entry.session.close()
	}
}

func (r *dialogRegistry) stopRetired() {
	var sessions []*outputSession
	r.mu.Lock()
	for id, entry := range r.entries {
		if id.target.ctx.Err() != nil {
			delete(r.entries, id)
			sessions = append(sessions, entry.session)
		}
	}
	r.mu.Unlock()
	// close calls back into remove, so it must run outside the lock.
	for _, session := range sessions {
		session.close()
	}
}
