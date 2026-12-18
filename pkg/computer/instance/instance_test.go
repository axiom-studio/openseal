package instance

import (
	"errors"
	"os"
	"os/exec"
	"testing"
)

// The lock is per process (flock, LockFileEx), so a second copy is a child
// process that tries it while this one holds it.
func TestSecondCopyIsRefused(t *testing.T) {
	dir := os.Getenv("INSTANCE_TEST_DIR")
	if dir != "" {
		if _, err := TryAcquire(dir); !errors.Is(err, ErrRunning) {
			os.Exit(3)
		}
		os.Exit(0)
	}
	dir = t.TempDir()
	lock, err := TryAcquire(dir)
	if err != nil {
		t.Fatal(err)
	}
	child := exec.Command(os.Args[0], "-test.run=^TestSecondCopyIsRefused$")
	child.Env = append(os.Environ(), "INSTANCE_TEST_DIR="+dir)
	if err := child.Run(); err != nil {
		t.Fatalf("the second copy took the lock: %v", err)
	}
	if err := lock.Release(); err != nil {
		t.Fatal(err)
	}
	again, err := TryAcquire(dir)
	if err != nil {
		t.Fatalf("the lock was not let go: %v", err)
	}
	again.Release()
}
