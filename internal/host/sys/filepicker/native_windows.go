//go:build windows

package filepicker

import (
	"context"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/wentf9/xops-cli/core/conc"
	"github.com/wentf9/xops-cli/core/ports"
	"github.com/wentf9/xops-cli/internal/i18n"
	"golang.org/x/sys/windows"
)

const (
	ofnHideReadOnly     uint32 = 0x00000004
	ofnNoChangeDir      uint32 = 0x00000008
	ofnAllowMultiSelect uint32 = 0x00000200
	ofnPathMustExist    uint32 = 0x00000800
	ofnFileMustExist    uint32 = 0x00001000
	ofnExplorer         uint32 = 0x00080000

	fnerrBufferTooSmall uint32 = 0x3003

	uoiFlags   uint32 = 1
	wsfVisible uint32 = 0x0001

	pmNoRemove uint32 = 0x0000
	wmClose    uint32 = 0x0010
	wmQuit     uint32 = 0x0012

	win32CancelPollInterval = 50 * time.Millisecond

	// 32768 UTF-16 code units = 64 KiB buffer for multi-select file lists.
	win32FileBufUTF16Chars = 32768
)

type nativePlatformState struct {
	initOnce sync.Once
	api      win32FilePickerAPI
	closeCB  uintptr
}

type userObjectFlags struct {
	Inherit  uint32
	Reserved uint32
	Flags    uint32
}

type openFileNameW struct {
	StructSize      uint32
	Owner           uintptr
	Instance        uintptr
	Filter          *uint16
	CustomFilter    *uint16
	MaxCustomFilter uint32
	FilterIndex     uint32
	File            *uint16
	MaxFile         uint32
	FileTitle       *uint16
	MaxFileTitle    uint32
	InitialDir      *uint16
	Title           *uint16
	Flags           uint32
	FileOffset      uint16
	FileExtension   uint16
	DefExt          *uint16
	CustData        uintptr
	Hook            uintptr
	TemplateName    *uint16
	ReservedPtr     uintptr
	ReservedDW      uint32
	FlagsEx         uint32
}

const (
	ofnPtrSize           = unsafe.Sizeof(uintptr(0))
	ofnExpectedSize      = 16*ofnPtrSize + 24
	ofnExpectedOwnerOff  = ofnPtrSize
	ofnExpectedFileOff   = 5*ofnPtrSize + 8
	ofnExpectedMaxOff    = 6*ofnPtrSize + 8
	ofnExpectedInitOff   = 9*ofnPtrSize + 8
	ofnExpectedTitleOff  = 10*ofnPtrSize + 8
	ofnExpectedFlagsOff  = 11*ofnPtrSize + 8
	ofnExpectedDefExtOff = 11*ofnPtrSize + 16
)

const (
	_ uintptr = unsafe.Sizeof(openFileNameW{}) - ofnExpectedSize
	_ uintptr = ofnExpectedSize - unsafe.Sizeof(openFileNameW{})
	_ uintptr = unsafe.Offsetof(openFileNameW{}.Owner) - ofnExpectedOwnerOff
	_ uintptr = ofnExpectedOwnerOff - unsafe.Offsetof(openFileNameW{}.Owner)
	_ uintptr = unsafe.Offsetof(openFileNameW{}.File) - ofnExpectedFileOff
	_ uintptr = ofnExpectedFileOff - unsafe.Offsetof(openFileNameW{}.File)
	_ uintptr = unsafe.Offsetof(openFileNameW{}.MaxFile) - ofnExpectedMaxOff
	_ uintptr = ofnExpectedMaxOff - unsafe.Offsetof(openFileNameW{}.MaxFile)
	_ uintptr = unsafe.Offsetof(openFileNameW{}.InitialDir) - ofnExpectedInitOff
	_ uintptr = ofnExpectedInitOff - unsafe.Offsetof(openFileNameW{}.InitialDir)
	_ uintptr = unsafe.Offsetof(openFileNameW{}.Title) - ofnExpectedTitleOff
	_ uintptr = ofnExpectedTitleOff - unsafe.Offsetof(openFileNameW{}.Title)
	_ uintptr = unsafe.Offsetof(openFileNameW{}.Flags) - ofnExpectedFlagsOff
	_ uintptr = ofnExpectedFlagsOff - unsafe.Offsetof(openFileNameW{}.Flags)
	_ uintptr = unsafe.Offsetof(openFileNameW{}.DefExt) - ofnExpectedDefExtOff
	_ uintptr = ofnExpectedDefExtOff - unsafe.Offsetof(openFileNameW{}.DefExt)
)

