//go:build windows

package transport

import (
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"unsafe"
)

// The Job Object calls are not in package syscall, and this package is
// standard-library only (depguard: mcp-stdlib-only), so they are bound by
// hand from kernel32 rather than through golang.org/x/sys/windows.
var (
	kernel32                    = syscall.NewLazyDLL("kernel32.dll")
	procCreateJobObjectW        = kernel32.NewProc("CreateJobObjectW")
	procSetInformationJobObject = kernel32.NewProc("SetInformationJobObject")
	procAssignProcessToJobObj   = kernel32.NewProc("AssignProcessToJobObject")
	procTerminateJobObject      = kernel32.NewProc("TerminateJobObject")
)

const (
	jobObjectExtendedLimitInformation = 9      // JOBOBJECTINFOCLASS
	jobObjectLimitKillOnJobClose      = 0x2000 // JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	processSetQuota                   = 0x0100 // PROCESS_SET_QUOTA
	processTerminate                  = 0x0001 // PROCESS_TERMINATE
)

// jobExtendedLimitInformation mirrors
// JOBOBJECT_EXTENDED_LIMIT_INFORMATION; only LimitFlags is set.
type jobExtendedLimitInformation struct {
	BasicLimitInformation struct {
		PerProcessUserTimeLimit int64
		PerJobUserTimeLimit     int64
		LimitFlags              uint32
		MinimumWorkingSetSize   uintptr
		MaximumWorkingSetSize   uintptr
		ActiveProcessLimit      uint32
		Affinity                uintptr
		PriorityClass           uint32
		SchedulingClass         uint32
	}
	IoInfo struct {
		ReadOperationCount  uint64
		WriteOperationCount uint64
		OtherOperationCount uint64
		ReadTransferCount   uint64
		WriteTransferCount  uint64
		OtherTransferCount  uint64
	}
	ProcessMemoryLimit    uintptr
	JobMemoryLimit        uintptr
	PeakProcessMemoryUsed uintptr
	PeakJobMemoryUsed     uintptr
}

// setOwnProcessTree has nothing to set before Start: the Job Object is
// attached to the running process (attachProcessTree).
func setOwnProcessTree(*exec.Cmd) {}

// jobObject is a Job Object holding the child; every process it creates
// joins the job too.
//
// KILL_ON_JOB_CLOSE makes the handle the tree's lifeline: release closes it
// after the reap, killing whatever the child left behind, and so does the
// kernel if this process dies with the handle open — the cleanup a forced
// stop of the parent cannot do on unix.
type jobObject struct{ h syscall.Handle }

// attachProcessTree creates the job and assigns the started child to it.
//
// Assignment happens after Start, so a descendant created in between is
// outside the job. Closing that gap needs CREATE_SUSPENDED and the primary
// thread handle, which os/exec does not expose; the window is the first
// instants of the child's life, before a runtime like node or python could
// spawn anything. A descendant that does slip out is the one escalate's
// read-end close exists for.
//
// Failure direction: any error closes the job and is returned, and launch
// falls back to killing the direct child.
func attachProcessTree(p *os.Process) (procTree, error) {
	r, _, err := procCreateJobObjectW.Call(0, 0)
	if r == 0 {
		return nil, fmt.Errorf("CreateJobObject: %w", err)
	}
	job := syscall.Handle(r)
	var info jobExtendedLimitInformation
	info.BasicLimitInformation.LimitFlags = jobObjectLimitKillOnJobClose
	r, _, err = procSetInformationJobObject.Call(uintptr(job), jobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), unsafe.Sizeof(info))
	if r == 0 {
		_ = syscall.CloseHandle(job)
		return nil, fmt.Errorf("SetInformationJobObject: %w", err)
	}
	// The pid cannot have been reused: the child is not reaped yet, and
	// os.Process holds a handle to it until it is.
	ph, err := syscall.OpenProcess(processSetQuota|processTerminate, false, uint32(p.Pid))
	if err != nil {
		_ = syscall.CloseHandle(job)
		return nil, fmt.Errorf("OpenProcess: %w", err)
	}
	defer func() { _ = syscall.CloseHandle(ph) }()
	r, _, err = procAssignProcessToJobObj.Call(uintptr(job), uintptr(ph))
	if r == 0 {
		_ = syscall.CloseHandle(job)
		return nil, fmt.Errorf("AssignProcessToJobObject: %w", err)
	}
	return jobObject{job}, nil
}

// terminate: Windows has no polite signal a console-less child can receive
// (docs/status/windows.md), so escalate goes straight to kill.
func (jobObject) terminate() error { return errNoPoliteStop }

// kill terminates every process in the job. 1 rather than 0 as the exit
// code: 0 would claim a clean exit to anything that reads it.
func (j jobObject) kill() error {
	if r, _, err := procTerminateJobObject.Call(uintptr(j.h), 1); r == 0 {
		return fmt.Errorf("TerminateJobObject: %w", err)
	}
	return nil
}

// sweep does nothing here: the job handle, not a pid, names the tree, so
// there is no reuse to race, and release terminates what is left when it
// closes the handle.
func (jobObject) sweep() {}

func (j jobObject) release() { _ = syscall.CloseHandle(j.h) }
