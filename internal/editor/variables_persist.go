package editor

import (
	"errors"
	"log/slog"
	"strings"

	"streambridge/internal/app"
	"streambridge/internal/automation"
	"streambridge/internal/config"
)

var errVariablePersistence = errors.New("variable persistence unavailable")

func (s *Server) variablePersistenceState() string {
	switch {
	case s.variablePersistErr != nil:
		return "unavailable"
	case s.variablePersist:
		return "active"
	default:
		return "memory"
	}
}

// syncVariableOverlays refreshes every active binding at startup and after a
// successful editor reload. Serialize the read/write pair with live updates.
func (s *Server) syncVariableOverlays() {
	if s.gateway == nil {
		return
	}
	s.variableMutationMu.Lock()
	defer s.variableMutationMu.Unlock()
	s.variableMu.Lock()
	clear(s.variableWatch)
	s.wakeVariableWatcherLocked()
	s.variableMu.Unlock()
	var store *automation.Variables
	var storeErr error
	get := func(namespace, key string) *automation.Variable {
		if store == nil && storeErr == nil {
			store, storeErr = s.variableStoreForEditor()
			if storeErr != nil {
				slog.Warn("variable snapshot unavailable")
			}
		}
		if storeErr == nil {
			value, ok, err := store.Get(variablePrincipal, namespace, key)
			if err == nil && ok {
				return &value
			}
		}
		return nil
	}
	keys := s.gateway.AppearanceVariableKeys()
	if len(keys) > 0 {
		values := make(map[string]app.AppearanceValue, len(keys))
		for _, binding := range keys {
			namespace, key, _ := strings.Cut(binding, ":")
			if live := get(namespace, key); live != nil {
				values[binding] = app.AppearanceValue{JSON: live.JSON, ExpiresAt: live.ExpiresAt}
			}
		}
		s.gateway.SetAppearanceVariables(values)
	}
	for _, namespace := range config.VariableNamespaces() {
		for _, key := range s.gateway.VariableOverlayKeys(namespace) {
			if result := s.updateVariableOverlay(namespace, key, get(namespace, key)); result["error"] != nil {
				slog.Warn("variable overlay synchronization failed")
			}
		}
	}
}
