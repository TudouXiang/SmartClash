package smartclash

import (
	"os"
	"syscall"
)

func lockProfile(file string) (func(), error) {
	p, e := syscall.UTF16PtrFromString(file)
	if e != nil {
		return nil, e
	}
	h, e := syscall.CreateFile(p, syscall.GENERIC_WRITE, 0, nil, syscall.OPEN_ALWAYS, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if e != nil {
		return nil, e
	}
	f := os.NewFile(uintptr(h), file)
	return func() { f.Close() }, nil
}
