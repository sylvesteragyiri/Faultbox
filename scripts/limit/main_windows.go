// Command limit runs a server with a hard memory and CPU limit while another
// program puts load on it, for machines that can't run the container. It uses
// a Windows job object, which enforces both limits on the real binary.
//
//	limit -mem 128 -cpu 0.5 -ready http://127.0.0.1:18090/ready -log server.log faultbox.exe -- load.exe run ...
//
// It waits until the server answers at -ready, runs the second program, stops
// the server as Ctrl+Break would, and prints the memory it used. The exit code
// is 1 if the second program failed, and 2 if the server didn't survive.
//
// Memory is counted as the container counts it: the pages the server has
// used, not what it has reserved. Windows would charge reserved memory
// against a job's limit from the start, such as the 32 MB buffer in Go's
// FIPS 140 code that is never used unless FIPS mode is on. So the job only
// caps reserved memory, at commitHeadroom times the limit, and the pages in
// use are watched instead: past the limit the server is stopped, as the
// container's out-of-memory killer would. Windows hands out CPU time in other
// slices than Linux, so short delays still differ.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"syscall"
	"time"
	"unsafe"
)

var (
	kernel32              = syscall.NewLazyDLL("kernel32.dll")
	createJobObject       = kernel32.NewProc("CreateJobObjectW")
	assignProcess         = kernel32.NewProc("AssignProcessToJobObject")
	setJobInformation     = kernel32.NewProc("SetInformationJobObject")
	queryJobInformation   = kernel32.NewProc("QueryInformationJobObject")
	openProcess           = kernel32.NewProc("OpenProcess")
	processMemoryInfo     = kernel32.NewProc("K32GetProcessMemoryInfo")
	generateConsoleCtrl   = kernel32.NewProc("GenerateConsoleCtrlEvent")
	setThreadExecution    = kernel32.NewProc("SetThreadExecutionState")
	errUsage              = errors.New("usage: limit [flags] SERVER [args] -- PROGRAM [args]")
	errServerDied         = errors.New("the server stopped answering; see its log")
	createNewProcessGroup = uint32(0x200)
)

// Names and layouts from winnt.h.
const (
	jobAccounting  = 1
	jobExtended    = 9
	jobCPURate     = 15
	limitJobMemory = 0x200
	limitKillClose = 0x2000
	cpuRateHardCap = 1 | 4 // enabled, never over it
	accessForJob   = 0x0001 | 0x0100
	accessForInfo  = 0x1000 | 0x0010 // query limited information, read memory
	ctrlBreak      = 1
	stayAwake      = 0x80000001 // continuous, system required
)

type basicLimits struct {
	perProcessTime, perJobTime int64
	flags                      uint32
	minWorkingSet              uintptr
	maxWorkingSet              uintptr
	activeProcesses            uint32
	affinity                   uintptr
	priority, scheduling       uint32
}

type extendedLimits struct {
	basic                            basicLimits
	io                               [6]uint64
	processMemory, jobMemory         uintptr
	peakProcessMemory, peakJobMemory uintptr
}

type cpuRate struct{ flags, rate uint32 }

// memoryCounters is PROCESS_MEMORY_COUNTERS_EX2 (Windows 10 1809 and later).
type memoryCounters struct {
	cb, pageFaults                  uint32
	peakWorkingSet, workingSet      uintptr
	peakPagedPool, pagedPool        uintptr
	peakNonPagedPool, nonPagedPool  uintptr
	pagefile, peakPagefile, private uintptr
	privateWorkingSet               uintptr
	sharedCommit                    uint64
}

// commitHeadroom is how much more memory than the limit the server may
// reserve. It only stops a runaway between two looks at the pages in use.
const commitHeadroom = 4

// memoryPoll is how often the pages in use are looked at. Memory grows over
// seconds in a burst, so a spike between two looks is rare and brief.
const memoryPoll = 50 * time.Millisecond

type accounting struct {
	user, kernel, periodUser, periodKernel int64
	faults, total, active, terminated      uint32
}

// call runs a Windows function that returns 0 when it fails.
func call(p *syscall.LazyProc, args ...uintptr) (uintptr, error) {
	r, _, err := p.Call(args...)
	if r == 0 {
		return 0, fmt.Errorf("%s: %w", p.Name, err)
	}
	return r, nil
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "limit:", err)
		if errors.Is(err, errServerDied) {
			os.Exit(2)
		}
		os.Exit(1)
	}
}

