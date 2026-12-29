//go:build windows

package main

import (
	"context"
	"fmt"
	"runtime"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	modOle32LP   = windows.NewLazySystemDLL("ole32.dll")
	modShell32LP = windows.NewLazySystemDLL("shell32.dll")
	modUser32LP  = windows.NewLazySystemDLL("user32.dll")

	procCoInitializeExLP            = modOle32LP.NewProc("CoInitializeEx")
	procCoUninitializeLP            = modOle32LP.NewProc("CoUninitialize")
	procCoCreateInstanceLP          = modOle32LP.NewProc("CoCreateInstance")
	procCoTaskMemFreeLP             = modOle32LP.NewProc("CoTaskMemFree")
	procSHCreateItemFromParsingName = modShell32LP.NewProc("SHCreateItemFromParsingName")
	procDragQueryFileW              = modShell32LP.NewProc("DragQueryFileW")
	procIsClipboardFormatAvailable  = modUser32LP.NewProc("IsClipboardFormatAvailable")
	procOpenClipboardLP             = modUser32LP.NewProc("OpenClipboard")
	procCloseClipboardLP            = modUser32LP.NewProc("CloseClipboard")
	procGetClipboardDataLP          = modUser32LP.NewProc("GetClipboardData")
)

const (
	lpCoinitApartmentThreaded = 0x00000002
	lpCoinitDisableOLE1DDE    = 0x00000004
	lpClsctxInprocServer      = 0x00000001

	fosNoChangeDir      = 0x00000008
	fosPickFolders      = 0x00000020
	fosForceFileSystem  = 0x00000040
	fosAllowMultiSelect = 0x00000200
	fosPathMustExist    = 0x00000800
	fosFileMustExist    = 0x00001000

	sigdnFileSysPath = 0x80058000

	hrOK            uint32 = 0x00000000
	hrFalse         uint32 = 0x00000001
	hrErrorCanceled uint32 = 0x800704C7

	cfHDrop = 15
)

var (
	clsidFileOpenDialog = windows.GUID{
		Data1: 0xDC1C5A9C,
		Data2: 0xE88A,
		Data3: 0x4DDE,
		Data4: [8]byte{0xA5, 0xA1, 0x60, 0xF8, 0x2A, 0x20, 0xAE, 0xF7},
	}
	iidIFileOpenDialog = windows.GUID{
		Data1: 0xD57C7288,
		Data2: 0xD4AD,
		Data3: 0x4768,
		Data4: [8]byte{0xBE, 0x02, 0x9D, 0x96, 0x95, 0x32, 0xD9, 0x60},
	}
	iidIShellItem = windows.GUID{
		Data1: 0x43826D1E,
		Data2: 0xE718,
		Data3: 0x42EE,
		Data4: [8]byte{0xBC, 0x55, 0xA1, 0xE2, 0x61, 0xC3, 0x7B, 0xFE},
	}
)

type comShellItemVtbl struct {
	QueryInterface uintptr
	AddRef         uintptr
	Release        uintptr
	BindToHandler  uintptr
	GetParent      uintptr
	GetDisplayName uintptr
	GetAttributes  uintptr
	Compare        uintptr
}

type comShellItem struct {
	vtbl *comShellItemVtbl
}

func (s *comShellItem) Release() {
	if s != nil && s.vtbl != nil {
		_, _, _ = syscall.SyscallN(s.vtbl.Release, uintptr(unsafe.Pointer(s)))
	}
}

func (s *comShellItem) GetFileSysPath() (string, error) {
	if s == nil || s.vtbl == nil {
		return "", fmt.Errorf("nil IShellItem")
	}
	var ptr *uint16
	hr, _, _ := syscall.SyscallN(
		s.vtbl.GetDisplayName,
		uintptr(unsafe.Pointer(s)),
		uintptr(sigdnFileSysPath),
		uintptr(unsafe.Pointer(&ptr)),
	)
	if int32(hr) < 0 {
		return "", fmt.Errorf("IShellItem.GetDisplayName failed: 0x%08x", uint32(hr))
	}
	if ptr == nil {
		return "", nil
	}
	defer procCoTaskMemFreeLP.Call(uintptr(unsafe.Pointer(ptr)))
	return windows.UTF16PtrToString(ptr), nil
}

type comShellItemArrayVtbl struct {
	QueryInterface             uintptr
	AddRef                     uintptr
	Release                    uintptr
	BindToHandler              uintptr
	GetPropertyStore           uintptr
	GetPropertyDescriptionList uintptr
	GetAttributes              uintptr
	GetCount                   uintptr
	GetItemAt                  uintptr
	EnumItems                  uintptr
}

type comShellItemArray struct {
	vtbl *comShellItemArrayVtbl
}

func (a *comShellItemArray) Release() {
	if a != nil && a.vtbl != nil {
		_, _, _ = syscall.SyscallN(a.vtbl.Release, uintptr(unsafe.Pointer(a)))
	}
}

