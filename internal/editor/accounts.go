package editor

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"streambridge/internal/app"
	"streambridge/internal/config"
	"streambridge/internal/status"
)

// Account configuration is private startup data, deliberately separate from
// editable YAML, exports and snapshots. All grants are exact names.
type monitorAccount struct {
	ID            string   `json:"id"`
	Role          string   `json:"role"`
	Code          string   `json:"code"`
	Streams       []string `json:"streams,omitempty"`
	HistoryRead   []string `json:"history_read,omitempty"`
	RecordingRead []string `json:"recording_read,omitempty"`
	Read          []string `json:"read,omitempty"`
	Write         []string `json:"write,omitempty"`
	Workflows     []string `json:"workflows,omitempty"`
	Recordings    []string `json:"recordings,omitempty"`
	Scenes        []string `json:"scenes,omitempty"`
	Appearances   []string `json:"appearances,omitempty"`
	Webhooks      []string `json:"webhooks,omitempty"`
	Snapshots     []string `json:"snapshots,omitempty"`
	MQTTPublish   []string `json:"mqtt_publish,omitempty"`
	GBPlayback    []string `json:"gb_playback,omitempty"`
}

// Duplicate or case-folded fields could silently replace a role or grant list.
func (a *monitorAccount) UnmarshalJSON(data []byte) error {
	invalid := errors.New("invalid monitoring account fields")
	d := json.NewDecoder(bytes.NewReader(data))
	if token, err := d.Token(); err != nil || token != json.Delim('{') {
		return invalid
	}
	fields := map[string]any{"id": &a.ID, "code": &a.Code, "role": &a.Role, "streams": &a.Streams,
		"history_read": &a.HistoryRead, "recording_read": &a.RecordingRead,
		"read": &a.Read, "write": &a.Write, "workflows": &a.Workflows, "recordings": &a.Recordings,
		"scenes": &a.Scenes, "appearances": &a.Appearances, "webhooks": &a.Webhooks, "snapshots": &a.Snapshots,
		"mqtt_publish": &a.MQTTPublish, "gb_playback": &a.GBPlayback}
	for d.More() {
		key, err := d.Token()
		name, ok := key.(string)
		if err != nil || !ok || fields[name] == nil || d.Decode(fields[name]) != nil {
			return invalid
		}
		delete(fields, name)
	}
	if fields["role"] != nil || fields["code"] != nil || fields["id"] != nil {
		return invalid
	}
	return nil
}

func validVariableGrant(grant string) bool {
	ns, key, ok := strings.Cut(grant, ":")
	return ok && config.ValidVariableNamespace(ns) && key != "" && key != "*" && len(key) <= 128 && strings.IndexFunc(key, unicode.IsControl) < 0
}

func (a *monitorAccount) namespacesAllowed(scopes config.VariableScopes) bool {
	for _, grants := range [][]string{a.Read, a.Write} {
		for _, grant := range grants {
			ns, _, _ := strings.Cut(grant, ":")
			if !scopes.Includes(ns) {
				return false
			}
		}
	}
	return true
}

func validGrants(values []string, valid func(string) bool) bool {
	if len(values) > 128 {
		return false
	}
	for i, id := range values {
		if !valid(id) || slices.Contains(values[:i], id) {
			return false
		}
	}
	return true
}

func (a *monitorAccount) validPermissions() bool {
	actions := len(a.Read) + len(a.Write) + len(a.Workflows) + len(a.Recordings) + len(a.Scenes) + len(a.Appearances) + len(a.Webhooks) + len(a.Snapshots) + len(a.MQTTPublish) + len(a.GBPlayback)
	mediaReads := len(a.HistoryRead) + len(a.RecordingRead)
	switch a.Role {
	case "observer":
		return actions == 0 && mediaReads == 0 && len(a.Streams) > 0 && validGrants(a.Streams, validStreamGrant)
	case "viewer":
		return actions == 0 && len(a.Streams)+mediaReads > 0 && len(a.Streams)+mediaReads <= 128 &&
			validGrants(a.Streams, validStreamGrant) && validGrants(a.HistoryRead, config.ValidAccountID) &&
			(len(a.RecordingRead) == 0 || !app.Lite && validGrants(a.RecordingRead, validRecordingGrant))
	case "integration":
		return !app.Lite && len(a.Streams) == 0 && mediaReads == 0 && actions > 0 && actions <= 128 &&
			validGrants(a.Read, validVariableGrant) &&
			validGrants(a.Write, validVariableGrant) &&
			validGrants(a.Workflows, config.ValidWorkflowID) &&
			(len(a.Scenes) == 0 || len(a.Workflows) != 0 && validGrants(a.Scenes, validSceneGrant)) &&
			(len(a.Appearances) == 0 || len(a.Workflows) != 0 && validGrants(a.Appearances, validAppearanceGrant)) &&
			(len(a.Webhooks) == 0 || len(a.Workflows) != 0 && validGrants(a.Webhooks, config.ValidWebhookID)) &&
			(len(a.Snapshots) == 0 || len(a.Workflows) != 0 && validGrants(a.Snapshots, validStreamGrant)) &&
			(len(a.MQTTPublish) == 0 || len(a.Workflows) != 0 && validGrants(a.MQTTPublish, validMQTTPublishGrant)) &&
			(len(a.GBPlayback) == 0 || len(a.Workflows) != 0 && validGrants(a.GBPlayback, validGBPlaybackGrant)) &&
			validGrants(a.Recordings, validRecordingGrant)
	}
	return false
}

