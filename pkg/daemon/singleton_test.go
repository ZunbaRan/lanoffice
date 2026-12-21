package daemon

import (
	"errors"
	"testing"
)

func TestSingletonLockPreventsSecondDaemon(t *testing.T) {
	t.Setenv("LANOFFICE_HOME", t.TempDir())

	lock1, _, err := Acquire()
	if err != nil {
		t.Fatalf("first Acquire failed: %v", err)
	}
	if err := WriteInfo(Info{PID: 99999, Port: 7890, LocalURL: "http://127.0.0.1:7890", LANURL: "http://192.168.1.5:7890"}); err != nil {
		t.Fatalf("WriteInfo: %v", err)
	}

	// Second acquire MUST fail with ErrAlreadyRunning and return existing Info
	lock2, existing, err := Acquire()
	if !errors.Is(err, ErrAlreadyRunning) || lock2 != nil {
		t.Fatalf("expected ErrAlreadyRunning, got lock=%v err=%v", lock2, err)
	}
	if existing == nil || existing.Port != 7890 {
		t.Fatalf("expected existing Info with port 7890, got %+v", existing)
	}

	// After release, re-acquire MUST succeed
	lock1.Release()
	lock3, _, err := Acquire()
	if err != nil {
		t.Fatalf("Acquire after Release failed: %v", err)
	}
	lock3.Release()
}
