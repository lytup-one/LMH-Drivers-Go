package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCPUSerial(t *testing.T) {
	dir := t.TempDir()
	write := func(name, s string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	// Tail of /proc/cpuinfo on the LMH (CM5).
	pi := write("pi", "processor\t: 3\nBogoMIPS\t: 108.00\n\nRevision\t: d04190\nSerial\t\t: d9400cf23b58ae43\nModel\t\t: Raspberry Pi Compute Module 5 Rev 1.0\n")
	if got, err := cpuSerial(pi); err != nil || got != "d9400cf23b58ae43" {
		t.Errorf("cpuSerial = %q, %v", got, err)
	}
	for name, s := range map[string]string{
		"x86":   "processor\t: 0\nmodel name\t: AMD Ryzen\n",
		"zeros": "Serial\t\t: 0000000000000000\n",
	} {
		if got, err := cpuSerial(write(name, s)); err == nil {
			t.Errorf("%s: got %q, want an error", name, got)
		}
	}
}

func TestAgentCommand(t *testing.T) {
	r := agentCommand([]byte("ping\n"))
	if r["cmd"] != "ping" || r["ok"] != true || r["request_id"] != nil {
		t.Errorf("plain ping: %v", r)
	}
	r = agentCommand([]byte(`{"cmd":"ping","request_id":"r1"}`))
	if r["ok"] != true || r["request_id"] != "r1" {
		t.Errorf("json ping: %v", r)
	}
	r = agentCommand([]byte(`{"cmd":"reboot"}`))
	if r["ok"] != false || r["error"] != "unknown command" {
		t.Errorf("unknown: %v", r)
	}
}
