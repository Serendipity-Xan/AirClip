//go:build windows

package tray

import (
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	sendComBase    = windows.NewLazySystemDLL("combase.dll")
	roInitialize   = sendComBase.NewProc("RoInitialize")
	roUninitialize = sendComBase.NewProc("RoUninitialize")
	roGetFactory   = sendComBase.NewProc("RoGetActivationFactory")
	roActivate     = sendComBase.NewProc("RoActivateInstance")
	createHString  = sendComBase.NewProc("WindowsCreateString")
	deleteHString  = sendComBase.NewProc("WindowsDeleteString")
)

// Windows SDK windows.ui.notifications.h and windows.data.xml.dom.h.
// WinRT interfaces inherit IInspectable (slots 0..5).
var (
	iidToastManagerStatics = windows.GUID{Data1: 0x50ac103f, Data2: 0xd235, Data3: 0x4598, Data4: [8]byte{0xbb, 0xef, 0x98, 0xfe, 0x4d, 0x1a, 0x3a, 0xd4}}
	iidToastFactory        = windows.GUID{Data1: 0x04124b20, Data2: 0x82c6, Data3: 0x4229, Data4: [8]byte{0xb1, 0x09, 0xfd, 0x9e, 0xd4, 0x66, 0x2b, 0x53}}
	iidXMLDocument         = windows.GUID{Data1: 0xf7f3a506, Data2: 0x1e87, Data3: 0x42d6, Data4: [8]byte{0xbc, 0xfb, 0xb8, 0xc8, 0x09, 0xfa, 0x54, 0x94}}
	iidXMLDocumentIO       = windows.GUID{Data1: 0x6cd0e74e, Data2: 0xee65, Data3: 0x4489, Data4: [8]byte{0x9e, 0xbf, 0xca, 0x43, 0xe8, 0x7b, 0xa6, 0x37}}
)

func sendHString(value string) uintptr {
	u, err := windows.UTF16FromString(value)
	if err != nil {
		return 0
	}
	var h uintptr
	hr, _, _ := createHString.Call(uintptr(unsafe.Pointer(&u[0])), uintptr(len(u)-1), uintptr(unsafe.Pointer(&h)))
	if int32(hr) < 0 {
		return 0
	}
	return h
}

// A nil IID requests an instance, otherwise request the given factory interface.
func sendRuntimeClass(name string, iid *windows.GUID) unsafe.Pointer {
	h := sendHString(name)
	if h == 0 {
		return nil
	}
	defer deleteHString.Call(h)
	var obj unsafe.Pointer
	var hr uintptr
	if iid == nil {
		hr, _, _ = roActivate.Call(h, uintptr(unsafe.Pointer(&obj)))
	} else {
		hr, _, _ = roGetFactory.Call(h, uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&obj)))
	}
	if int32(hr) < 0 {
		return nil
	}
	return obj
}

func sendRelease(obj unsafe.Pointer) {
	syscall.SyscallN(comSlot(obj, 2), uintptr(obj))
}

func sendQueryInterface(obj unsafe.Pointer, iid *windows.GUID) unsafe.Pointer {
	var out unsafe.Pointer
	hr, _, _ := syscall.SyscallN(comSlot(obj, 0), uintptr(obj), uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&out)))
	if int32(hr) < 0 {
		return nil
	}
	return out
}

// Called only on Run's locked tray thread (OLE STA). S_FALSE also requires
// RoUninitialize. Never keep COM objects or protocol state between posts.
func showWinRTToast(payload string) bool {
	for _, proc := range []*windows.LazyProc{roInitialize, roUninitialize, roGetFactory, roActivate, createHString, deleteHString} {
		if proc.Find() != nil {
			return false
		}
	}
	hr, _, _ := roInitialize.Call(0) // RO_INIT_SINGLETHREADED
	if int32(hr) < 0 {
		return false
	}
	defer roUninitialize.Call()

	manager := sendRuntimeClass("Windows.UI.Notifications.ToastNotificationManager", &iidToastManagerStatics)
	if manager == nil {
		return false
	}
	defer sendRelease(manager)
	id := sendHString(sendAUMID)
	if id == 0 {
		return false
	}
	defer deleteHString.Call(id)
	var notifier unsafe.Pointer
	// IToastNotificationManagerStatics::CreateToastNotifierWithId
	hr, _, _ = syscall.SyscallN(comSlot(manager, 7), uintptr(manager), id, uintptr(unsafe.Pointer(&notifier)))
	if int32(hr) < 0 || notifier == nil {
		return false
	}
	defer sendRelease(notifier)
	var setting int32
	// IToastNotifier::get_Setting. On denial or unknown policy, do not retry
	// through a different Windows notification channel.
	hr, _, _ = syscall.SyscallN(comSlot(notifier, 8), uintptr(notifier), uintptr(unsafe.Pointer(&setting)))
	if int32(hr) < 0 || setting != 0 {
		return true
	}

	doc := sendRuntimeClass("Windows.Data.Xml.Dom.XmlDocument", nil)
	if doc == nil {
		return false
	}
	defer sendRelease(doc)
	io := sendQueryInterface(doc, &iidXMLDocumentIO)
	if io == nil {
		return false
	}
	defer sendRelease(io)
	text := sendHString(payload)
	if text == 0 {
		return false
	}
	defer deleteHString.Call(text)
	// IXmlDocumentIO::LoadXml
	hr, _, _ = syscall.SyscallN(comSlot(io, 6), uintptr(io), text)
	if int32(hr) < 0 {
		return false
	}
	content := sendQueryInterface(doc, &iidXMLDocument)
	if content == nil {
		return false
	}
	defer sendRelease(content)
	factory := sendRuntimeClass("Windows.UI.Notifications.ToastNotification", &iidToastFactory)
	if factory == nil {
		return false
	}
	defer sendRelease(factory)
	var toast unsafe.Pointer
	// IToastNotificationFactory::CreateToastNotification
	hr, _, _ = syscall.SyscallN(comSlot(factory, 6), uintptr(factory), uintptr(content), uintptr(unsafe.Pointer(&toast)))
	if int32(hr) < 0 || toast == nil {
		return false
	}
	defer sendRelease(toast)
	// IToastNotifier::Show. Never retry after dispatch: a policy rejection or
	// ambiguous RPC failure must not cause a second, untracked notification.
	syscall.SyscallN(comSlot(notifier, 6), uintptr(notifier), uintptr(toast))
	return true
}
