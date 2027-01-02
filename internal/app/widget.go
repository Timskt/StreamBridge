//go:build !lite && !liteweb

package app

// Gateway.mu protects configuration, existing snapshots and variable writes.
// The encoder takes a read-only snapshot under a separate short-lived lock.
func (g *Gateway) syncWidgetVariables(v *variant, matches func(string) bool) {
	if matches == nil {
		v.processing.SetWidgetBindings(v.spec.WidgetVariableKeys())
	}
	for _, key := range v.processing.WidgetBindings() {
		if matches == nil || matches(key) {
			value := g.appearanceVariables[key]
			v.processing.SetWidgetVariable(key, value.JSON, value.ExpiresAt)
		}
	}
}
