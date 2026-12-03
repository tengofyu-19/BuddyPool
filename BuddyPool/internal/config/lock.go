package config

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

// InstanceLock holds a file-based PID lock to prevent duplicate instances.
type InstanceLock struct {
	path string
}

// AcquireLock creates or takes over the instance lock file in dataDir.
// Returns an error if another live process already holds the lock.
func AcquireLock(dataDir string) (*InstanceLock, error) {
	lockPath := filepath.Join(dataDir, "buddypool.lock")

	// Check for existing lock.
	data, err := os.ReadFile(lockPath)
	if err == nil {
		pidStr := strings.TrimSpace(string(data))
		if pid, parseErr := strconv.Atoi(pidStr); parseErr == nil {
			if processAlive(pid) {
				return nil, fmt.Errorf("config: another instance is running (PID %d, lock %s)", pid, lockPath)
			}
		}
		// Stale lock – remove it.
		_ = os.Remove(lockPath)
	}

	// Write our PID.
	pid := os.Getpid()
	if err := os.WriteFile(lockPath, []byte(strconv.Itoa(pid)), 0o644); err != nil {
		return nil, fmt.Errorf("config: write lock file: %w", err)
	}
	return &InstanceLock{path: lockPath}, nil
}

// Release removes the lock file.
func (l *InstanceLock) Release() {
	if l != nil && l.path != "" {
		_ = os.Remove(l.path)
	}
}

// processAlive checks whether a process with the given PID exists.
func processAlive(pid int) bool {
	if runtime.GOOS == "windows" {
		const PROCESS_QUERY_LIMITED_INFORMATION = 0x1000
		const STILL_ACTIVE = 259
		h, err := syscall.OpenProcess(PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
		if err != nil {
			return false
		}
		defer syscall.CloseHandle(h)
		var exitCode uint32
		if err := syscall.GetExitCodeProcess(h, &exitCode); err != nil {
			return false
		}
		return exitCode == STILL_ACTIVE
	}

	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	return p.Signal(syscall.Signal(0)) == nil
}
