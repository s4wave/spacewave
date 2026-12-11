//go:build windows

package launcher_install

import (
	"path/filepath"
	"runtime"
	"syscall"
	"unsafe"

	"github.com/pkg/errors"
	"golang.org/x/sys/windows"
)

// procCoCreateInstance creates COM objects. x/sys/windows does not wrap it.
var procCoCreateInstance = windows.NewLazySystemDLL("ole32.dll").NewProc("CoCreateInstance")

// COM class and interface IDs for writing a shell link.
var (
	// clsidShellLink is CLSID_ShellLink.
	clsidShellLink = windows.GUID{Data1: 0x00021401, Data4: [8]byte{0xc0, 0, 0, 0, 0, 0, 0, 0x46}}
	// iidShellLinkW is IID_IShellLinkW.
	iidShellLinkW = windows.GUID{Data1: 0x000214f9, Data4: [8]byte{0xc0, 0, 0, 0, 0, 0, 0, 0x46}}
	// iidPersistFile is IID_IPersistFile.
	iidPersistFile = windows.GUID{Data1: 0x0000010b, Data4: [8]byte{0xc0, 0, 0, 0, 0, 0, 0, 0x46}}
	// iidPropertyStore is IID_IPropertyStore.
	iidPropertyStore = windows.GUID{Data1: 0x886d8eeb, Data2: 0x8cf2, Data3: 0x4446, Data4: [8]byte{0x8d, 0x02, 0xcd, 0xba, 0x1d, 0xbd, 0xcf, 0x99}}
	// pkeyAppUserModelID is System.AppUserModel.ID ({9F4C2855-9F79-4B39-A8D0-E1D42DE1D5F3}, 5).
	pkeyAppUserModelID = propertyKey{
		fmtid: windows.GUID{Data1: 0x9f4c2855, Data2: 0x9f79, Data3: 0x4b39, Data4: [8]byte{0xa8, 0xd0, 0xe1, 0xd4, 0x2d, 0xe1, 0xd5, 0xf3}},
		pid:   5,
	}
)

// propertyKey matches the Windows PROPERTYKEY struct layout.
type propertyKey struct {
	fmtid windows.GUID
	pid   uint32
}

// propVariant matches the 64-bit Windows PROPVARIANT layout for VT_LPWSTR.
type propVariant struct {
	vt        uint16
	reserved1 uint16
	reserved2 uint16
	reserved3 uint16
	ptr       uintptr
	pad       uintptr
}

// vtLPWSTR is the PROPVARIANT type code for a wide string pointer.
const vtLPWSTR = 31

// Vtable slots of the COM methods writeShortcut calls.
const (
	// slotQueryInterface is IUnknown::QueryInterface.
	slotQueryInterface = 0
	// slotRelease is IUnknown::Release.
	slotRelease = 2
	// slotSetDescription is IShellLinkW::SetDescription.
	slotSetDescription = 7
	// slotSetWorkingDirectory is IShellLinkW::SetWorkingDirectory.
	slotSetWorkingDirectory = 9
	// slotSetIconLocation is IShellLinkW::SetIconLocation.
	slotSetIconLocation = 17
	// slotSetPath is IShellLinkW::SetPath.
	slotSetPath = 20
	// slotSave is IPersistFile::Save.
	slotSave = 6
	// slotSetValue is IPropertyStore::SetValue.
	slotSetValue = 6
	// slotCommit is IPropertyStore::Commit.
	slotCommit = 7
)

// comObject is the memory layout of a COM interface pointer.
type comObject struct {
	// vtbl points to the interface's method table.
	vtbl *[21]uintptr
}

// call invokes the method in slot with args and converts a failed HRESULT.
func (o *comObject) call(slot int, args ...uintptr) error {
	hr, _, _ := syscall.SyscallN(o.vtbl[slot], append([]uintptr{uintptr(unsafe.Pointer(o))}, args...)...)
	if int32(hr) < 0 {
		return errors.Errorf("HRESULT 0x%08x", uint32(hr))
	}
	return nil
}