func run(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("limit", flag.ContinueOnError)
	mem := fs.Int("mem", 128, "memory limit in MB; 0 for none")
	cpu := fs.Float64("cpu", 0.5, "CPU limit in cores; 0 for none")
	ready := fs.String("ready", "", "URL that answers 200 once the server is up")
	logPath := fs.String("log", "server.log", "file for the server's output")
	if err := fs.Parse(args); err != nil {
		return err
	}
	split := slices.Index(fs.Args(), "--")
	if split < 1 || split == fs.NArg()-1 || *mem < 0 || *cpu < 0 || *cpu > float64(runtime.NumCPU()) || *ready == "" {
		return errUsage
	}
	server, program := fs.Args()[:split], fs.Args()[split+1:]

	// Keep the machine awake while this runs. Windows forgets it on exit.
	runtime.LockOSThread()
	_, _ = call(setThreadExecution, stayAwake)

	job, err := newJob(*mem, *cpu)
	if err != nil {
		return err
	}
	log, err := os.Create(*logPath)
	if err != nil {
		return err
	}
	defer func() { _ = log.Close() }()
	srv := exec.CommandContext(context.Background(), server[0], server[1:]...) //nolint:gosec // G204: running its arguments is the point
	srv.Stdout, srv.Stderr = log, log
	// Its own group, so that Ctrl+Break reaches the server alone.
	srv.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNewProcessGroup}
	if err := srv.Start(); err != nil {
		return err
	}
	stopped := make(chan error, 1)
	if err := assign(job, srv.Process.Pid); err != nil {
		_ = srv.Process.Kill()
		return err
	}
	memory, err := watchMemory(srv.Process.Pid, uint64(*mem)<<20, func() { _ = srv.Process.Kill() }) //nolint:gosec // G115: checked not negative above
	if err != nil {
		_ = srv.Process.Kill()
		return err
	}
	go func() { stopped <- srv.Wait() }()
	if err := waitReady(*ready, stopped, 2*time.Minute); err != nil {
		_ = srv.Process.Kill()
		return err
	}
	_, _ = fmt.Fprintf(out, "server limited to %d MB and %g cores\n", *mem, *cpu)

	disk := watchDisk(*logPath + ".disk")
	started, before := time.Now(), usage(job)
	prog := exec.CommandContext(context.Background(), program[0], program[1:]...) //nolint:gosec // G204: as above
	prog.Stdout, prog.Stderr = out, os.Stderr
	runErr := prog.Run()
	after := usage(job)
	stalls, longest := disk()
	select {
	case err := <-stopped:
		stopped <- err // for the check below
	default:
	}
	var limits extendedLimits
	_, _ = call(queryJobInformation, job, jobExtended, uintptr(unsafe.Pointer(&limits)), unsafe.Sizeof(limits), 0) //nolint:gosec // G103: Windows API
	peak, killed := memory()
	_, _ = fmt.Fprintf(out, "server used at most %.0f MB of memory (Windows reserved up to %.0f MB) and %.2f cores on average\n",
		float64(peak)/(1<<20), float64(limits.peakJobMemory)/(1<<20), (after-before).Seconds()/time.Since(started).Seconds())
	if killed {
		_, _ = fmt.Fprintf(out, "the server went over %d MB and was stopped, as the container's memory limit would stop it\n", *mem)
	}
	_, _ = fmt.Fprintf(out, "this PC's disk stalled %d times for longer than %s; its slowest write took %s\n", stalls, stall, longest.Round(time.Millisecond))

	// A server that ran out of memory can hang instead of exiting.
	if err := waitReady(*ready, stopped, 10*time.Second); err != nil {
		_ = srv.Process.Kill()
		return errServerDied
	}
	_, _ = call(generateConsoleCtrl, ctrlBreak, uintptr(srv.Process.Pid)) //nolint:gosec // G115: a PID is never negative
	select {
	case err := <-stopped:
		if err != nil {
			return fmt.Errorf("the server didn't shut down cleanly: %w", err)
		}
	case <-time.After(30 * time.Second):
		_ = srv.Process.Kill()
		return errors.New("the server didn't shut down within 30 seconds")
	}
	if runErr != nil {
		return fmt.Errorf("%s: %w", program[0], runErr)
	}
	return nil
}

func newJob(memMB int, cores float64) (uintptr, error) {
	job, err := call(createJobObject, 0, 0)
	if err != nil {
		return 0, err
	}
	var l extendedLimits
	l.basic.flags = limitKillClose
	if memMB > 0 {
		l.basic.flags |= limitJobMemory
		l.jobMemory = uintptr(memMB*commitHeadroom) << 20
	}
	if _, err := call(setJobInformation, job, jobExtended, uintptr(unsafe.Pointer(&l)), unsafe.Sizeof(l)); err != nil { //nolint:gosec // G103: Windows API
		return 0, err
	}
	if cores > 0 {
		// In hundredths of a percent of all the machine's CPUs.
		c := cpuRate{cpuRateHardCap, uint32(max(1, math.Round(cores/float64(runtime.NumCPU())*10_000)))}
		if _, err := call(setJobInformation, job, jobCPURate, uintptr(unsafe.Pointer(&c)), unsafe.Sizeof(c)); err != nil { //nolint:gosec // G103: Windows API
			return 0, err
		}
	}
	return job, nil
}

