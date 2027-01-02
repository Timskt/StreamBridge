//go:build !lite && !liteweb

package editor

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"

	"streambridge/internal/automation"
	"streambridge/internal/mqttclient"
)

func postWorkflowDelivery(t *testing.T, s *Server, code, id, trigger string, status int, delivery string) {
	t.Helper()
	request := workflowInputRequest(s, `{"node_id":"graph.sensor","payload":{"trigger":"`+trigger+`"}}`)
	request.Header.Set("Authorization", "Bearer "+code)
	request.Header.Set("X-Idempotency-Key", id)
	reply := httptest.NewRecorder()
	s.ServeHTTP(reply, request)
	if reply.Code != status || reply.Header().Get("X-Workflow-Delivery") != delivery {
		t.Fatalf("response %d delivery %q, wanted %d %q", reply.Code, reply.Header().Get("X-Workflow-Delivery"), status, delivery)
	}
	if status == http.StatusServiceUnavailable && reply.Header().Get("X-Workflow-Reason") != "receipt_unavailable" {
		t.Fatal("missing machine-readable persistence failure")
	}
}

func checkWorkflowDeliveryState(t *testing.T, s *Server, state string, retained int) {
	t.Helper()
	response := httptest.NewRecorder()
	s.ServeHTTP(response, workflowRequest(s, http.MethodGet, ""))
	var status struct {
		Store struct {
			State string `json:"state"`
			automation.WorkflowDeliveryStats
		} `json:"delivery_receipts"`
	}
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &status) != nil || status.Store.State != state ||
		status.Store.Retained != retained || status.Store.Limit != automation.WorkflowDeliveryLimit {
		t.Fatalf("unexpected store status: %+v", status.Store)
	}
}

func TestWorkflowDeliveryHTTPAndMQTTAuthorizationAfterRestart(t *testing.T) {
	configured := testEditor(t)
	graph := workflowScheduleExample()
	graph.PersistDeliveryReceipts = true
	var revision uint64
	graphCommand(t, configured, workflowGraphCommand{Operation: "save", Revision: &revision, Graph: &graph}, 200)
	const event = "stable-external-event-id"
	const value = "private-test-value"
	const sender = "synthetic-account"
	postWorkflowDelivery(t, configured, configured.Code(), event, value, 503, "")
	open := func(write string) (*Server, string) {
		t.Helper()
		s := openWorkflowHistoryGateway(t, configured.path)
		account := monitorAccount{ID: sender, Role: "integration", Code: rand.Text(), Workflows: []string{graph.ID}, Write: []string{write}}
		data, err := json.Marshal([]monitorAccount{account})
		if err != nil || s.ConfigureAccounts(string(data)) != nil {
			t.Fatal("could not configure test account")
		}
		return s, account.Code
	}
	first, original := open("web:last_event")
	checkWorkflowDeliveryState(t, first, "ready", 0)
	postWorkflowDelivery(t, first, original, event, value, 200, "")
	message := mqttclient.WorkflowMessage{GraphID: graph.ID, ID: "mqtt-test-event", Payload: []byte(`{"trigger":"private-test-value"}`)}
	if !errors.Is(first.mqttWorkflowInput(t.Context(), message), automation.ErrWorkflowNode) {
		t.Fatal("accepted a durable MQTT event without an integration account")
	}
	message.AccountID = sender
	if err := first.mqttWorkflowInput(t.Context(), message); err != nil {
		t.Fatal(err)
	}
	checkWorkflowDeliveryState(t, first, "ready", 2)
	first.stopWorkflowScheduler()
	first.Close()
	path := workflowDeliveryPath(configured.path)
	data, err := os.ReadFile(path)
	if err != nil || len(data) != len(deliveryMagic)+2*deliveryEntrySize+sha256.Size {
		t.Fatal("receipt file missing or invalid length")
	}
	for _, plain := range []string{event, message.ID, sender, original, value, graph.ID, "last_event"} {
		if bytes.Contains(data, []byte(plain)) {
			t.Fatal("the receipt file contains caller or event data")
		}
	}
	if info, err := os.Stat(path); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatal("receipt file is not private")
	}
	denied, secret := open("web:other")
	postWorkflowDelivery(t, denied, secret, event, value, 403, "")
	if !errors.Is(denied.mqttWorkflowInput(t.Context(), message), automation.ErrWorkflowNode) {
		t.Fatal("denied MQTT caller could inspect the original receipt")
	}
	denied.stopWorkflowScheduler()
	denied.Close()
	second, rotated := open("web:last_event")
	postWorkflowDelivery(t, second, rotated, event, value, 409, "succeeded")
	postWorkflowDelivery(t, second, rotated, event, "new", 409, "conflict")
	postWorkflowDelivery(t, second, second.Code(), event, value, 409, "conflict")
	postWorkflowDelivery(t, second, rotated, message.ID, value, 409, "conflict")
	if !errors.Is(second.mqttWorkflowInput(t.Context(), message), automation.ErrWorkflowDuplicate) {
		t.Fatal("MQTT redelivery reached the action after restart")
	}
	if len(second.workflow.History()) != 0 {
		t.Fatal("redelivery created a new workflow execution")
	}
	graph.PersistDeliveryReceipts = false
	revision++
	graphCommand(t, second, workflowGraphCommand{Operation: "save", Revision: &revision, Graph: &graph}, 200)
	checkWorkflowDeliveryState(t, second, "draining", 2)
	second.stopWorkflowScheduler()
	second.Close()
	third, code := open("web:last_event")
	checkWorkflowDeliveryState(t, third, "draining", 2)
	postWorkflowDelivery(t, third, code, event, value, 409, "succeeded")
	postWorkflowDelivery(t, third, code, "new-memory-only", value, 200, "")
	if fresh, err := os.ReadFile(path); err != nil || !bytes.Equal(data, fresh) {
		t.Fatal("checking an old receipt extended its lifetime or persisted new entries after opt-out")
	}
}

