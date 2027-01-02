package config

import (
	"errors"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const MaxVariableNamespaces = 16

// VariableScopes contains only explicit additions to the built-in namespaces.
// The user. prefix distinguishes a custom name from a typo in a built-in
// reference when validating a single filter outside a complete configuration.
type VariableScopes []string

func VariableNamespaces() []string {
	return []string{"web", "camera", "business"}
}

func ValidCustomVariableNamespace(name string) bool {
	id, ok := strings.CutPrefix(name, "user.")
	if !ok || len(id) == 0 || len(id) > 32 || id[0] < 'a' || id[0] > 'z' {
		return false
	}
	for _, c := range id[1:] {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

func ValidVariableNamespace(name string) bool {
	return slices.Contains(VariableNamespaces(), name) || ValidCustomVariableNamespace(name)
}

// Variable grants name an exact key. There is no wildcard grant.
func ValidVariableGrantKey(key string) bool {
	return key != "" && key != "*" && len(key) <= 128 && utf8.ValidString(key) && strings.IndexFunc(key, unicode.IsControl) < 0
}

func (scopes VariableScopes) Includes(name string) bool {
	return slices.Contains(VariableNamespaces(), name) || slices.Contains(scopes, name)
}

func (scopes VariableScopes) All() []string {
	return append(VariableNamespaces(), scopes...)
}

func (scopes VariableScopes) Validate() error {
	if len(scopes) > MaxVariableNamespaces {
		return errors.New("variable_namespaces allows at most 16 custom namespaces")
	}
	for i, name := range scopes {
		if !ValidCustomVariableNamespace(name) || slices.Contains(scopes[:i], name) {
			return errors.New("variable_namespaces requires unique names matching user.[a-z][a-z0-9_-]{0,31}")
		}
	}
	return nil
}

var errUnknownVariableScope = errors.New("variable binding requires a built-in namespace or a declaration in variable_namespaces")

func (scopes VariableScopes) includesBinding(binding string) bool {
	namespace, _, _ := strings.Cut(binding, ":")
	return binding == "" || scopes.Includes(namespace)
}

// Check disabled bindings too so enabling a layer or playlist item later
// cannot create a dangling reference after a namespace was removed.
func (c *Config) validateVariableNamespaces() error {
	if err := c.VariableNamespaces.Validate(); err != nil {
		return err
	}
	var issue error
	check := func(binding string) {
		if !c.VariableNamespaces.includesBinding(binding) {
			issue = errUnknownVariableScope
		}
	}
	for _, f := range c.Filters {
		for _, binding := range f.Enhancement.EnvironmentBindings() {
			check(binding.Variable)
		}
		if err := f.visitAppearances(func(rule *AppearanceRule, _, _ bool) error {
			rule.Variable.visitKeys(check)
			return issue
		}, true); err != nil {
			return err
		}
	}
	for _, source := range c.Sources {
		if source.VirtualSource != nil {
			for _, item := range source.VirtualSource.Playlist {
				item.Condition.visitKeys(check)
			}
		}
	}
	return issue
}
