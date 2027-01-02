//go:build !lite && !liteweb

package editor

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	adapterLimit         = 32
	adapterAliasLimit    = 48
	adapterSnapshotLimit = 2048
	adapterStaleMS       = 45000
)

// This allowlist is deployment-local, like the monitoring account file. Web
// clients cannot choose a path, enumerate the directory or add an alias.
type adapterMonitor struct {
	directory string
	aliases   []string
	mu        sync.Mutex
	next      time.Time
}

func configuredAdapterMonitor() *adapterMonitor {
	names := os.Getenv("STREAMBRIDGE_TELEMETRY_ALIASES")
	if names == "" {
		return nil
	}
	m := new(adapterMonitor)
	if len(names) > adapterLimit*(adapterAliasLimit+1)-1 {
		return m
	}
	aliases := strings.SplitN(names, ",", adapterLimit+1)
	if len(aliases) > adapterLimit {
		return m
	}
	for i, alias := range aliases {
		if !validAdapterAlias(alias) || slices.Contains(aliases[:i], alias) {
			return m
		}
	}
	m.aliases = aliases
	dir := os.Getenv("STREAMBRIDGE_TELEMETRY_STATUS")
	if len(dir) <= 4096 && filepath.IsAbs(dir) && !strings.HasPrefix(dir, "//") &&
		!strings.Contains(filepath.ToSlash(dir)+"/", "/../") {
		m.directory = filepath.Clean(dir)
	}
	return m
}

func validAdapterAlias(alias string) bool {
	if len(alias) == 0 || len(alias) > adapterAliasLimit || alias[0] < 'a' || alias[0] > 'z' {
		return false
	}
	for _, c := range alias {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

// The editor authenticates and checks Host before dispatch. A caller must not
// be able to turn a read into more work by passing query parameters or a body.
func (m *adapterMonitor) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		fail(w, http.StatusMethodNotAllowed, "仅支持读取适配器状态")
		return
	}
	if !workflowReadOriginAllowed(r) || len(r.Header.Values("Origin")) > 1 || len(r.Header.Values("Sec-Fetch-Site")) > 1 {
		fail(w, http.StatusForbidden, "仅允许工作台同源访问")
		return
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery || r.ContentLength != 0 {
		fail(w, http.StatusBadRequest, "读取适配器状态无需参数")
		return
	}
	now := time.Now()
	rows, state := m.sample(r, now)
	if r.Context().Err() != nil {
		return
	}
	switch state {
	case "limited":
		adapterReadLimit(w)
	case "invalid_aliases":
		fail(w, http.StatusServiceUnavailable, "请检查服务环境中的适配器别名列表。")
	case "ready":
		respond(w, http.StatusOK, map[string]any{"adapters": rows, "sampled_at_ms": now.UnixMilli()})
	default:
		fail(w, http.StatusServiceUnavailable, "请检查本机适配器状态目录及服务账号权限。")
	}
}

// Both views share the same per-instance concurrency and physical read limit.
// Each successful caller owns the returned maps, including the alias field.
func (m *adapterMonitor) sample(r *http.Request, now time.Time) ([]map[string]any, string) {
	if m == nil {
		return nil, "disabled"
	}
	if len(m.aliases) == 0 {
		return nil, "invalid_aliases"
	}
	if !m.mu.TryLock() {
		return nil, "limited"
	}
	defer m.mu.Unlock()
	if now.Before(m.next) {
		return nil, "limited"
	}
	m.next = now.Add(time.Second)
	rows := m.read(r, now.UnixMilli())
	if rows == nil {
		return nil, "unavailable"
	}
	return rows, "ready"
}

func adapterReadLimit(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "1")
	fail(w, http.StatusTooManyRequests, "适配器状态读取过于频繁，请稍后重试。")
}

func privateAdapterDirectory(info os.FileInfo) bool {
	return info.IsDir() && privateWorkflowSetEntry(info) && checkPrivateFile(info) == nil && adapterOwnedByService(info)
}

