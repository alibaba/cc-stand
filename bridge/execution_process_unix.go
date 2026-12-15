//go:build !windows

package bridge

import (
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func signalExecutionProcess(pid int) error {
	if pid <= 0 {
		return nil
	}
	if err := syscall.Kill(-pid, syscall.SIGINT); err == nil {
		return nil
	}
	return syscall.Kill(pid, syscall.SIGINT)
}

// forceKillExecutionProcess terminates the execution process group, falling
// back to the leader when the process group is no longer addressable.
func forceKillExecutionProcess(pid int) error {
	if pid <= 0 {
		return nil
	}
	if err := syscall.Kill(-pid, syscall.SIGKILL); err == nil {
		return nil
	}
	return syscall.Kill(pid, syscall.SIGKILL)
}

// executionProcessAlive reports whether either the execution process-group
// leader or one of its remaining group members is still alive.
func executionProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	if syscall.Kill(-pid, 0) == nil {
		return true
	}
	return syscall.Kill(pid, 0) == nil
}

func signalProxyProcess(pid int) error {
	if pid <= 0 {
		return nil
	}
	if err := syscall.Kill(-pid, syscall.SIGTERM); err == nil {
		return nil
	}
	return syscall.Kill(pid, syscall.SIGTERM)
}

func proxyProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	return syscall.Kill(pid, 0) == nil
}

// proxyProcessStartTime reports when pid started by asking ps(1) for the
// elapsed run time and subtracting it from now. ok is false when the lookup
// fails; callers treat an unknown start time as "ownership unproven" and must
// not kill (issue #696084). Resolution is one second.
func proxyProcessStartTime(pid int) (time.Time, bool) {
	if pid <= 0 {
		return time.Time{}, false
	}
	out, err := exec.Command("ps", "-o", "etime=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return time.Time{}, false
	}
	elapsed, err := parseProcessElapsedTime(strings.TrimSpace(string(out)))
	if err != nil {
		return time.Time{}, false
	}
	return time.Now().Add(-elapsed), true
}

// parseProcessElapsedTime parses ps etime output: [[DD-]HH:]MM:SS.
func parseProcessElapsedTime(value string) (time.Duration, error) {
	days := 0
	if dash := strings.IndexByte(value, '-'); dash >= 0 {
		parsed, err := strconv.Atoi(value[:dash])
		if err != nil {
			return 0, fmt.Errorf("parse etime days %q: %w", value, err)
		}
		days = parsed
		value = value[dash+1:]
	}
	fields := strings.Split(value, ":")
	if len(fields) < 2 || len(fields) > 3 {
		return 0, fmt.Errorf("unexpected etime format %q", value)
	}
	nums := make([]int, len(fields))
	for i, field := range fields {
		parsed, err := strconv.Atoi(field)
		if err != nil || parsed < 0 {
			return 0, fmt.Errorf("parse etime field %q: %w", field, err)
		}
		nums[i] = parsed
	}
	hours, minutes, seconds := 0, 0, 0
	switch len(nums) {
	case 3:
		hours, minutes, seconds = nums[0], nums[1], nums[2]
	case 2:
		minutes, seconds = nums[0], nums[1]
	}
	elapsed := time.Duration(days)*24*time.Hour +
		time.Duration(hours)*time.Hour +
		time.Duration(minutes)*time.Minute +
		time.Duration(seconds)*time.Second
	return elapsed, nil
}
