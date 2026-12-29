package editor

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"

	"streambridge/internal/app"
)

type detectionCommand struct {
	Source      string          `json:"source"`
	FilterID    string          `json:"filter_id"`
	TTLSeconds  *int            `json:"ttl_seconds"`
	Snapshot    bool            `json:"snapshot,omitempty"`
	SampleToken json.RawMessage `json:"sample_token,omitempty"`
	Boxes       []struct {
		X       *int    `json:"x"`
		Y       *int    `json:"y"`
		Width   *int    `json:"width"`
		Height  *int    `json:"height"`
		TrackID *string `json:"track_id,omitempty"`
	} `json:"boxes"`
}

func (s *Server) detections(w http.ResponseWriter, r *http.Request) {
	kind, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if r.Method != http.MethodPost || !sameOrigin(r) || err != nil || kind != "application/json" {
		fail(w, 403, "仅允许同源 JSON 提交")
		return
	}
	if app.Lite || s.gateway == nil {
		fail(w, 409, "请随标准版网关启动工作台")
		return
	}
	ttl := 10
	command := detectionCommand{TTLSeconds: &ttl}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&command) != nil || decoder.Decode(new(any)) != io.EOF || command.TTLSeconds == nil || command.Boxes == nil {
		fail(w, 400, "请检查检测框字段、整数类型和请求大小")
		return
	}
	if command.Snapshot && len(command.Boxes) == 0 {
		fail(w, 422, "标注截图至少需要一个检测框")
		return
	}
	var token string
	if command.SampleToken != nil && (command.Snapshot || json.Unmarshal(command.SampleToken, &token) != nil || token == "") {
		fail(w, 422, "预览检测需要有效采样令牌，并且不能同时生成烧录截图")
		return
	}
	if len(command.Boxes) > app.MaxDetectionBoxes {
		fail(w, 422, "每次最多提交 8 个检测框")
		return
	}
	boxes := make([]app.DetectionBox, len(command.Boxes))
	for i, b := range command.Boxes {
		if b.X == nil || b.Y == nil || b.Width == nil || b.Height == nil {
			fail(w, 400, "检测框需要整数 x、y、width、height")
			return
		}
		if b.TrackID != nil && (command.SampleToken == nil || *b.TrackID == "") {
			fail(w, 422, "跟踪 ID 需要预览检测采样令牌")
			return
		}
		boxes[i] = app.DetectionBox{X: *b.X, Y: *b.Y, Width: *b.Width, Height: *b.Height}
	}
	if command.SampleToken != nil {
		preview := make([]app.DetectionPreviewBox, len(boxes))
		for i, box := range boxes {
			preview[i].DetectionBox = box
			if id := command.Boxes[i].TrackID; id != nil {
				preview[i].TrackID = *id
			}
		}
		err := s.gateway.UpdatePreviewDetections(command.Source, command.FilterID, token, *command.TTLSeconds, preview)
		if err != nil {
			detectionError(w, err)
		} else {
			respond(w, 200, map[string]bool{"ok": true})
		}
		return
	}
	if command.Snapshot {
		s.jpeg(w, r, &command, boxes)
		return
	}
	err = s.gateway.UpdateDetections(command.Source, command.FilterID, *command.TTLSeconds, boxes)
	if err != nil {
		detectionError(w, err)
	} else {
		respond(w, 200, map[string]bool{"ok": true})
	}
}

func (s *Server) detectionStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		fail(w, 405, "请使用 GET")
		return
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(query["source"]) != 1 || !validStreamGrant(query.Get("source")) {
		fail(w, 400, "请指定一个预览来源")
		return
	}
	if s.gateway == nil {
		fail(w, 409, "请随网关启动工作台")
		return
	}
	respond(w, 200, s.gateway.PreviewDetections(query.Get("source")))
}

func detectionError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, app.ErrInvalidDetections):
		fail(w, 422, "请检查摄像机、模板 ID、有效期、检测框范围和图层总数")
	case errors.Is(err, app.ErrDetectionRate):
		w.Header().Set("Retry-After", "1")
		fail(w, 429, "同一路滤镜每秒最多修改一次检测框")
	case errors.Is(err, app.ErrDetectionSample):
		fail(w, 409, "检测采样过期、画面已切换，或当前画面不支持检测")
	default:
		fail(w, 409, "请确认摄像机已有该滤镜输出且画面尺寸可用")
	}
}