func (a *comShellItemArray) GetCount() (uint32, error) {
	var count uint32
	hr, _, _ := syscall.SyscallN(
		a.vtbl.GetCount,
		uintptr(unsafe.Pointer(a)),
		uintptr(unsafe.Pointer(&count)),
	)
	if int32(hr) < 0 {
		return 0, fmt.Errorf("IShellItemArray.GetCount failed: 0x%08x", uint32(hr))
	}
	return count, nil
}

func (a *comShellItemArray) GetItemAt(idx uint32) (*comShellItem, error) {
	var item *comShellItem
	hr, _, _ := syscall.SyscallN(
		a.vtbl.GetItemAt,
		uintptr(unsafe.Pointer(a)),
		uintptr(idx),
		uintptr(unsafe.Pointer(&item)),
	)
	if int32(hr) < 0 {
		return nil, fmt.Errorf("IShellItemArray.GetItemAt failed: 0x%08x", uint32(hr))
	}
	return item, nil
}

type comFileOpenDialogVtbl struct {
	QueryInterface      uintptr // 0
	AddRef              uintptr // 1
	Release             uintptr // 2
	Show                uintptr // 3
	SetFileTypes        uintptr // 4
	SetFileTypeIndex    uintptr // 5
	GetFileTypeIndex    uintptr // 6
	Advise              uintptr // 7
	Unadvise            uintptr // 8
	SetOptions          uintptr // 9
	GetOptions          uintptr // 10
	SetDefaultFolder    uintptr // 11
	SetFolder           uintptr // 12
	GetFolder           uintptr // 13
	GetCurrentSelection uintptr // 14
	SetFileName         uintptr // 15
	GetFileName         uintptr // 16
	SetTitle            uintptr // 17
	SetOkButtonLabel    uintptr // 18
	SetFileNameLabel    uintptr // 19
	GetResult           uintptr // 20
	AddPlace            uintptr // 21
	SetDefaultExtension uintptr // 22
	Close               uintptr // 23
	SetClientGuid       uintptr // 24
	ClearClientData     uintptr // 25
	SetFilter           uintptr // 26
	GetResults          uintptr // 27
	GetSelectedItems    uintptr // 28
}

type comFileOpenDialog struct {
	vtbl *comFileOpenDialogVtbl
}

func (d *comFileOpenDialog) Release() {
	if d != nil && d.vtbl != nil {
		_, _, _ = syscall.SyscallN(d.vtbl.Release, uintptr(unsafe.Pointer(d)))
	}
}

func (d *comFileOpenDialog) GetOptions() (uint32, error) {
	var opts uint32
	hr, _, _ := syscall.SyscallN(d.vtbl.GetOptions, uintptr(unsafe.Pointer(d)), uintptr(unsafe.Pointer(&opts)))
	if int32(hr) < 0 {
		return 0, fmt.Errorf("IFileOpenDialog.GetOptions failed: 0x%08x", uint32(hr))
	}
	return opts, nil
}

func (d *comFileOpenDialog) SetOptions(opts uint32) error {
	hr, _, _ := syscall.SyscallN(d.vtbl.SetOptions, uintptr(unsafe.Pointer(d)), uintptr(opts))
	if int32(hr) < 0 {
		return fmt.Errorf("IFileOpenDialog.SetOptions failed: 0x%08x", uint32(hr))
	}
	return nil
}

func (d *comFileOpenDialog) SetTitle(title string) {
	ptr, err := windows.UTF16PtrFromString(title)
	if err != nil {
		return
	}
	_, _, _ = syscall.SyscallN(d.vtbl.SetTitle, uintptr(unsafe.Pointer(d)), uintptr(unsafe.Pointer(ptr)))
}

func (d *comFileOpenDialog) SetFolder(item *comShellItem) {
	if item == nil {
		return
	}
	_, _, _ = syscall.SyscallN(d.vtbl.SetFolder, uintptr(unsafe.Pointer(d)), uintptr(unsafe.Pointer(item)))
}

func (d *comFileOpenDialog) Show(hwnd uintptr) uint32 {
	hr, _, _ := syscall.SyscallN(d.vtbl.Show, uintptr(unsafe.Pointer(d)), hwnd)
	return uint32(hr)
}

func (d *comFileOpenDialog) GetResults() (*comShellItemArray, error) {
	var arr *comShellItemArray
	hr, _, _ := syscall.SyscallN(d.vtbl.GetResults, uintptr(unsafe.Pointer(d)), uintptr(unsafe.Pointer(&arr)))
	if int32(hr) < 0 {
		return nil, fmt.Errorf("IFileOpenDialog.GetResults failed: 0x%08x", uint32(hr))
	}
	return arr, nil
}

