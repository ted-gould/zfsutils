package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// The shim must record the command's exit status and exit with it.
func TestShimRecordsExitStatus(t *testing.T) {
	const shim = `"$@"; rc=$?; echo "$rc" > "$HOST_RUN_STATUS"; exit "$rc"`
	status := filepath.Join(t.TempDir(), "status")
	cmd := exec.Command("/bin/sh", "-c", shim, "sh", "/bin/sh", "-c", "echo 'has spaces' ; exit 3")
	cmd.Env = append(os.Environ(), "HOST_RUN_STATUS="+status)
	out, err := cmd.Output()
	if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 3 {
		t.Fatalf("shim exit = %v, want 3", err)
	}
	if strings.TrimSpace(string(out)) != "has spaces" {
		t.Fatalf("output = %q", out)
	}
	code, err := exitStatus(status, "failed", 0, "u.service")
	if code != 3 || err != nil {
		t.Fatalf("exitStatus = %d, %v; want 3, nil", code, err)
	}
}

func TestExitStatusWithoutFile(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")
	if code, err := exitStatus(missing, "done", 0, "u.service"); code != 0 || err != nil {
		t.Errorf("done: got %d, %v", code, err)
	}
	if code, err := exitStatus(missing, "failed", 0, "u.service"); code != 1 || err == nil {
		t.Errorf("failed: got %d, %v", code, err)
	}
	if code, _ := exitStatus(missing, "failed", syscall.SIGINT, "u.service"); code != 130 {
		t.Errorf("interrupted: got %d, want 130", code)
	}
}
