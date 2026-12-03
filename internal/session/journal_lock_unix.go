//go:build unix

package session

import (
	"os"
	"syscall"
)

func lockJournalFile(file *os.File) error {
	return syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}
