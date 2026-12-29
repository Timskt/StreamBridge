package editor

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"

	"streambridge/internal/app"
	"streambridge/internal/config"
	"streambridge/internal/control"
)

type physicalPTZCommand struct {
	source string
	action string
	lease  string
	motion control.PTZMotion
	optics control.OpticalCommand
}

// Decode only exact, unique fields and reject fields unrelated to the chosen
// operation so an ambiguous request cannot move the camera.
func parsePhysicalPTZCommand(decoder *json.Decoder) (physicalPTZCommand, bool) {
	var command physicalPTZCommand
	fields := map[string]any{
		"source": &command.source, "action": &command.action, "lease": &command.lease,
		"pan": &command.motion.Pan, "tilt": &command.motion.Tilt, "zoom": &command.motion.Zoom,
		"preset": &command.optics.Preset, "value": &command.optics.Value,
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return command, false
	}
	for decoder.More() {
		key, err := decoder.Token()
		name, ok := key.(string)
		if err != nil || !ok || fields[name] == nil {
			return command, false
		}
		value, err := decoder.Token()
		if err != nil {
			return command, false
		}
		switch field := fields[name].(type) {
		case *string:
			*field, ok = value.(string)
		case *float64:
			*field, ok = value.(float64)
		}
		if !ok {
			return command, false
		}
		delete(fields, name)
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('}') || decoder.Decode(new(any)) != io.EOF ||
		!config.ValidAccountID(command.source) {
		return command, false
	}
	hasLease := fields["lease"] == nil
	if hasLease && (command.lease == "" || len(command.lease) > 128) {
		return command, false
	}
	axes := fields["pan"] == nil || fields["tilt"] == nil || fields["zoom"] == nil
	preset, value := fields["preset"] == nil, fields["value"] == nil
	if preset && (command.optics.Preset == "" || len(command.optics.Preset) > 128) {
		return command, false
	}
	command.optics.Action = command.action
	switch command.action {
	case "capabilities", "position", "acquire", "presets":
		return command, !axes && !hasLease && !preset && !value
	case "stop", "release":
		return command, !axes && hasLease && !preset && !value
	case "move":
		return command, axes && hasLease && !preset && !value
	case "goto_preset":
		return command, !axes && hasLease && preset && !value
	case "focus", "iris":
		return command, !axes && hasLease && !preset && value
	default:
		return command, false
	}
}

func (s *Server) physicalPTZ(w http.ResponseWriter, r *http.Request) {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if r.Method != http.MethodPost || !sameOrigin(r) || err != nil || mediaType != "application/json" {
		fail(w, http.StatusForbidden, "仅允许同源 JSON 云台命令")
		return
	}
	if app.Lite || s.gateway == nil {
		fail(w, http.StatusConflict, "物理云台需要正在运行的标准版网关")
		return
	}
	command, ok := parsePhysicalPTZCommand(json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048)))
	if !ok {
		fail(w, http.StatusBadRequest, "请检查云台命令字段、租约和请求大小")
		return
	}
	camera, ok := s.gateway.WebPTZ(command.source)
	if !ok {
		fail(w, http.StatusNotFound, "该来源未启用 Web 物理云台控制")
		return
	}
	var result any
	switch command.action {
	case "capabilities":
		result, err = camera.Capabilities(r.Context())
	case "position":
		result, err = camera.Position(r.Context())
	case "presets":
		var presets []control.PTZPreset
		presets, err = camera.Presets(r.Context())
		result = map[string][]control.PTZPreset{"presets": presets}
	case "acquire":
		result, err = camera.Acquire(r.Context())
	case "move":
		result, err = camera.Move(r.Context(), command.lease, command.motion)
	case "goto_preset", "focus", "iris":
		result, err = camera.Optical(r.Context(), command.lease, command.optics)
	case "stop", "release":
		err = camera.Stop(command.lease, command.action == "release")
		result = map[string]bool{"ok": true}
	}
	if err == nil {
		respond(w, http.StatusOK, result)
		return
	}
	switch {
	case errors.Is(err, control.ErrPTZUnavailable):
		fail(w, http.StatusConflict, "物理云台当前不可用")
	case errors.Is(err, control.ErrPTZBusy):
		fail(w, http.StatusConflict, "物理云台正在使用，请稍后重试")
	case errors.Is(err, control.ErrPTZLease):
		fail(w, http.StatusConflict, "云台控制权已失效，请重新获取")
	case errors.Is(err, control.ErrPTZRate):
		fail(w, http.StatusTooManyRequests, "云台命令发送过快")
	case errors.Is(err, control.ErrPTZMotion):
		fail(w, http.StatusUnprocessableEntity, "请检查设备支持的方向、参数范围或预置位")
	default:
		fail(w, http.StatusBadGateway, "摄像机未确认云台命令，请检查 ONVIF 连接和权限")
	}
}