func pickLocalPathsNative(_ context.Context, mode, initialDir string) ([]string, bool, error) {
	type result struct {
		paths     []string
		cancelled bool
		err       error
	}
	ch := make(chan result, 1)

	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		hrInit, _, _ := procCoInitializeExLP.Call(0, lpCoinitApartmentThreaded|lpCoinitDisableOLE1DDE)
		initCode := uint32(hrInit)
		if initCode != hrOK && initCode != hrFalse {
			ch <- result{err: fmt.Errorf("CoInitializeEx(STA) failed: 0x%08x", initCode)}
			return
		}
		defer procCoUninitializeLP.Call()

		var dlg *comFileOpenDialog
		hrCreate, _, _ := procCoCreateInstanceLP.Call(
			uintptr(unsafe.Pointer(&clsidFileOpenDialog)),
			0,
			lpClsctxInprocServer,
			uintptr(unsafe.Pointer(&iidIFileOpenDialog)),
			uintptr(unsafe.Pointer(&dlg)),
		)
		if int32(hrCreate) < 0 || dlg == nil {
			ch <- result{err: fmt.Errorf("CoCreateInstance(FileOpenDialog) failed: 0x%08x", uint32(hrCreate))}
			return
		}
		defer dlg.Release()

		opts, err := dlg.GetOptions()
		if err != nil {
			ch <- result{err: err}
			return
		}
		if mode == "folder" {
			opts |= fosPickFolders | fosAllowMultiSelect | fosPathMustExist | fosForceFileSystem | fosNoChangeDir
			dlg.SetTitle("选择本机目录（直引路径）")
		} else {
			opts |= fosAllowMultiSelect | fosFileMustExist | fosForceFileSystem | fosNoChangeDir
			dlg.SetTitle("选择本机文件（直引路径）")
		}
		if err := dlg.SetOptions(opts); err != nil {
			ch <- result{err: err}
			return
		}

		if initialDir != "" {
			if dirPtr, err := windows.UTF16PtrFromString(initialDir); err == nil {
				var initItem *comShellItem
				hrItem, _, _ := procSHCreateItemFromParsingName.Call(
					uintptr(unsafe.Pointer(dirPtr)),
					0,
					uintptr(unsafe.Pointer(&iidIShellItem)),
					uintptr(unsafe.Pointer(&initItem)),
				)
				if int32(hrItem) >= 0 && initItem != nil {
					dlg.SetFolder(initItem)
					initItem.Release()
				}
			}
		}

		// Show ownerless (hwnd=0) to avoid cross-process AttachThreadInput freezing browser tabs.
		hrShow := dlg.Show(0)
		if hrShow == hrErrorCanceled {
			ch <- result{cancelled: true}
			return
		}
		if int32(hrShow) < 0 {
			ch <- result{err: fmt.Errorf("IFileOpenDialog.Show failed: 0x%08x", hrShow)}
			return
		}

		arr, err := dlg.GetResults()
		if err != nil {
			ch <- result{err: err}
			return
		}
		if arr == nil {
			ch <- result{err: fmt.Errorf("IFileOpenDialog.GetResults returned nil array")}
			return
		}
		defer arr.Release()

		count, err := arr.GetCount()
		if err != nil {
			ch <- result{err: err}
			return
		}
		if count == 0 || count == 0xFFFFFFFF {
			ch <- result{paths: nil}
			return
		}
		if count > uint32(localPathsMaxCount) {
			count = uint32(localPathsMaxCount)
		}
		limit := int(count)
		paths := make([]string, 0, limit)
		for i := 0; i < limit; i++ {
			item, err := arr.GetItemAt(uint32(i))
			if err != nil || item == nil {
				continue
			}
			p, pErr := item.GetFileSysPath()
			item.Release()
			if pErr == nil && p != "" {
				paths = append(paths, p)
			}
		}
		ch <- result{paths: paths}
	}()

	res := <-ch
	return res.paths, res.cancelled, res.err
}

func readClipboardPathsNative(_ context.Context) ([]string, error) {
	ch := make(chan []string, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		avail, _, _ := procIsClipboardFormatAvailable.Call(cfHDrop)
		if avail == 0 {
			ch <- nil
			return
		}
		opened := false
		for attempt := 0; attempt < 3; attempt++ {
			ok, _, _ := procOpenClipboardLP.Call(0)
			if ok != 0 {
				opened = true
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if !opened {
			ch <- nil
			return
		}
		defer procCloseClipboardLP.Call()

		hDrop, _, _ := procGetClipboardDataLP.Call(cfHDrop)
		if hDrop == 0 {
			ch <- nil
			return
		}
		countRaw, _, _ := procDragQueryFileW.Call(hDrop, 0xFFFFFFFF, 0, 0)
		count := uint32(countRaw)
		if count == 0 || count == 0xFFFFFFFF {
			ch <- nil
			return
		}
		if count > uint32(localPathsMaxCount) {
			count = uint32(localPathsMaxCount)
		}
		limit := int(count)
		paths := make([]string, 0, limit)
		for i := 0; i < limit; i++ {
			nRaw, _, _ := procDragQueryFileW.Call(hDrop, uintptr(i), 0, 0)
			n := uint32(nRaw)
			if n == 0 || n > 32768 {
				continue
			}
			buf := make([]uint16, n+1)
			copiedRaw, _, _ := procDragQueryFileW.Call(hDrop, uintptr(i), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
			copied := uint32(copiedRaw)
			if copied == 0 || int(copied) > len(buf) {
				continue
			}
			p := windows.UTF16ToString(buf[:copied])
			if p != "" {
				paths = append(paths, p)
			}
		}
		ch <- paths
	}()
	return <-ch, nil
}