func TestWorkflowDeliveryDefaultAndPersistenceFailures(t *testing.T) {
	configured := testEditor(t)
	first := openWorkflowHistoryGateway(t, configured.path)
	graph := workflowScheduleExample()
	var revision uint64
	graphCommand(t, first, workflowGraphCommand{Operation: "save", Revision: &revision, Graph: &graph}, 200)
	checkWorkflowDeliveryState(t, first, "memory", 0)
	postWorkflowDelivery(t, first, first.Code(), "memory", "value", 200, "")
	path := workflowDeliveryPath(configured.path)
	for _, suffix := range []string{"", ".pending", ".lock"} {
		if _, err := os.Lstat(path + suffix); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("default policy created a delivery file")
		}
	}
	graph.PersistDeliveryReceipts = true
	revision++
	graphCommand(t, first, workflowGraphCommand{Operation: "save", Revision: &revision, Graph: &graph}, 200)
	checkWorkflowDeliveryState(t, first, "ready", 0)
	postWorkflowDelivery(t, first, first.Code(), "memory", "value", 409, "succeeded")
	other := openWorkflowHistoryGateway(t, configured.path)
	checkWorkflowDeliveryState(t, other, "unavailable", 0)
	postWorkflowDelivery(t, other, other.Code(), "rejected", "value", 503, "")
	other.stopWorkflowScheduler()
	other.Close()
	if err := os.Mkdir(path+".pending", 0700); err != nil {
		t.Fatal(err)
	}
	postWorkflowDelivery(t, first, first.Code(), "blocked", "value", 503, "")
	checkWorkflowDeliveryState(t, first, "write_failed", 0)
	if len(first.workflow.History()) != 1 {
		t.Fatal("failed reservation ran an action")
	}
	if err := os.Remove(path + ".pending"); err != nil {
		t.Fatal(err)
	}
	postWorkflowDelivery(t, first, first.Code(), "blocked", "value", 200, "")
	checkWorkflowDeliveryState(t, first, "ready", 1)
	first.stopWorkflowScheduler()
	first.Close()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data[len(data)-1] ^= 1
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	corrupt := openWorkflowHistoryGateway(t, configured.path)
	checkWorkflowDeliveryState(t, corrupt, "unavailable", 0)
	postWorkflowDelivery(t, corrupt, corrupt.Code(), "blocked", "value", 503, "")
	if current, err := os.ReadFile(path); err != nil || !bytes.Equal(data, current) {
		t.Fatal("unreadable delivery file was overwritten")
	}
}

func TestWorkflowDeliveryDiskLimitAndExpiry(t *testing.T) {
	disk, err := openWorkflowDisk(workflowDeliveryPath(filepath.Join(t.TempDir(), "gateway.yaml")))
	if err != nil {
		t.Fatal(err)
	}
	defer disk.close()
	records := make([]automation.WorkflowDelivery, automation.WorkflowDeliveryLimit)
	for i := range records {
		records[i] = automation.WorkflowDelivery{Key: sha256.Sum256([]byte(strconv.Itoa(i))), Expires: time.Now().Add(-time.Second), Status: deliveryStates[i%len(deliveryStates)]}
	}
	if disk.saveDeliveries(records) != nil || disk.saveDeliveries(append(records, records[0])) == nil {
		t.Fatal("delivery file capacity mismatch")
	}
	if info, err := disk.root.Stat(disk.name); err != nil || info.Size() != int64(deliveryFileLimit) {
		t.Fatal("unexpected maximum delivery file size")
	}
	loaded, err := disk.loadDeliveries()
	if err != nil || len(loaded) != len(records) {
		t.Fatal("full file did not reload", err)
	}
	for i := range records {
		if records[i].Status != loaded[i].Status || !records[i].Expires.Equal(loaded[i].Expires) || records[i].Key != loaded[i].Key {
			t.Fatal("delivery fields changed in the disk round-trip")
		}
	}
	s := &Server{}
	w, err := s.workflowForEditor()
	if err != nil || w.EnableDeliveries(loaded, disk.saveDeliveries, nil) != nil {
		t.Fatal("could not load expired file")
	}
	defer w.CloseDeliveries()
	if _, err := disk.root.Stat(disk.name); !errors.Is(err, os.ErrNotExist) || w.DeliveryStats().Retained != 0 {
		t.Fatal("expired file was retained")
	}
}

