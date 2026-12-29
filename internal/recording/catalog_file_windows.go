//go:build windows && !lite && !liteweb

package recording

import (
	"os"
	"syscall"

	"golang.org/x/sys/windows"
)

func privateRecordingInfo(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Win32FileAttributeData)
	return ok && stat.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT == 0
}

func openRecordingFile(root *os.Root, name string) (*os.File, error) {
	return root.Open(name)
}

func privateRecordingHandle(file *os.File, info os.FileInfo) bool {
	var handleInfo windows.ByHandleFileInformation
	return privateRecordingInfo(info) && windows.GetFileInformationByHandle(windows.Handle(file.Fd()), &handleInfo) == nil && handleInfo.NumberOfLinks == 1
}

// The Windows FileInfo does not include the hard-link count when read by
// Lstat. Check it on the secured file handle before publishing metadata.
func privateRecordingEntry(root *os.Root, name string, before os.FileInfo) bool {
	file, err := openRecordingFile(root, name)
	if err != nil {
		return false
	}
	defer file.Close()
	info, err := file.Stat()
	return err == nil && os.SameFile(before, info) && privateRecordingHandle(file, info)
}
