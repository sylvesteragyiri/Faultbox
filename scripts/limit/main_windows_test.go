package main

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The test binary also plays the server and the program run against it.
func TestMain(m *testing.M) {
	switch os.Getenv("LIMIT_TEST_ROLE") {
	case "":
		os.Exit(m.Run())
	case "hungry": // more memory than the limit allows
		time.Sleep(time.Second)
		b := make([]byte, 200<<20)
		for i := 0; i < len(b); i += 4096 {
			b[i] = 1
		}
		fmt.Println("survived", len(b))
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
	_, log, err := limited(t, "hungry")
	if !errors.Is(err, errServerDied) || strings.Contains(log, "survived") {
		t.Fatalf("a server over its limit kept running: %v\n%s", err, log)
	}
}

func TestRefusesBadArguments(t *testing.T) {
	for _, args := range [][]string{nil, {"server.exe"}, {"-ready", "http://x", "server.exe", "--"}, {"server.exe", "--", "load.exe"}, {"-mem", "-1", "-ready", "http://x", "a", "--", "b"}} {
		if err := run(args, &strings.Builder{}); err == nil {
			t.Errorf("%v was accepted", args)
		}
	}
}
