//go:build !unix && !windows && !lite && !liteweb

package editor

import (
	"errors"
	"os"
)

func openWorkflowSetFile(*os.Root, string) (*os.File, error) {
	return nil, errors.New("workflow deployment files require Linux, macOS or Windows")
}

func privateWorkflowSetFile(*os.File, os.FileInfo) bool { return false }
func privateWorkflowSetEntry(os.FileInfo) bool          { return false }
func adapterOwnedByService(os.FileInfo) bool            { return false }
func adapterLocalVolume(string) bool                    { return false }
