//go:build !lite && !liteweb

package editor

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"time"

	"streambridge/internal/automation"
)

// The format contains no variable-length fields. The checksum detects torn
// or corrupted files. Directory permissions protect their integrity.
const (
	deliveryMagic     = "SBD1"
	deliveryEntrySize = 2*sha256.Size + 8 + 1
	deliveryFileLimit = len(deliveryMagic) + automation.WorkflowDeliveryLimit*deliveryEntrySize + sha256.Size
)

var deliveryStates = [...]string{"uncertain", "succeeded", "failed", "canceled", "superseded"}

type workflowDeliveryLog struct {
	enabled     bool
	unavailable bool
}

func workflowDeliveryPath(path string) string {
	return filepath.Join(filepath.Dir(path), ".streambridge-workflow-delivery-"+filepath.Base(path)+".bin")
}

func (s *Server) syncWorkflowDeliveriesLocked() {
	if s.gateway == nil || s.workflowSchedule.ctx == nil || s.workflowSchedule.ctx.Err() != nil || s.workflowGraphs == nil {
		return
	}
	log := &s.workflowInput.delivery
	log.enabled = slices.ContainsFunc(s.workflowGraphs.Current.Graphs, func(g workflowGraphDefinition) bool {
		return g.PersistDeliveryReceipts
	})
	if s.workflow != nil && s.workflow.SetDeliveryDraining(!log.enabled) {
		return
	}
	path := workflowDeliveryPath(s.path)
	// Continue honoring unexpired receipts after the setting is turned off.
	if !log.enabled && workflowDiskAbsent(path) {
		log.unavailable = false
		return
	}
	log.unavailable = true
	w, err := s.workflowForEditorLocked()
	if err != nil {
		return
	}
	disk, err := openWorkflowDisk(path)
	if err != nil {
		return
	}
	records, err := disk.loadDeliveries()
	if err != nil || disk.remove(disk.name+".pending", int64(deliveryFileLimit)) != nil || w.EnableDeliveries(records, disk.saveDeliveries, disk.close) != nil {
		disk.close()
		return
	}
	log.unavailable = false
	w.SetDeliveryDraining(!log.enabled)
}

func (s *Server) stopWorkflowDeliveries() {
	s.workflowMu.Lock()
	defer s.workflowMu.Unlock()
	if s.workflow != nil {
		s.workflow.CloseDeliveries()
	}
}

func (s *Server) prepareWorkflowDeliveryLocked(event *automation.WorkflowEvent, enabled bool) error {
	log := &s.workflowInput.delivery
	if log.unavailable || enabled && (!log.enabled || s.workflowSchedule.ctx == nil || s.workflowSchedule.ctx.Err() != nil) {
		return automation.ErrWorkflowReceipt
	}
	event.PersistReceipt = enabled
	return nil
}

func (s *Server) workflowDeliveryView() any {
	s.workflowMu.Lock()
	defer s.workflowMu.Unlock()
	log := &s.workflowInput.delivery
	if s.gateway == nil || s.workflow == nil {
		return nil
	}
	stats := s.workflow.DeliveryStats()
	state := "memory"
	switch {
	case log.unavailable:
		state = "unavailable"
	case stats.Failed:
		state = "write_failed"
	case log.enabled:
		state = "ready"
	case stats.Retained > 0:
		state = "draining"
	}
	return struct {
		State string `json:"state"`
		automation.WorkflowDeliveryStats
	}{state, stats}
}

func (disk *workflowHistoryDisk) loadDeliveries() ([]automation.WorkflowDelivery, error) {
	data, err := disk.readPrivate(int64(deliveryFileLimit))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil || len(data) < len(deliveryMagic)+sha256.Size || !bytes.HasPrefix(data, []byte(deliveryMagic)) {
		return nil, automation.ErrWorkflowReceipt
	}
	end := len(data) - sha256.Size
	sum := sha256.Sum256(data[:end])
	if !bytes.Equal(data[end:], sum[:]) || (end-len(deliveryMagic))%deliveryEntrySize != 0 {
		return nil, automation.ErrWorkflowReceipt
	}
	data = data[len(deliveryMagic):end]
	records := make([]automation.WorkflowDelivery, len(data)/deliveryEntrySize)
	for i := range records {
		record := &records[i]
		copy(record.Key[:], data[:32])
		copy(record.Identity[:], data[32:64])
		deadline := int64(binary.BigEndian.Uint64(data[64:72]))
		if deadline <= 0 || int(data[72]) >= len(deliveryStates) {
			return nil, automation.ErrWorkflowReceipt
		}
		record.Expires = time.Unix(0, deadline)
		record.Status = deliveryStates[data[72]]
		data = data[deliveryEntrySize:]
	}
	return records, nil
}

func (disk *workflowHistoryDisk) saveDeliveries(records []automation.WorkflowDelivery) error {
	if len(records) > automation.WorkflowDeliveryLimit {
		return automation.ErrWorkflowReceipt
	}
	if len(records) == 0 {
		return disk.remove(disk.name, int64(deliveryFileLimit))
	}
	data := make([]byte, 0, len(deliveryMagic)+len(records)*deliveryEntrySize+sha256.Size)
	data = append(data, deliveryMagic...)
	for _, record := range records {
		status := slices.Index(deliveryStates[:], record.Status)
		if status < 0 || record.Expires.UnixNano() <= 0 {
			return automation.ErrWorkflowReceipt
		}
		data = append(data, record.Key[:]...)
		data = append(data, record.Identity[:]...)
		data = binary.BigEndian.AppendUint64(data, uint64(record.Expires.UnixNano()))
		data = append(data, byte(status))
	}
	sum := sha256.Sum256(data)
	if err := disk.replace(append(data, sum[:]...), int64(deliveryFileLimit)); err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		return nil
	}
	directory, err := disk.root.Open(".")
	if err != nil {
		return err
	}
	return errors.Join(directory.Sync(), directory.Close())
}