type win32FilePickerAPI struct {
	getOpenFileNameW     *windows.LazyProc
	commDlgExtendedError *windows.LazyProc
	getProcessWindowStat *windows.LazyProc
	getUserObjectInfoW   *windows.LazyProc
	peekMessageW         *windows.LazyProc
	postThreadMessageW   *windows.LazyProc
	enumThreadWindows    *windows.LazyProc
	postMessageW         *windows.LazyProc
}

func loadWin32FilePickerAPI() win32FilePickerAPI {
	comdlg32 := windows.NewLazySystemDLL("comdlg32.dll")
	user32 := windows.NewLazySystemDLL("user32.dll")
	return win32FilePickerAPI{
		getOpenFileNameW:     comdlg32.NewProc("GetOpenFileNameW"),
		commDlgExtendedError: comdlg32.NewProc("CommDlgExtendedError"),
		getProcessWindowStat: user32.NewProc("GetProcessWindowStation"),
		getUserObjectInfoW:   user32.NewProc("GetUserObjectInformationW"),
		peekMessageW:         user32.NewProc("PeekMessageW"),
		postThreadMessageW:   user32.NewProc("PostThreadMessageW"),
		enumThreadWindows:    user32.NewProc("EnumThreadWindows"),
		postMessageW:         user32.NewProc("PostMessageW"),
	}
}

func (s *nativePlatformState) win32State() (win32FilePickerAPI, uintptr) {
	s.initOnce.Do(func() {
		s.api = loadWin32FilePickerAPI()
		s.closeCB = windows.NewCallback(enumCloseDialogWindow)
	})
	return s.api, s.closeCB
}

// enumCloseDialogWindow is an EnumThreadWindows WNDENUMPROC that posts WM_CLOSE
// to each window owned by the modal file dialog thread. lParam carries PostMessageW's address.
func enumCloseDialogWindow(hwnd, postMsgAddr uintptr) uintptr {
	if hwnd != 0 && postMsgAddr != 0 {
		_, _, _ = syscall.SyscallN(postMsgAddr, hwnd, uintptr(wmClose), 0, 0)
	}
	return 1
}

func checkInteractiveWindowStation(api win32FilePickerAPI) error {
	hWinsta, _, _ := api.getProcessWindowStat.Call()
	if hWinsta == 0 {
		return i18n.EF(ports.ErrUnsupported, i18n.KeyHostFilePickerUnsupported)
	}
	var flags userObjectFlags
	var needed uint32
	r1, _, _ := api.getUserObjectInfoW.Call(
		hWinsta,
		uintptr(uoiFlags),
		uintptr(unsafe.Pointer(&flags)),
		unsafe.Sizeof(flags),
		uintptr(unsafe.Pointer(&needed)),
	)
	runtime.KeepAlive(&flags)
	runtime.KeepAlive(&needed)
	if r1 == 0 || flags.Flags&wsfVisible == 0 {
		return i18n.EF(ports.ErrUnsupported, i18n.KeyHostFilePickerUnsupported)
	}
	return nil
}

type win32DialogOutcome struct {
	ok     bool
	extErr uint32
}

func (s *nativePlatformState) pickFiles(ctx context.Context, _ *NativePicker, opts PickOptions) (PickResult, error) {
	api, closeCB := s.win32State()
	if err := checkInteractiveWindowStation(api); err != nil {
		return PickResult{}, err
	}
	fileBuf := make([]uint16, win32FileBufUTF16Chars)
	titlePtr, initDirPtr, err := encodeWin32DialogStrings(opts)
	if err != nil {
		return PickResult{}, err
	}
	flags := ofnExplorer | ofnFileMustExist | ofnPathMustExist | ofnNoChangeDir | ofnHideReadOnly
	if opts.MultiSelect {
		flags |= ofnAllowMultiSelect
	}
	ofn := openFileNameW{
		StructSize: uint32(unsafe.Sizeof(openFileNameW{})),
		File:       &fileBuf[0],
		MaxFile:    uint32(len(fileBuf)),
		InitialDir: initDirPtr,
		Title:      titlePtr,
		Flags:      flags,
	}

	tidCh := make(chan uint32, 1)
	doneCh := make(chan win32DialogOutcome, 1)
	var outcome win32DialogOutcome
	scopeErr := conc.RunScoped(ctx, func(scopeCtx context.Context, nursery *conc.Nursery) error {
		if gErr := nursery.Go(func(taskCtx context.Context) error {
			runWin32OpenFileDialog(taskCtx, api, &ofn, fileBuf, titlePtr, initDirPtr, tidCh, doneCh)
			return nil
		}); gErr != nil {
			return gErr
		}
		tid := <-tidCh
		select {
		case outcome = <-doneCh:
			return nil
		case <-scopeCtx.Done():
			dismissWin32Dialog(api, closeCB, tid, doneCh)
			return scopeCtx.Err()
		}
	})
	if scopeErr != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return PickResult{}, ctxErr
		}
		return PickResult{}, scopeErr
	}
	return finalizeWin32Outcome(ctx, outcome, fileBuf)
}

