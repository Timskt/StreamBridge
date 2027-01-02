//go:build lite || liteweb

package app

func (*Gateway) syncWidgetVariables(*variant, func(string) bool) {}
