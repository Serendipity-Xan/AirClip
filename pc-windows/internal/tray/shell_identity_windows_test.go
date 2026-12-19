//go:build windows

package tray

import (
	"errors"
	"testing"
)

func TestShellIdentityFastPath(t *testing.T) {
	// Nil dependencies also assert these cases make no process queries.
	for _, class := range []string{"Progman", "WorkerW", "CabinetWClass", "ExploreWClass"} {
		if !checkShellPID(class, 42, 42, nil, nil) {
			t.Errorf("rejected shell class %q", class)
		}
		if checkShellPID(class, 0, 0, nil, nil) || checkShellPID(class, 0, 42, nil, nil) || checkShellPID(class, 7, 0, nil, nil) {
			t.Errorf("accepted zero PID for %q", class)
		}
	}
	for _, class := range []string{"Progman", "WorkerW", "Notepad", "", "cabinetwclass"} {
		if checkShellPID(class, 7, 42, nil, nil) {
			t.Errorf("accepted separate process for %q", class)
		}
	}
	if checkShellPID("Notepad", 42, 42, nil, nil) {
		t.Error("accepted unrelated class in shell process")
	}
}

func TestShellIdentitySeparateExplorer(t *testing.T) {
	systemDir := func() (string, error) { return `D:\WinNT`, nil }
	shell := shellProcessIdentity{`D:\WinNT\explorer.exe`, "S-1-5-21-1001", 3}
	folder := shellProcessIdentity{`d:\WINNT\EXPLORER.EXE`, shell.userSID, shell.session}
	processes := map[uint32]shellProcessIdentity{42: shell, 7: folder}
	lookup := func(pid uint32) (shellProcessIdentity, bool) {
		p, ok := processes[pid]
		return p, ok
	}
	for _, class := range []string{"CabinetWClass", "ExploreWClass"} {
		if !checkShellPID(class, 7, 42, systemDir, lookup) {
			t.Errorf("rejected genuine separate %q", class)
		}
	}
	for _, bad := range []shellProcessIdentity{
		{`C:\Windows\explorer.exe`, shell.userSID, 3},
		{`D:\WinNT\other.exe`, shell.userSID, 3},
		{`D:\WinNT\sub\..\explorer.exe`, shell.userSID, 3},
		{`\\server\share\explorer.exe`, shell.userSID, 3},
		{`explorer.exe`, shell.userSID, 3},
		{shell.image, "S-1-5-21-1002", 3},
		{shell.image, shell.userSID, 4},
	} {
		processes[7] = bad
		if checkShellPID("CabinetWClass", 7, 42, systemDir, lookup) {
			t.Errorf("accepted mismatched process %+v", bad)
		}
	}
	processes[7] = folder
	delete(processes, 42)
	if checkShellPID("CabinetWClass", 7, 42, systemDir, lookup) || checkShellPID("ExploreWClass", 42, 7, systemDir, lookup) {
		t.Error("accepted inaccessible process")
	}
	for _, bad := range []shellProcessIdentity{
		{`D:\Apps\explorer.exe`, shell.userSID, 3},
		{shell.image, "", 3},
		{shell.image, shell.userSID, 0},
	} {
		processes[7], processes[42] = bad, bad
		if checkShellPID("CabinetWClass", 7, 42, systemDir, lookup) {
			t.Errorf("accepted two equally untrusted processes %+v", bad)
		}
	}
}

func TestShellIdentityMissingSystemDirectory(t *testing.T) {
	for _, dir := range []func() (string, error){
		func() (string, error) { return `C:\Windows`, errors.New("query failed") },
		func() (string, error) { return "", nil },
		func() (string, error) { return `Windows`, nil },
		func() (string, error) { return `\\server\share`, nil },
	} {
		if checkShellPID("ExploreWClass", 7, 42, dir, nil) {
			t.Error("accepted an unverified Windows directory")
		}
	}
}
