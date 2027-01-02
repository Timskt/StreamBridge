package editor

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"

	"streambridge/internal/app"
	"streambridge/internal/config"
)

// ConfigureVariableNamespaces runs once before loading accounts or starting
// the server. The running gateway owns its configuration, while a standalone
// editor reads the unexpanded YAML template.
func (s *Server) ConfigureVariableNamespaces(cfg *config.Config) error {
	if cfg == nil {
		template, _, err := s.read()
		if err != nil {
			// Keep the existing configuration error page usable.
			return nil
		}
		cfg = &template
	}
	if err := cfg.VariableNamespaces.Validate(); err != nil {
		return err
	}
	if app.Lite && len(cfg.VariableNamespaces) != 0 {
		return errors.New("custom variable namespaces require Standard")
	}
	s.variableScopes = slices.Clone(cfg.VariableNamespaces)
	if len(s.variableScopes) != 0 {
		// One signal per declared namespace releases pending long polls on removal.
		s.variableRevoked = make(map[string]chan struct{}, len(s.variableScopes))
		for _, name := range s.variableScopes {
			s.variableRevoked[name] = make(chan struct{})
		}
	}
	return nil
}

// The active store and account grants are fixed at startup. A saved removal
// immediately disables admission. An addition, including re-adding a deleted
// name, never widens the running process's permissions.
func (s *Server) availableScopes() config.VariableScopes {
	if remaining := s.variableAllowed.Load(); remaining != nil {
		return *remaining
	}
	return s.variableScopes
}

func hasStandardVariables(cfg config.Config) bool {
	return len(cfg.VariableNamespaces) > 0 || cfg.VariablePersistence != nil && *cfg.VariablePersistence
}

const standardVariablesRequired = "自定义变量命名空间和变量持久化需要 Standard 版随网关启动工作台"

var errNamespaceConflict = errors.New("暂不能移除变量命名空间")

func validateGraphNamespaces(graphs []workflowGraphDefinition, scopes config.VariableScopes) error {
	for _, graph := range graphs {
		for _, node := range graph.Nodes {
			if node.Hysteresis == nil && node.Action != "set_variable" && node.Action != workflowCollectionAction {
				continue
			}
			if validateWorkflowDeclaration(node, scopes...) != nil {
				return fmt.Errorf("%w，请先移除工作流中的变量写入和滞回绑定", errNamespaceConflict)
			}
		}
	}
	return nil
}

// Caller holds s.mu. Only removals need to stop graph publication and variable
// mutations. A nil body performs the same checks without updating either file.
func (s *Server) applyVariableNamespaces(next config.VariableScopes, body []byte, revision string) error {
	current := s.availableScopes()
	if !slices.ContainsFunc(current, func(name string) bool { return !next.Includes(name) }) {
		if body == nil {
			return nil
		}
		return s.save(body, revision)
	}
	for i := range s.accounts {
		if !s.accounts[i].namespacesAllowed(next) {
			return fmt.Errorf("%w，请先移除集成账号对该域的授权并重启", errNamespaceConflict)
		}
	}
	s.workflowMu.Lock()
	defer s.workflowMu.Unlock()
	graphs, err := s.graphStateLocked()
	if err != nil {
		return fmt.Errorf("%w，工作流定义暂不可用", errNamespaceConflict)
	}
	if err := validateGraphNamespaces(graphs.Current.Graphs, next); err != nil {
		return err
	}
	s.variableMutationMu.Lock()
	defer s.variableMutationMu.Unlock()
	if s.variablePersistErr != nil {
		return fmt.Errorf("%w，变量快照暂不可用", errNamespaceConflict)
	}
	if s.gateway == nil && !s.variablePersist {
		// A standalone editor cannot synchronize with a live snapshot owner.
		paths := config.VariableSnapshotPaths(s.path)
		for _, path := range []string{paths[0], paths[2]} {
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("%w，请在持有快照的运行工作台中清理变量和历史留存", errNamespaceConflict)
			}
		}
	}
	s.variableMu.Lock()
	store := s.variableStore
	s.variableMu.Unlock()
	if store != nil {
		scopes, _ := store.Scopes(variablePrincipal)
		for _, scope := range scopes {
			if !next.Includes(scope.Namespace) && (scope.Entries > 0 || scope.HistoryPersistent) {
				return fmt.Errorf("%w，请先删除该域中的变量或等待过期，并关闭历史留存", errNamespaceConflict)
			}
		}
	}
	if body == nil {
		return nil
	}
	if s.variablePersist && (store == nil || store.FlushSnapshot(variablePrincipal) != nil) {
		return fmt.Errorf("%w，无法清理快照中的过期变量", errNamespaceConflict)
	}
	if err := s.save(body, revision); err != nil {
		return err
	}
	remaining := slices.DeleteFunc(slices.Clone(current), func(name string) bool { return !next.Includes(name) })
	s.variableAllowed.Store(&remaining)
	for _, name := range current {
		if !next.Includes(name) {
			close(s.variableRevoked[name])
		}
	}
	return nil
}

func (s *Server) checkVariableNamespaces(w http.ResponseWriter, next config.VariableScopes) bool {
	if err := s.applyVariableNamespaces(next, nil, ""); err != nil {
		fail(w, http.StatusUnprocessableEntity, err.Error())
		return false
	}
	return true
}
