//go:build !lite && !liteweb

package editor

import (
	"os"
	"syscall"

	"golang.org/x/sys/windows"
)

func openWorkflowSetFile(root *os.Root, name string) (*os.File, error) { return root.Open(name) }

func privateWorkflowSetEntry(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Win32FileAttributeData)
	return ok && stat.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT == 0
}

func privateWorkflowSetFile(file *os.File, entry os.FileInfo) bool {
	var info windows.ByHandleFileInformation
	return privateWorkflowSetEntry(entry) && windows.GetFileInformationByHandle(windows.Handle(file.Fd()), &info) == nil && info.NumberOfLinks == 1
}
