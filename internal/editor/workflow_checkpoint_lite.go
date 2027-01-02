//go:build lite || liteweb

package editor

import "time"

func (*Server) syncWorkflowCheckpoints(time.Time, bool) {}

func (*Server) saveWorkflowCheckpoints() bool { return false }

func (*Server) removeWorkflowCheckpoints() {}
