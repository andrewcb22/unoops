package vault

import (
	"errors"
	"os"
	"syscall"
)

var errBusy = errors.New("busy")

// tryLock opens the file with no sharing, so Windows itself releases the lock
// if the process dies.
func tryLock(p string) (*os.File, error) {
	name, err := syscall.UTF16PtrFromString(p)
	if err != nil {
		return nil, err
	}
	h, err := syscall.CreateFile(name, syscall.GENERIC_WRITE, 0, nil, syscall.OPEN_ALWAYS, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		const sharingViolation = syscall.Errno(32)
		if errors.Is(err, sharingViolation) {
			return nil, errBusy
		}
		return nil, err
	}
	return os.NewFile(uintptr(h), p), nil
}
