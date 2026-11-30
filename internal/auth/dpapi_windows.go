//go:build windows

package auth

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

// dpapiProtect and dpapiUnprotect call DPAPI the way .NET's
// ProtectedData.Protect(data, null, CurrentUser) does, which is what the 0.x
// releases run through Windows PowerShell: no entropy, no prompt, the current
// user's key. Each can open what the other sealed.
func dpapiProtect(data []byte) ([]byte, error) {
	return dpapiCall(data, func(in, out *windows.DataBlob) error {
		return windows.CryptProtectData(in, windows.StringToUTF16Ptr(""), nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, out)
	})
}

func dpapiUnprotect(data []byte) ([]byte, error) {
	return dpapiCall(data, func(in, out *windows.DataBlob) error {
		return windows.CryptUnprotectData(in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, out)
	})
}

func dpapiCall(data []byte, call func(in, out *windows.DataBlob) error) ([]byte, error) {
	in := windows.DataBlob{Size: uint32(len(data)), Data: unsafe.SliceData(data)}
	var out windows.DataBlob
	if err := call(&in, &out); err != nil {
		return nil, err
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	return append([]byte(nil), unsafe.Slice(out.Data, out.Size)...), nil
}
