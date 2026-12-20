package main

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The test binary also plays the server and the program run against it.
func TestMain(m *testing.M) {
	switch os.Getenv("LIMIT_TEST_ROLE") {
	case "":
		os.Exit(m.Run())
	case "hungry": // uses more memory than the limit allows, over a second
		time.Sleep(time.Second)
		b := make([]byte, 200<<20)
		for i := 0; i < len(b); i += 4096 {
			b[i] = 1
			if i%(4<<20) == 0 {
				time.Sleep(20 * time.Millisecond)
			}
		}
		fmt.Println("survived", len(b))
	case "reserved": // reserves more than the limit but never uses it
		const memCommitReserve, pageReadWrite = 0x1000 | 0x2000, 0x04
		if _, err := call(syscall.NewLazyDLL("kernel32.dll").NewProc("VirtualAlloc"), 0, 200<<20, memCommitReserve, pageReadWrite); err != nil {
			fmt.Println(err)
			os.Exit(3)
		}
	}
	if len(os.Args) > 1 && os.Args[1] == "program" {
		time.Sleep(2 * time.Second)
		fmt.Println("load done")
		return
	}
	c := make(chan os.Signal, 1)
	signal.Notify(c, os.Interrupt)
	<-c
	fmt.Println("clean shutdown")
}

func limited(t *testing.T, role string) (out, log string, err error) {
	t.Helper()
	up := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer up.Close()
	t.Setenv("LIMIT_TEST_ROLE", role)
	path := filepath.Join(t.TempDir(), "server.log")
	var sb strings.Builder
	err = run([]string{"-mem", "64", "-cpu", "0.5", "-ready", up.URL, "-log", path, os.Args[0], "server", "--", os.Args[0], "program"}, &sb)
	b, _ := os.ReadFile(path) //nolint:gosec // G304: a test's own file
	return sb.String(), string(b), err
}

func TestRunsTheProgramAndStopsTheServer(t *testing.T) {
	out, log, err := limited(t, "quiet")
	if err != nil {
		t.Fatalf("%v\n%s%s", err, out, log)
	}
	if !strings.Contains(out, "load done") || !strings.Contains(out, "server used at most") || !strings.Contains(out, "disk stalled") {
		t.Errorf("output: %s", out)
	}
	if !strings.Contains(log, "clean shutdown") {
		t.Errorf("server log: %s", log)
	}
}

func TestMemoryLimitIsEnforced(t *testing.T) {
	out, log, err := limited(t, "hungry")
	if !errors.Is(err, errServerDied) || strings.Contains(log, "survived") || !strings.Contains(out, "went over 64 MB and was stopped") {
		t.Fatalf("a server over its limit kept running: %v\n%s%s", err, out, log)
	}
}

// Memory that is reserved but never used doesn't count, as in the container.
// Go reserves 32 MB this way for its FIPS 140 code, which Windows would charge
// from the start.
func TestReservedMemoryIsNotCounted(t *testing.T) {
	out, log, err := limited(t, "reserved")
	if err != nil {
		t.Fatalf("a server within its limit was stopped: %v\n%s%s", err, out, log)
	}
	used := regexp.MustCompile(`used at most (\d+) MB of memory \(Windows reserved up to (\d+) MB\)`).FindStringSubmatch(out)
	if used == nil {
		t.Fatalf("output: %s", out)
	}
	if inUse, _ := strconv.Atoi(used[1]); inUse > 64 {
		t.Errorf("%s MB counted as in use", used[1])
	}
	if reserved, _ := strconv.Atoi(used[2]); reserved < 200 {
		t.Errorf("only %s MB reserved: the test didn't reserve its 200 MB", used[2])
	}
}

func TestRefusesBadArguments(t *testing.T) {
	for _, args := range [][]string{nil, {"server.exe"}, {"-ready", "http://x", "server.exe", "--"}, {"server.exe", "--", "load.exe"}, {"-mem", "-1", "-ready", "http://x", "a", "--", "b"}} {
		if err := run(args, &strings.Builder{}); err == nil {
			t.Errorf("%v was accepted", args)
		}
	}
}
