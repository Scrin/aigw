package sqlite

import "syscall"

// syscallUmask sets the process's umask and returns the old one.
func syscallUmask(m int) int { return syscall.Umask(m) }