// release drops the caller's reference.
func (o *comObject) release() {
	_, _, _ = syscall.SyscallN(o.vtbl[slotRelease], uintptr(unsafe.Pointer(o)))
}

// writeShortcut saves a Start menu shortcut at path that starts target, using
// target's own icon.
func writeShortcut(path, target, description string) error {
	// COM state is per thread, so keep this goroutine on one apartment thread.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED); err != nil && !errors.Is(err, syscall.Errno(1)) {
		return errors.Wrap(err, "initialize COM")
	}
	defer windows.CoUninitialize()

	// Create the shell link and its file persistence interface.
	var link *comObject
	hr, _, _ := procCoCreateInstance.Call(
		uintptr(unsafe.Pointer(&clsidShellLink)),
		0,
		windows.CLSCTX_INPROC_SERVER,
		uintptr(unsafe.Pointer(&iidShellLinkW)),
		uintptr(unsafe.Pointer(&link)),
	)
	if int32(hr) < 0 {
		return errors.Errorf("create shell link: HRESULT 0x%08x", uint32(hr))
	}
	defer link.release()
	var file *comObject
	if err := link.call(slotQueryInterface, uintptr(unsafe.Pointer(&iidPersistFile)), uintptr(unsafe.Pointer(&file))); err != nil {
		return errors.Wrap(err, "query shell link file interface")
	}
	defer file.release()

	// Point the link at target and its folder.
	fields := []struct {
		slot  int
		value string
	}{
		{slotSetPath, target},
		{slotSetWorkingDirectory, filepath.Dir(target)},
		{slotSetDescription, description},
	}
	for _, field := range fields {
		ptr, err := windows.UTF16PtrFromString(field.value)
		if err != nil {
			return err
		}
		if err := link.call(field.slot, uintptr(unsafe.Pointer(ptr))); err != nil {
			return errors.Wrap(err, "set shell link field")
		}
	}

	// Show target's own icon.
	icon, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	if err := link.call(slotSetIconLocation, uintptr(unsafe.Pointer(icon)), 0); err != nil {
		return errors.Wrap(err, "set shell link icon")
	}

	// Attach System.AppUserModel.ID so Windows groups pinned shortcuts and running windows.
	if err := setShortcutAppUserModelID(link, AppID); err != nil {
		return err
	}

	// Save the link at path, replacing an earlier one.
	pathPtr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	if err := file.call(slotSave, uintptr(unsafe.Pointer(pathPtr)), 1); err != nil {
		return errors.Wrap(err, "save Start menu shortcut")
	}
	return nil
}

// setShortcutAppUserModelID writes System.AppUserModel.ID onto an IShellLinkW via IPropertyStore.
func setShortcutAppUserModelID(link *comObject, appID string) error {
	// Query IPropertyStore on the shell link object.
	var store *comObject
	if err := link.call(slotQueryInterface, uintptr(unsafe.Pointer(&iidPropertyStore)), uintptr(unsafe.Pointer(&store))); err != nil {
		return errors.Wrap(err, "query shell link property store")
	}
	defer store.release()

	// Encode appID as VT_LPWSTR and commit it to the property store.
	idPtr, err := windows.UTF16PtrFromString(appID)
	if err != nil {
		return err
	}
	pv := propVariant{
		vt:  vtLPWSTR,
		ptr: uintptr(unsafe.Pointer(idPtr)),
	}
	key := pkeyAppUserModelID
	if err := store.call(slotSetValue, uintptr(unsafe.Pointer(&key)), uintptr(unsafe.Pointer(&pv))); err != nil {
		return errors.Wrap(err, "set shortcut AppUserModelID")
	}
	if err := store.call(slotCommit); err != nil {
		return errors.Wrap(err, "commit shortcut property store")
	}
	runtime.KeepAlive(idPtr)
	return nil
}
