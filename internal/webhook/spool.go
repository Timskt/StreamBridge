package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"streambridge/internal/status"
)

const (
	maxBacklog    = 32
	maxSpoolBytes = 256 << 10
	replayTTL     = 24 * time.Hour
)

// Only the receiver's existing worker touches the journal. Bind the entire
// record to the receiver so a configuration change cannot redirect old alerts.
type spool struct {
	root  *os.Root
	name  string
	key   [32]byte
	items []pendingEvent
	dirty bool
}

// Scheduling metadata belongs only to the journal. Sign and send the
// embedded event alone to preserve the receiver's deduplication key.
type pendingEvent struct {
	event
	NotBefore time.Time `json:"not_before"`
}

func (s *spool) tag(data []byte) []byte {
	mac := hmac.New(sha256.New, s.key[:])
	mac.Write(data)
	return mac.Sum(nil)
}

func loadSpool(root *os.Root, slot int, endpoint, secret string) (*spool, error) {
	s := &spool{root: root, name: fmt.Sprintf("streambridge-webhook-%d.v1", slot), key: sha256.Sum256([]byte(endpoint + "\x00" + secret))}
	invalid := errors.New("webhook journal invalid or receiver changed; archive the previous journal before starting")
	info, err := root.Lstat(s.name)
	if os.IsNotExist(err) {
		return s, nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxSpoolBytes || info.Size() < sha256.Size {
		return nil, invalid
	}
	file, err := root.Open(s.name)
	if err != nil {
		return nil, invalid
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxSpoolBytes+1))
	if err != nil || len(data) < sha256.Size || len(data) > maxSpoolBytes {
		return nil, invalid
	}
	body := data[sha256.Size:]
	if !hmac.Equal(s.tag(body), data[:sha256.Size]) || json.Unmarshal(body, &s.items) != nil || len(s.items) > maxBacklog {
		return nil, invalid
	}
	for _, item := range s.items {
		if item.Time.IsZero() || item.Time.After(time.Now().Add(time.Minute)) {
			return nil, invalid
		}
		switch item.Type {
		case "streambridge.alert":
			if item.Workflow != nil {
				return nil, invalid
			}
		case "streambridge.workflow":
			if item.Workflow == nil || !item.Workflow.valid() || item.Alert != (status.Alert{}) {
				return nil, invalid
			}
		default:
			return nil, invalid
		}
	}
	return s, nil
}

func (s *spool) save() error {
	if len(s.items) == 0 {
		err := s.root.Remove(s.name)
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	body, err := json.Marshal(s.items)
	if err != nil || len(body)+sha256.Size > maxSpoolBytes {
		return errors.New("webhook journal limit exceeded")
	}
	tmp := s.name + ".tmp"
	if info, err := s.root.Lstat(tmp); err == nil {
		if !info.Mode().IsRegular() {
			return errors.New("invalid webhook temporary file")
		}
		if err := s.root.Remove(tmp); err != nil {
			return err
		}
	}
	f, err := s.root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer s.root.Remove(tmp)
	_, err = f.Write(append(s.tag(body), body...))
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return s.root.Rename(tmp, s.name)
}

func (c *Client) persist() {
	c.backlog.Store(int32(len(c.spool.items)))
	c.spool.dirty = c.spool.save() != nil
	if c.spool.dirty {
		c.spoolErrors.Add(1)
	}
}

func (c *Client) storeFailure(item pendingEvent) {
	s := c.spool
	if len(s.items) == maxBacklog {
		s.items = append(s.items[:0], s.items[1:]...)
		c.dropped.Add(1)
	}
	s.items = append(s.items, item)
	c.persist()
}

func (c *Client) replayOne() {
	c.replayAt(time.Now())
}

func (c *Client) replayAt(now time.Time) {
	s := c.spool
	if c.ctx.Err() != nil {
		return
	}
	kept := s.items[:0]
	ready := -1
	for _, item := range s.items {
		// A renamed receiver or a revoked opt-in must not inherit old
		// workflow notifications, even when the URL and key are unchanged.
		if item.Workflow != nil && item.Workflow.Receiver != c.workflowReceiver {
			c.dropped.Add(1)
			s.dirty = true
			continue
		}
		if now.Sub(item.Time) >= replayTTL {
			c.expired.Add(1)
			s.dirty = true
			continue
		}
		if ready < 0 && !now.Before(item.NotBefore) {
			ready = len(kept)
		}
		kept = append(kept, item)
	}
	clear(s.items[len(kept):])
	s.items = kept
	if ready >= 0 {
		item := kept[ready]
		outcome, next := c.send(item.event)
		copy(kept[ready:], kept[ready+1:])
		if outcome == deliveryDeferred {
			item.NotBefore = next
			kept[len(kept)-1] = item
		} else {
			if outcome == deliverySent {
				c.replayed.Add(1)
			}
			kept[len(kept)-1] = pendingEvent{}
			s.items = kept[:len(kept)-1]
		}
		s.dirty = true
	}
	if s.dirty {
		c.persist()
	}
}
