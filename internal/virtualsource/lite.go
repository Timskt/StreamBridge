//go:build lite || liteweb

package virtualsource

import (
	"context"
	"errors"
	"time"

	"streambridge/internal/assets"
	"streambridge/internal/config"
	"streambridge/internal/media"
	"streambridge/internal/status"
)

type Source struct{}

func New(config.Source, uint64, *media.Fanout, *media.HistoryRing) *Source { return &Source{} }
func (*Source) Run(context.Context) error {
	return errors.New("virtual_source requires the Standard edition")
}
func (*Source) Snapshot() status.Source                                          { return status.Source{State: "unavailable"} }
func (*Source) ProgramStatus(ProgramOperator) (string, *status.VirtualProgram)   { return "", nil }
func (*Source) VideoSize() (int, int)                                            { return 0, 0 }
func (*Source) VideoContinuity() time.Time                                       { return time.Time{} }
func (*Source) PID() int                                                         { return 0 }
func (*Source) Starts() uint64                                                   { return 0 }
func (*Source) SetInputs(map[string]*media.Fanout)                               {}
func (*Source) SetProgramFilters([]config.VirtualItem, map[string]config.Filter) {}
func (*Source) ProgramPreviewContext(context.Context, int) (context.Context, bool) {
	return nil, false
}
func (*Source) NewViewer(context.Context) (*media.Fanout, func(), error) {
	return nil, nil, ErrViewerClock
}
func (*Source) TrialInput(context.Context, [32]byte, bool) (*media.Fanout, context.Context, func(), error) {
	return nil, nil, nil, ErrProgramUnavailable
}
func ValidateCopy(config.VirtualSource, assets.Metadata) error {
	return ErrProgramUnavailable
}
func (*Source) Command(ProgramCommand) (ProgramResult, error) {
	return ProgramResult{}, ErrProgramUnavailable
}
func ValidateClipLength(config.VirtualItem, assets.Metadata, int) error {
	return ErrProgramUnavailable
}
