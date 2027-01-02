package editor

import (
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"streambridge/internal/automation"
)

const variableObservationWindow = 8 * time.Second

// All workbenches in the process share the budget for blocked HTTP readers.
var variableObservationSlots = make(chan struct{}, 8)

func defaultVariableNamespace(namespace string) string {
	if namespace == "" {
		return variableNamespace
	}
	return namespace
}

func validVariableQuery(query url.Values, fields ...string) bool {
	for name, values := range query {
		if len(values) != 1 || name != "view" && !slices.Contains(fields, name) {
			return false
		}
	}
	return true
}

func (s *Server) variableNamespaces(w http.ResponseWriter, store *automation.Variables) {
	scopes, limits := store.Scopes(variablePrincipal)
	allowed := s.availableScopes()
	scopes = slices.DeleteFunc(scopes, func(scope automation.VariableScope) bool { return !allowed.Includes(scope.Namespace) })
	respond(w, http.StatusOK, map[string]any{
		"namespaces": scopes, "persistent": s.variablePersist,
		"limits": map[string]int{
			"max_entries": limits.MaxEntries, "max_bytes": limits.MaxBytes,
			"max_entry_bytes": limits.MaxEntryBytes, "max_ttl_seconds": int(limits.MaxTTL / time.Second),
			"history_entries": limits.HistoryEntries, "history_bytes": limits.HistoryBytes,
			"history_ttl_seconds": int(limits.HistoryTTL / time.Second),
		},
	})
}

func (s *Server) observeVariables(w http.ResponseWriter, r *http.Request, store *automation.Variables, namespace string, query url.Values) {
	waitValue := query.Get("wait")
	epoch := query.Get("epoch")
	knownPolicy := query.Get("history_persistent")
	if !validVariableQuery(query, "namespace", "after", "epoch", "wait", "history_persistent") || len(epoch) > 64 ||
		query.Has("wait") && waitValue != "1" || waitValue == "1" && (epoch == "" || !query.Has("after")) ||
		query.Has("history_persistent") && (waitValue != "1" || knownPolicy != "true" && knownPolicy != "false") {
		fail(w, http.StatusBadRequest, "请检查变更观察游标和等待参数")
		return
	}
	var after uint64
	if query.Has("after") {
		parsed, err := strconv.ParseUint(query.Get("after"), 10, 64)
		if err != nil {
			fail(w, http.StatusBadRequest, "历史游标必须是无符号整数")
			return
		}
		after = parsed
	}
	page, err := store.ObserveHistory(variablePrincipal, namespace, after, epoch, waitValue == "1")
	if err != nil {
		variableError(w, err)
		return
	}
	// Policy-only edits don't advance the data cursor. An edit between two
	// polls should be visible immediately, even if no new value was written.
	if page.Wake != nil && (knownPolicy == "" || knownPolicy == strconv.FormatBool(page.Persistent)) {
		pruned, persistent := page.Pruned, page.Persistent
		select {
		case variableObservationSlots <- struct{}{}:
			defer func() { <-variableObservationSlots }()
		default:
			fail(w, http.StatusTooManyRequests, "正在观察的连接过多，请稍后重试")
			return
		}
		deadline := time.Now().Add(variableObservationWindow)
		timer := time.NewTimer(observationDelay(time.Until(deadline), page.Expiry))
		defer timer.Stop()
		revoked := s.variableRevoked[namespace]
		for page.Wake != nil {
			select {
			case <-revoked:
				variableError(w, automation.ErrVariablePermission)
				return
			case <-r.Context().Done():
				return
			case <-timer.C:
			case <-page.Wake:
			}
			remaining := time.Until(deadline)
			page, err = store.ObserveHistory(variablePrincipal, namespace, after, epoch, remaining > 0)
			if err != nil {
				variableError(w, err)
				return
			}
			if page.Pruned != pruned || page.Persistent != persistent {
				break
			}
			if page.Wake != nil {
				timer.Reset(observationDelay(remaining, page.Expiry))
			}
		}
	}
	if r.Context().Err() != nil {
		return
	}
	if !s.availableScopes().Includes(namespace) {
		variableError(w, automation.ErrVariablePermission)
		return
	}
	views := make([]variableChangeView, len(page.Changes))
	for i, change := range page.Changes {
		views[i] = variableHistoryOf(change)
		views[i].Sequence = strconv.FormatUint(change.Sequence, 10)
	}
	// Bound how long a client can hold a waiting slot after producing a page.
	controller := http.NewResponseController(w)
	if err := controller.SetWriteDeadline(time.Now().Add(3 * time.Second)); err == nil {
		defer controller.SetWriteDeadline(time.Time{})
	}
	respond(w, http.StatusOK, map[string]any{
		"changes": views, "epoch": page.Epoch, "cursor": strconv.FormatUint(page.Latest, 10), "gap": page.Gap,
		"pruned": strconv.FormatUint(page.Pruned, 10), "reset": page.Reset,
		"history_persistent": page.Persistent,
	})
}

func observationDelay(remaining, expiry time.Duration) time.Duration {
	if expiry > 0 && expiry < remaining {
		return expiry
	}
	return remaining
}
