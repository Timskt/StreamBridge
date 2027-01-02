package editor

import (
	"context"
	"errors"
	"strings"

	"streambridge/internal/app"
)

const workflowGBPlaybackAction = "gb_playback"

type workflowGBPlaybackCommand struct {
	Source   string `json:"source"`
	ID       string `json:"id"`
	DeviceID string `json:"device_id"`
	Action   string `json:"action"`
}

func decodeWorkflowGBPlayback(data []byte) (workflowGBPlaybackCommand, bool) {
	var command workflowGBPlaybackCommand
	valid := uniqueWorkflowFields(data, map[string]bool{"source": true, "id": true, "device_id": true, "action": true}) &&
		decodeWorkflowPayload(data, &command) == nil && command.valid()
	return command, valid
}

func (command workflowGBPlaybackCommand) valid() bool {
	return validRecordingGrant(command.Source) && validGBWorkflowIdentity(command.ID) && validGBWorkflowIdentity(command.DeviceID) &&
		(command.Action == "pause" || command.Action == "resume" || command.Action == "reset")
}

func validGBWorkflowIdentity(id string) bool {
	if len(id) == 0 || len(id) > 128 {
		return false
	}
	for i := range len(id) {
		c := id[i]
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

func (command workflowGBPlaybackCommand) grant() string {
	return command.Source + "/" + command.ID + "/" + command.DeviceID + "/" + command.Action
}

func validGBPlaybackGrant(grant string) bool {
	parts := strings.SplitN(grant, "/", 4)
	return len(parts) == 4 && (workflowGBPlaybackCommand{Source: parts[0], ID: parts[1], DeviceID: parts[2], Action: parts[3]}).valid()
}

func (s *Server) setWorkflowGBPlayback(ctx context.Context, command workflowGBPlaybackCommand) error {
	if err := ctx.Err(); err != nil {
		return errors.New("工作流已取消或超时")
	}
	target, err := s.gateway.GBPlaybackSelection(command.Source, command.ID, command.DeviceID)
	if err == nil {
		if ctx.Err() != nil {
			return errors.New("工作流已取消或超时")
		}
		_, err = s.gateway.SetGBPlayback(app.GBPlaybackCommand{Source: command.Source, Action: command.Action, Targets: []app.GBPlaybackTarget{target}})
	}
	switch err {
	case nil:
		return nil
	case app.ErrGBPlaybackUnavailable:
		return errors.New("请随网关启动工作台并等待 GB 服务就绪")
	case app.ErrGBPlaybackTarget:
		return errors.New("运行中的 GB 目标不存在或有重名，请核对来源、目标 ID 和设备 ID")
	case app.ErrGBPlaybackRevision:
		return errors.New("执行时点播策略已被修改，请核对当前状态再触发")
	default:
		return errors.New("GB 点播操作失败")
	}
}
