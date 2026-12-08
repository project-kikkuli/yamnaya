package core

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"testing"
)

func TestManagerOperationLockEndsWithItsOwnerProcess(t *testing.T) {
	if path := os.Getenv("YM_MANAGER_LOCK_TEST_DB"); path != "" {
		store, err := OpenStore(path)
		if err != nil {
			t.Fatal(err)
		}
		c := &Core{Store: store}
		unlock, err := c.lockManagerLaunch("mgr1")
		if err != nil || unlock == nil {
			t.Fatalf("child claim: %v", err)
		}
		fmt.Println("manager lock held")
		bufio.NewReader(os.Stdin).ReadByte()
		os.Exit(0)
	}
	w := newOrgWorld(t)
	var path string
	if err := w.core.Store.db.QueryRow(`SELECT file FROM pragma_database_list WHERE name='main'`).Scan(&path); err != nil {
		t.Fatal(err)
	}
	secondStore, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer secondStore.Close()
	other := &Core{Store: secondStore}
	cmd := exec.Command(os.Args[0], "-test.run=^TestManagerOperationLockEndsWithItsOwnerProcess$")
	cmd.Env = append(os.Environ(), "YM_MANAGER_LOCK_TEST_DB="+path)
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	if line, err := bufio.NewReader(out).ReadString('\n'); err != nil || line != "manager lock held\n" {
		t.Fatalf("child readiness %q: %v", line, err)
	}
	for _, c := range []*Core{w.core, other} {
		unlock, err := c.lockManagerLaunch("mgr1")
		if err != nil || unlock != nil {
			if unlock != nil {
				unlock()
			}
			t.Fatalf("another store claimed the live owner's operation: %v", err)
		}
	}
	in.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	unlock, err := other.lockManagerLaunch("mgr1")
	if err != nil || unlock == nil {
		t.Fatalf("exited owner's lock remains held: %v", err)
	}
	unlock()
}