func (m *adapterMonitor) read(r *http.Request, nowMS int64) []map[string]any {
	dir := m.directory
	volume := filepath.VolumeName(dir)
	if dir == "" || !adapterLocalVolume(volume) || filepath.Dir(dir) == dir {
		return nil
	}
	// Reject links and Windows reparse points before following any component.
	path := volume + string(filepath.Separator)
	for part := range strings.SplitSeq(dir[len(path):], string(filepath.Separator)) {
		path = filepath.Join(path, part)
		info, err := os.Lstat(path)
		if err != nil || !info.IsDir() || !privateWorkflowSetEntry(info) {
			return nil
		}
	}
	before, err := os.Lstat(dir)
	if err != nil || !privateAdapterDirectory(before) || CheckOutsideAssets(filepath.Join(dir, ".streambridge-adapter")) != nil {
		return nil
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil
	}
	defer root.Close()
	pinned, err := root.Stat(".")
	if err != nil || !privateAdapterDirectory(pinned) || !os.SameFile(pinned, before) {
		return nil
	}
	rows := make([]map[string]any, 0, len(m.aliases))
	var buffer [adapterSnapshotLimit + 1]byte
	for _, alias := range m.aliases {
		if r.Context().Err() != nil {
			return nil
		}
		snapshot := readAdapterSnapshot(root, ".streambridge-adapter-"+alias+".json", buffer[:])
		health := adapterHealth(snapshot, nowMS)
		if snapshot == nil || health == "stale" {
			snapshot = make(map[string]any, 2)
		}
		snapshot["alias"], snapshot["health"] = alias, health
		rows = append(rows, snapshot)
	}
	current, err := os.Lstat(dir)
	if err != nil || !privateAdapterDirectory(current) || !os.SameFile(pinned, current) {
		return nil
	}
	return rows
}

func readAdapterSnapshot(root *os.Root, name string, buffer []byte) map[string]any {
	// The producer uses atomic replacement. On a concurrent change, validate
	// the new entry once from scratch, never the bytes from the old file.
	for range 2 {
		file, entry, err := openPrivateWorkflowHistoryFile(root, name, adapterSnapshotLimit)
		if err != nil {
			continue
		}
		if !adapterOwnedByService(entry) {
			_ = file.Close()
			return nil
		}
		n, readErr := io.ReadFull(file, buffer)
		closeErr := file.Close()
		current, statErr := root.Lstat(name)
		if statErr != nil || !sameWorkflowSetFile(entry, current) {
			continue
		}
		if readErr != io.ErrUnexpectedEOF || closeErr != nil || int64(n) != entry.Size() ||
			!adapterOwnedByService(current) || !privateVariableEntry(current, adapterSnapshotLimit) {
			return nil
		}
		return decodeAdapterSnapshot(buffer[:n])
	}
	return nil
}

// Keep the projection and health thresholds in sync with tools/telemetry/adapter_status.py.
// The filenames, messages, payloads, endpoints and arbitrary error text never cross the API.
func adapterHealth(v map[string]any, nowMS int64) string {
	if v == nil {
		return "unavailable"
	}
	state := v["state"].(string)
	age := nowMS - v["updated_ms"].(int64)
	switch {
	case state == "stopped" || state == "failed":
		return state
	case age < -5000 || age > adapterStaleMS:
		return "stale"
	case state == "backoff" || v["last_result"] == "failed" || v["last_result"] == "rejected":
		return "degraded"
	case state == "starting" || state == "connecting":
		return "starting"
	default:
		return "running"
	}
}

