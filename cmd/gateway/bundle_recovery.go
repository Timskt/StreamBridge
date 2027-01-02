//go:build !lite && !liteweb

package main

import "streambridge/internal/editor"

func recoverBundleBeforeLoad(path string) error { return editor.RecoverSolutionBundle(path) }
