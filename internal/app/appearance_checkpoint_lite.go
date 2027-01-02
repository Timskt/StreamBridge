//go:build lite || liteweb

package app

import (
	"time"

	"streambridge/internal/config"
	"streambridge/internal/status"
)

type appearanceCheckpointStore struct{}
type programCheckpointBinding struct{}

func (*programCheckpointBinding) describe(*status.VirtualProgram)                    {}
func (*Gateway) bindProgramCheckpoints(*config.Config, map[string]*input, time.Time) {}
func (*Gateway) captureProgramCheckpoints()                                          {}

func (*appearanceCheckpointStore) init(*config.Config, string) {}
func (*appearanceCheckpointStore) close()                      {}
func (*appearanceCheckpointStore) finishRestore()              {}
func (*appearanceCheckpointStore) enabled() bool               { return false }
func (*Gateway) captureAppearanceCheckpoints(time.Time, bool)  {}
func (*Gateway) stageAppearanceCheckpoints()                   {}