func validMQTTPublishGrant(grant string) bool {
	client, destination, ok := strings.Cut(grant, "/")
	return ok && config.ValidAccountID(client) && config.ValidWorkflowID(destination)
}

// A scene grant binds one fixed workflow destination and its activation mode.
func validSceneGrant(grant string) bool {
	parts := strings.SplitN(grant, "/", 4)
	if len(parts) != 4 || !slices.Contains([]string{"set", "insert", "overlay", "fault"}, parts[3]) {
		return false
	}
	for _, id := range parts[:3] {
		if !config.ValidAccountID(id) {
			return false
		}
	}
	return true
}

func validStreamGrant(id string) bool {
	base, suffix, hasSuffix := strings.Cut(id, "/")
	if !hasSuffix {
		base, suffix, hasSuffix = strings.Cut(id, "#")
	}
	return config.ValidAccountID(base) && (!hasSuffix || config.ValidAccountID(suffix))
}

func validRecordingGrant(id string) bool {
	return validStreamGrant(id) && !strings.Contains(id, "/")
}

// ConfigureAccounts must be called before serving HTTP requests.
func (s *Server) ConfigureAccounts(data string) error {
	invalid := errors.New("invalid monitoring accounts: check unique IDs, roles, login codes and stream grants")
	if len(data) > 65536 {
		return invalid
	}
	var accounts []monitorAccount
	decoder := json.NewDecoder(strings.NewReader(data))

	if decoder.Decode(&accounts) != nil || decoder.Decode(new(any)) != io.EOF || len(accounts) == 0 || len(accounts) > 64 {
		return invalid
	}
	ids := map[string]bool{}
	codes := map[string]bool{s.code: true, s.readOnlyCode: true}
	for _, account := range accounts {
		if !config.ValidAccountID(account.ID) || ids[account.ID] || !validLoginCode(account.Code) || codes[account.Code] ||
			!account.validPermissions() || !account.namespacesAllowed(s.variableScopes) {
			return invalid
		}
		ids[account.ID], codes[account.Code] = true, true
	}
	s.accounts = accounts
	return nil
}

func (s *Server) monitorAccount(authorization []byte) *monitorAccount {
	var found *monitorAccount
	for i := range s.accounts {
		if subtle.ConstantTimeCompare(authorization, []byte("Bearer "+s.accounts[i].Code)) == 1 {
			found = &s.accounts[i]
		}
	}
	return found
}

type monitorStream struct {
	ID     string   `json:"id"`
	State  string   `json:"state"`
	FPS    *float64 `json:"fps,omitempty"`
	Kbps   *float64 `json:"kbps,omitempty"`
	Width  int      `json:"width,omitempty"`
	Height int      `json:"height,omitempty"`
}

type monitorMediaGrants struct {
	History    []string `json:"history,omitempty"`
	Recordings []string `json:"recordings,omitempty"`
}

// Only project explicitly authorized measurements. In particular, never
// serialize a complete Source: it includes siblings, targets and history.
func (s *Server) monitorStreams(account *monitorAccount, live status.Snapshot) []monitorStream {
	streams := make([]monitorStream, 0, len(account.Streams))
	sources := make(map[string]*status.Source, len(live.Sources))
	for i := range live.Sources {
		source := &live.Sources[i]
		sources[source.ID] = source
	}
	var filters map[string]*config.Filter
	if slices.ContainsFunc(account.Streams, func(id string) bool { return strings.Contains(id, "/") }) {
		cfg, _ := s.gateway.ConfigSnapshot()
		filters = make(map[string]*config.Filter, len(cfg.Filters))
		for i := range cfg.Filters {
			filters[cfg.Filters[i].ID] = &cfg.Filters[i]
		}
	}
	for _, id := range account.Streams {
		base, filter, filtered := strings.Cut(id, "/")
		base, channel, virtual := strings.Cut(base, "#")
		item := monitorStream{ID: id, State: "unavailable"}
		if source := sources[base]; source != nil {
			if virtual {
				for _, v := range source.VirtualChannels {
					if v.ID != channel {
						continue
					}
					if v.Disabled {
						item.State = "disabled"
						break
					}
					item.State = "idle"
					if v.Active {
						item.State = "streaming"
					}
					item.Width, item.Height = v.OutputWidth, v.OutputHeight
					if item.Width == 0 {
						item.Width = v.Width
					}
					if item.Height == 0 {
						item.Height = v.Height
					}
					break
				}
			} else if filtered {
				if spec := filters[filter]; spec != nil {
					item.State = "idle"
					item.Width, item.Height = spec.Width, spec.Height
				}
			} else {
				item.State = source.State
				if source.RateSampled {
					item.FPS, item.Kbps = &source.FPS, &source.Kbps
				}
				item.Width, item.Height = source.Width, source.Height
			}
			if (virtual || filtered) && item.State != "unavailable" && item.State != "disabled" {
				if state, fps, sampled := s.gateway.BranchActivity(base, filter, channel); state != "" {
					item.State = state
					if sampled {
						item.FPS = &fps
					}
				}
			}
		}
		streams = append(streams, item)
	}
	return streams
}