func dismissWin32Dialog(api win32FilePickerAPI, closeCB uintptr, tid uint32, doneCh <-chan win32DialogOutcome) {
	if tid == 0 {
		<-doneCh
		return
	}
	nudgeWin32DialogClose(api, closeCB, tid)
	ticker := time.NewTicker(win32CancelPollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-doneCh:
			return
		case <-ticker.C:
			nudgeWin32DialogClose(api, closeCB, tid)
		}
	}
}

func nudgeWin32DialogClose(api win32FilePickerAPI, closeCB uintptr, tid uint32) {
	if closeCB != 0 && api.postMessageW.Find() == nil {
		_, _, _ = api.enumThreadWindows.Call(uintptr(tid), closeCB, api.postMessageW.Addr())
	}
	_, _, _ = api.postThreadMessageW.Call(uintptr(tid), uintptr(wmQuit), 0, 0)
}

func encodeWin32DialogStrings(opts PickOptions) (titlePtr, initDirPtr *uint16, err error) {
	title := sanitizeDialogTitle(opts.Title)
	if title == "" {
		title = defaultDialogTitleFallback
	}
	titlePtr, err = windows.UTF16PtrFromString(title)
	if err != nil {
		return nil, nil, i18n.WrapS(ports.ErrInvalidArgument, err, i18n.KeyHostInvalidField, i18n.Str("field", "Title"))
	}
	if dir, ok := opts.InitialDir.Get(); ok && dir.IsValid() && dir.IsAbs() {
		initDirPtr, err = windows.UTF16PtrFromString(filepath.FromSlash(dir.String()))
		if err != nil {
			return nil, nil, i18n.WrapS(ports.ErrInvalidArgument, err, i18n.KeyHostInvalidField, i18n.Str("field", "InitialDir"))
		}
	}
	return titlePtr, initDirPtr, nil
}

func runWin32OpenFileDialog(
	ctx context.Context,
	api win32FilePickerAPI,
	ofn *openFileNameW,
	fileBuf []uint16,
	titlePtr, initDirPtr *uint16,
	tidCh chan<- uint32,
	doneCh chan<- win32DialogOutcome,
) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	// Ensure a Win32 message queue exists on this OS thread before publishing tid
	// so PostThreadMessageW(WM_QUIT) is guaranteed to be delivered if ctx cancels.
	var msgBuf [8]uintptr
	_, _, _ = api.peekMessageW.Call(uintptr(unsafe.Pointer(&msgBuf[0])), 0, 0, 0, uintptr(pmNoRemove))
	runtime.KeepAlive(&msgBuf)

	tidCh <- windows.GetCurrentThreadId()
	if ctx.Err() != nil {
		doneCh <- win32DialogOutcome{}
		return
	}

	r1, _, _ := api.getOpenFileNameW.Call(uintptr(unsafe.Pointer(ofn)))
	runtime.KeepAlive(ofn)
	runtime.KeepAlive(fileBuf)
	runtime.KeepAlive(titlePtr)
	runtime.KeepAlive(initDirPtr)
	if r1 != 0 {
		doneCh <- win32DialogOutcome{ok: true}
		return
	}
	ext, _, _ := api.commDlgExtendedError.Call()
	doneCh <- win32DialogOutcome{ok: false, extErr: uint32(ext)}
}

func finalizeWin32Outcome(ctx context.Context, outcome win32DialogOutcome, fileBuf []uint16) (PickResult, error) {
	if err := ctx.Err(); err != nil {
		return PickResult{}, err
	}
	if !outcome.ok {
		switch outcome.extErr {
		case 0:
			return PickResult{Canceled: true}, nil
		case fnerrBufferTooSmall:
			return PickResult{}, i18n.EF(ports.ErrLimitExceeded, i18n.KeyHostFilePickerBufferTooSmall)
		default:
			return PickResult{}, i18n.EF(ports.ErrUnsupported, i18n.KeyHostFilePickerNativeFailed, i18n.Str("backend", "win32"))
		}
	}
	paths, err := ParseWin32OpenFileNameBuffer(fileBuf)
	if err != nil {
		return PickResult{}, err
	}
	if len(paths) == 0 {
		return PickResult{Canceled: true}, nil
	}
	return PickResult{Paths: paths}, nil
}