func TestWorkflowDeliveryOptOutReleasesIdleLock(t *testing.T) {
	configured := testEditor(t)
	s := openWorkflowHistoryGateway(t, configured.path)
	graph := workflowScheduleExample()
	graph.PersistDeliveryReceipts = true
	var revision uint64
	graphCommand(t, s, workflowGraphCommand{Operation: "save", Revision: &revision, Graph: &graph}, 200)
	path := workflowDeliveryPath(configured.path)
	if disk, err := openWorkflowDisk(path); err == nil {
		disk.close()
		t.Fatal("active store did not hold its instance lock")
	}
	graph.PersistDeliveryReceipts = false
	revision++
	graphCommand(t, s, workflowGraphCommand{Operation: "save", Revision: &revision, Graph: &graph}, 200)
	checkWorkflowDeliveryState(t, s, "memory", 0)
	disk, err := openWorkflowDisk(path)
	if err != nil {
		t.Fatal("empty disabled store did not release its instance lock")
	}
	disk.close()
}

func TestWorkflowDeliveryOptOutCleansInterruptedFirstWrite(t *testing.T) {
	configured := testEditor(t)
	path := workflowDeliveryPath(configured.path)
	if err := os.WriteFile(path+".pending", []byte("interrupted write"), 0600); err != nil {
		t.Fatal(err)
	}
	s := openWorkflowHistoryGateway(t, configured.path)
	checkWorkflowDeliveryState(t, s, "memory", 0)
	if _, err := os.Lstat(path + ".pending"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("first interrupted receipt write left behind after opt-out: %v", err)
	}
	disk, err := openWorkflowDisk(path)
	if err != nil {
		t.Fatal("empty disabled store held its instance lock")
	}
	disk.close()
}

func TestWorkflowDeliveryRejectsLinkedOrPublicFiles(t *testing.T) {
	for _, kind := range []string{"symlink", "hardlink", "public", "oversized"} {
		t.Run(kind, func(t *testing.T) {
			root := t.TempDir()
			path := workflowDeliveryPath(filepath.Join(root, "gateway.yaml"))
			disk, err := openWorkflowDisk(path)
			if err != nil {
				t.Fatal(err)
			}
			defer disk.close()
			records := []automation.WorkflowDelivery{{Status: "succeeded", Expires: time.Now().Add(time.Minute)}}
			if err := disk.saveDeliveries(records); err != nil {
				t.Fatal(err)
			}
			peer := filepath.Join(root, "other")
			switch kind {
			case "symlink":
				if err := os.Rename(path, peer); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Base(peer), path); err != nil {
					t.Skip("symlinks unavailable")
				}
			case "hardlink":
				if err := os.Link(path, peer); err != nil {
					t.Skip("hardlinks unavailable")
				}
			case "public":
				if runtime.GOOS == "windows" {
					t.Skip("Windows uses directory ACLs")
				}
				if err := os.Chmod(path, 0644); err != nil {
					t.Fatal(err)
				}
			case "oversized":
				if err := os.Truncate(path, int64(deliveryFileLimit)+1); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := disk.loadDeliveries(); err == nil || disk.saveDeliveries(records) == nil || disk.saveDeliveries(nil) == nil {
				t.Fatal("insecure receipt file was read, replaced, or removed")
			}
		})
	}
}

func BenchmarkWorkflowDeliveryDisk(b *testing.B) {
	for _, count := range []int{1, automation.WorkflowDeliveryLimit} {
		b.Run(strconv.Itoa(count), func(b *testing.B) {
			disk, err := openWorkflowDisk(workflowDeliveryPath(filepath.Join(b.TempDir(), "gateway.yaml")))
			if err != nil {
				b.Fatal(err)
			}
			defer disk.close()
			records := make([]automation.WorkflowDelivery, count)
			for i := range records {
				records[i] = automation.WorkflowDelivery{Key: sha256.Sum256([]byte(strconv.Itoa(i))), Expires: time.Now().Add(time.Minute), Status: "succeeded"}
			}
			b.ReportAllocs()
			for b.Loop() {
				for _, status := range []string{"uncertain", "succeeded"} {
					records[0].Status = status
					if err := disk.saveDeliveries(records); err != nil {
						b.Fatal(err)
					}
				}
			}
		})
	}
}
