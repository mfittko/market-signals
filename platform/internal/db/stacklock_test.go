package db_test

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
)

// stackLockChildEnv makes the test binary act as the crashing lock holder.
const stackLockChildEnv = "MS_STACKLOCK_CHILD_PATH"

func TestSQLiteStackLockRefusesASecondHolder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "stack.db")
	release, err := db.LockStack(path, "127.0.0.1:9001")
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.LockStack(path, "127.0.0.1:9002")
	if err == nil {
		t.Fatal("second LockStack succeeded")
	}
	for _, want := range []string{fmt.Sprintf("pid %d", os.Getpid()), "address 127.0.0.1:9001", "started "} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q does not name %q", err, want)
		}
	}
	release()

	release, err = db.LockStack(path, "127.0.0.1:9003")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	note, err := os.ReadFile(path + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(note), fmt.Sprintf("pid %d, address 127.0.0.1:9003, started ", os.Getpid())) {
		t.Fatalf("lock file = %q", note)
	}
}

func TestSQLiteStackLockSaysWhenTheHolderNoteIsMissing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "stack.db")
	f, err := os.Create(path + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	if _, err := db.LockStack(path, "second"); err == nil || !strings.Contains(err.Error(), "holder note not yet written") {
		t.Fatalf("err = %v", err)
	}
}

func TestSQLiteStackLockRefusesASymlinkedLockFile(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "keep.txt")
	if err := os.WriteFile(target, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "stack.db")
	if err := os.Symlink(target, path+".lock"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.LockStack(path, "x"); err == nil {
		t.Fatal("LockStack followed the symlink")
	}
	if got, _ := os.ReadFile(target); string(got) != "keep" {
		t.Fatalf("symlink target = %q, want it untouched", got)
	}
}

func TestSQLiteStackLockRefusesASecondHolderThroughASymlinkedDatabase(t *testing.T) {
	dbFile := filepath.Join(t.TempDir(), "live.db")
	if err := os.WriteFile(dbFile, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "x.db")
	if err := os.Symlink(dbFile, link); err != nil {
		t.Fatal(err)
	}
	release, err := db.LockStack(dbFile, "first")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	_, err = db.LockStack(link, "second")
	if err == nil {
		t.Fatal("LockStack through the symlink succeeded while the real path is held")
	}
	for _, want := range []string{link, fmt.Sprintf("pid %d", os.Getpid())} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q does not name %q", err, want)
		}
	}
}

func TestSQLiteStackLockRefusesADanglingSymlinkedDatabase(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(dir, "x.db")
	if err := os.Symlink(filepath.Join(dir, "live.db"), link); err != nil {
		t.Fatal(err)
	}
	_, err := db.LockStack(link, "first")
	if err == nil || !strings.Contains(err.Error(), link) {
		t.Fatalf("err = %v, want a resolve error that names %s", err, link)
	}
	if _, statErr := os.Lstat(link + ".lock"); !os.IsNotExist(statErr) {
		t.Fatalf("lock file next to the link: %v", statErr)
	}
}

func TestSQLiteStackLockRecoversAfterACrash(t *testing.T) {
	if path := os.Getenv(stackLockChildEnv); path != "" {
		release, err := db.LockStack(path, "child")
		if err != nil {
			fmt.Println(err)
			os.Exit(1)
		}
		fmt.Println("ready")
		time.Sleep(time.Minute) // the parent kills this process
		release()
		os.Exit(1)
	}
	path := filepath.Join(t.TempDir(), "stack.db")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSQLiteStackLockRecoversAfterACrash$")
	child.Env = append(os.Environ(), stackLockChildEnv+"="+path)
	out, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(out).ReadString('\n')
	if line != "ready\n" {
		t.Fatalf("child said %q (%v)", line, err)
	}
	if _, err := db.LockStack(path, "parent"); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("pid %d", child.Process.Pid)) {
		t.Fatalf("LockStack while the child holds it: err = %v", err)
	}
	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = child.Wait()
	release, err := db.LockStack(path, "parent")
	if err != nil {
		t.Fatalf("LockStack after the holder was killed: %v", err)
	}
	release()
}