func (s *Server) serveAccount(w http.ResponseWriter, r *http.Request, account *monitorAccount) {
	w.Header().Set("X-StreamBridge-Role", account.Role)
	if account.Role == "integration" {
		switch r.URL.Path {
		case "/api/workflow/input":
			s.workflowInputAPI(w, r, account)
		case "/api/variables":
			s.variableAPI(w, r, account)
		case "/api/recording/trigger":
			s.triggerRecordingAPI(w, r, account)
		default:
			fail(w, http.StatusForbidden, "此账号没有访问权限")
		}
		return
	}
	if account.Role == "viewer" && r.URL.Path == "/api/preview/rate" {
		s.previewSlots.reduceRate(w, r)
		return
	}
	if account.Role == "viewer" && (r.Method == http.MethodGet || r.Method == http.MethodHead && r.URL.Path == recordingContentPath) {
		switch r.URL.Path {
		case "/api/source-history", "/api/source-history/replay":
			s.readSourceHistory(w, r, account)
			return
		case sourceHistorySnapshotPath:
			s.readHistorySnapshot(w, r, account)
			return
		case recordingFilesPath, recordingContentPath:
			s.readRecording(w, r, account)
			return
		}
	}
	if r.Method == http.MethodGet {
		switch r.URL.Path {
		case "/api/config":
			respond(w, 200, map[string]any{"config": map[string]any{}, "account": account.ID})
			return
		case "/api/status":
			var live status.Snapshot
			if s.snapshot != nil {
				live = s.snapshot()
			}
			result := map[string]any{"running": live.Running, "streams": s.monitorStreams(account, live)}
			if len(account.HistoryRead)+len(account.RecordingRead) != 0 {
				result["media"] = monitorMediaGrants{History: account.HistoryRead, Recordings: account.RecordingRead}
			}
			respond(w, 200, result)
			return
		case "/api/preview", "/api/snapshot", "/api/detections/status":
			q, err := url.ParseQuery(r.URL.RawQuery)
			if account.Role == "viewer" && err == nil && len(q["source"]) == 1 && slices.Contains(account.Streams, q.Get("source")) {
				if r.URL.Path == "/api/detections/status" {
					s.detectionStatus(w, r)
				} else {
					s.runtime(w, r)
				}
				return
			}
		}
	}
	fail(w, http.StatusForbidden, "此账号没有访问权限")
}

// CheckAccountPath keeps login data outside mutable editor storage.
func CheckAccountPath(path, configPath string) error {
	invalid := errors.New("monitoring accounts require a private file outside editor storage")
	info, err := os.Stat(path)
	if err != nil {
		return invalid
	}
	paths := config.VariableSnapshotPaths(configPath)
	reserved := append(paths[:], configPath+historyFileSuffix, configPath+historyKeySuffix, configPath+workflowGraphSuffix)
	for _, path := range reserved {
		if file, err := os.Stat(path); err == nil && os.SameFile(info, file) {
			return invalid
		}
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return invalid
	}
	return CheckOutsideAssets(resolved)
}

// CheckOutsideAssets also handles a prospective temporary login file.
func CheckOutsideAssets(path string) error {
	invalid := errors.New("private files must be outside the asset directory")
	if root := os.Getenv("STREAMBRIDGE_ASSETS"); root != "" {
		dir, err := filepath.Abs(path)
		if err != nil {
			return invalid
		}
		dir, err = filepath.EvalSymlinks(filepath.Dir(dir))
		if err != nil {
			return invalid
		}
		assets, err := os.Stat(root)
		if err != nil && !os.IsNotExist(err) {
			return invalid
		}
		for assets != nil {
			parent, err := os.Stat(dir)
			if err != nil || os.SameFile(parent, assets) {
				return invalid
			}
			if filepath.Dir(dir) == dir {
				break
			}
			dir = filepath.Dir(dir)
		}
	}
	return nil
}
