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

// As in the Python writers, the operator grants the service a private,
// inherited ACL. Never pass a UNC/device path or network drive to OpenRoot.
func adapterOwnedByService(info os.FileInfo) bool { return privateWorkflowSetEntry(info) }

func adapterLocalVolume(volume string) bool {
	if len(volume) != 2 || volume[1] != ':' {
		return false
	}
	root, err := windows.UTF16PtrFromString(volume + "\\")
	if err != nil {
		return false
	}
	switch windows.GetDriveType(root) {
	case windows.DRIVE_FIXED, windows.DRIVE_REMOVABLE, windows.DRIVE_RAMDISK:
		return true
	}
	return false
}
