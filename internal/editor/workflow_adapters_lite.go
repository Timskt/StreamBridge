//go:build lite || liteweb

package editor

import "net/http"

type adapterMonitor struct{}

func configuredAdapterMonitor() *adapterMonitor { return nil }

func (*adapterMonitor) serve(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) }

func (*Server) serveWorkflowConnections(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) }