func adapterEnum(key, value string) bool {
	switch key {
	case "adapter":
		return slices.Contains([]string{"relay", "notify", "collect", "detect"}, value)
	case "protocol":
		return slices.Contains([]string{"amqp", "amqps", "ws", "wss", "modbus", "rtu", "serial", "can", "opc.tcp", "http", "https"}, value)
	case "direction":
		return slices.Contains([]string{"input", "output", "asset", "gateway", "inference"}, value)
	case "state":
		return slices.Contains([]string{"starting", "connecting", "ready", "busy", "idle", "backoff", "stopped", "failed"}, value)
	case "stage", "last_error_stage":
		return slices.Contains([]string{"", "connect", "receive", "sample", "model", "gateway", "asset", "publish", "ack", "validate"}, value)
	case "last_result":
		return slices.Contains([]string{"", "idle", "accepted", "pending", "duplicate", "applied", "confirmed", "rejected", "failed", "canceled"}, value)
	case "last_error":
		return slices.Contains([]string{"", "connect", "receive", "sample", "model", "gateway", "asset", "publish", "ack", "runtime",
			"failed", "processing", "superseded", "canceled", "conflict", "uncertain", "receipt_unconfirmed", "paused",
			"cooldown", "revision", "unauthorized", "forbidden", "rate_limited", "gateway_unavailable",
			"gateway_refused", "invalid_message", "sample_timestamp", "retry_exhausted", "expired", "timeout",
			"nack", "unroutable", "peer_rejected"}, value)
	}
	return false
}

func adapterCounter(key string) bool {
	switch key {
	case "connections", "reconnects", "disconnects", "retries", "received", "ack_sent", "reject_sent", "unconfirmed",
		"negative_acks", "overloaded", "idle_closes", "write_errors":
		return true
	}
	return key != "" && adapterEnum("last_result", key)
}

func adapterNumber(token json.Token) (int64, bool) {
	n, ok := token.(json.Number)
	if !ok {
		return 0, false
	}
	value, err := n.Int64()
	return value, err == nil && value >= 0
}

// Decimal strings preserve all 63 counter bits in older browser engines.
func adapterCounts(d *json.Decoder) map[string]string {
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return nil
	}
	counts := make(map[string]string)
	for d.More() {
		tok, err := d.Token()
		key, ok := tok.(string)
		if _, exists := counts[key]; err != nil || !ok || exists || !adapterCounter(key) {
			return nil
		}
		tok, err = d.Token()
		n, ok := adapterNumber(tok)
		if err != nil || !ok {
			return nil
		}
		counts[key] = strconv.FormatInt(n, 10)
	}
	if tok, err := d.Token(); err != nil || tok != json.Delim('}') {
		return nil
	}
	return counts
}

// Token-by-token checks reject duplicate keys (including escaped spellings),
// nulls, case-folded names, fractional numbers and nested values.
func decodeAdapterSnapshot(data []byte) map[string]any {
	if len(data) > adapterSnapshotLimit {
		return nil
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return nil
	}
	const requiredFields = 18
	fields := make(map[string]any, requiredFields+2)
	for d.More() {
		token, err := d.Token()
		key, ok := token.(string)
		if err != nil || !ok || fields[key] != nil {
			return nil
		}
		if key == "counts" {
			counts := adapterCounts(d)
			if counts == nil {
				return nil
			}
			fields[key] = counts
			continue
		}
		token, err = d.Token()
		if err != nil {
			return nil
		}
		switch key {
		case "schema", "started_ms", "updated_ms", "last_success_ms", "last_error_ms", "last_duration_ms", "retry_at_ms", "inflight", "peak":
			value, valid := adapterNumber(token)
			if !valid {
				return nil
			}
			fields[key] = value
		default:
			value, ok := token.(string)
			if !ok || !adapterEnum(key, value) {
				return nil
			}
			fields[key] = value
		}
	}
	if tok, err := d.Token(); err != nil || tok != json.Delim('}') || len(fields) != requiredFields || d.Decode(new(any)) != io.EOF {
		return nil
	}
	if fields["schema"] != int64(1) || fields["peak"].(int64) > 1 || fields["inflight"].(int64) > fields["peak"].(int64) {
		return nil
	}
	return fields
}