func assign(job uintptr, pid int) error {
	h, err := call(openProcess, accessForJob, 0, uintptr(pid)) //nolint:gosec // G115: a PID is never negative
	if err != nil {
		return err
	}
	defer func() { _ = syscall.CloseHandle(syscall.Handle(h)) }()
	_, err = call(assignProcess, job, h)
	return err
}

// watchMemory looks at the pages the process uses, as the container counts
// them, and calls kill when they pass limit (0 for none). The returned
// function stops watching and reports the most it saw, and whether kill was
// called.
func watchMemory(pid int, limit uint64, kill func()) (func() (peak uint64, killed bool), error) {
	h, err := call(openProcess, accessForInfo, 0, uintptr(pid)) //nolint:gosec // G115: a PID is never negative
	if err != nil {
		return nil, err
	}
	if _, err := privateWorkingSet(h); err != nil {
		_ = syscall.CloseHandle(syscall.Handle(h))
		return nil, err
	}
	quit, done := make(chan struct{}), make(chan struct{})
	var peak uint64
	var killed bool
	go func() {
		defer close(done)
		defer func() { _ = syscall.CloseHandle(syscall.Handle(h)) }()
		for {
			if used, err := privateWorkingSet(h); err == nil {
				peak = max(peak, used)
				if limit > 0 && used > limit && !killed {
					killed = true
					kill()
				}
			}
			select {
			case <-quit:
				return
			case <-time.After(memoryPoll):
			}
		}
	}()
	return func() (uint64, bool) {
		close(quit)
		<-done
		return peak, killed
	}, nil
}

// privateWorkingSet is the memory only the process uses that is in RAM: what
// Linux counts as its anonymous resident memory.
func privateWorkingSet(process uintptr) (uint64, error) {
	var c memoryCounters
	c.cb = uint32(unsafe.Sizeof(c))
	if _, err := call(processMemoryInfo, process, uintptr(unsafe.Pointer(&c)), uintptr(c.cb)); err != nil { //nolint:gosec // G103: Windows API
		return 0, err
	}
	return uint64(c.privateWorkingSet), nil
}

// usage is the CPU time the job has used.
func usage(job uintptr) time.Duration {
	var a accounting
	_, _ = call(queryJobInformation, job, jobAccounting, uintptr(unsafe.Pointer(&a)), unsafe.Sizeof(a), 0) //nolint:gosec // G103: Windows API
	return time.Duration(a.user+a.kernel) * 100
}

// stall is how long a small write has to take to count as the disk's fault.
const stall = 300 * time.Millisecond

// watchDisk times a small flushed write five times a second, next to the
// server's own. When the server was slow and these were too, the disk or the
// machine was the cause. The returned function stops it.
func watchDisk(path string) func() (stalls int, longest time.Duration) {
	quit, done := make(chan struct{}), make(chan struct{})
	var stalls int
	var longest time.Duration
	go func() {
		defer close(done)
		f, err := os.Create(path) //nolint:gosec // G304: next to the operator's own log
		if err != nil {
			return
		}
		defer func() {
			_ = f.Close()
			_ = os.Remove(path)
		}()
		block := make([]byte, 4096)
		for {
			started := time.Now()
			_, _ = f.WriteAt(block, 0)
			_ = f.Sync()
			took := time.Since(started)
			longest = max(longest, took)
			if took > stall {
				stalls++
			}
			select {
			case <-quit:
				return
			case <-time.After(200 * time.Millisecond):
			}
		}
	}()
	return func() (int, time.Duration) {
		close(quit)
		<-done
		return stalls, longest
	}
}

func waitReady(url string, stopped chan error, patience time.Duration) error {
	client := &http.Client{Timeout: 2 * time.Second}
	for deadline := time.Now().Add(patience); time.Now().Before(deadline); {
		select {
		case err := <-stopped:
			return fmt.Errorf("the server didn't start; see its log: %w", errors.Join(err, errServerDied))
		case <-time.After(500 * time.Millisecond):
		}
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req) //nolint:gosec // G704: the URL is the operator's own flag
		if err != nil {
			continue
		}
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			return nil
		}
	}
	return fmt.Errorf("the server wasn't ready after %s", patience)
}
