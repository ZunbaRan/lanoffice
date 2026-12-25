package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Info is persisted to ~/.lanoffice/daemon.json by the single running LanOffice server.
type Info struct {
	PID          int    `json:"pid"`
	Port         int    `json:"port"`
	HTTPSPort    int    `json:"https_port,omitempty"`
	LocalURL     string `json:"local_url"`
	LANURL       string `json:"lan_url"`
	HTTPSLANURL  string `json:"https_lan_url,omitempty"`
	WorkspaceDir string `json:"workspace_dir"`
	Version      string `json:"version"`
	StartedAtMs  int64  `json:"started_at_ms"`
}

// HomeDir returns the host-level LanOffice state directory (~/.lanoffice by default,
// or LANOFFICE_HOME when overridden).
func HomeDir() string {
	if env := strings.TrimSpace(os.Getenv("LANOFFICE_HOME")); env != "" {
		if abs, err := filepath.Abs(env); err == nil {
			return abs
		}
		return env
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".lanoffice")
	}
	return ".lanoffice"
}

// DefaultHubDir returns the host-level singleton Hub metadata directory (~/.lanoffice/hub).
func DefaultHubDir() string {
	return filepath.Join(HomeDir(), "hub")
}

func LockPath() string { return filepath.Join(HomeDir(), "daemon.lock") }
func InfoPath() string { return filepath.Join(HomeDir(), "daemon.json") }

// Lock holds an OS-level exclusive advisory flock preventing duplicate LanOffice daemons.
type Lock struct {
	file *os.File
}

// Acquire attempts a non-blocking exclusive OS lock on ~/.lanoffice/daemon.lock.
// If another live LanOffice daemon already holds the lock, it returns (nil, existingInfo, ErrAlreadyRunning).
var ErrAlreadyRunning = errors.New("lanoffice daemon is already running")

func Acquire() (*Lock, *Info, error) {
	if err := os.MkdirAll(HomeDir(), 0o755); err != nil {
		return nil, nil, err
	}
	f, err := os.OpenFile(LockPath(), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		info, _ := ReadInfo()
		return nil, info, ErrAlreadyRunning
	}
	return &Lock{file: f}, nil, nil
}

// Release frees the exclusive flock and removes daemon.json if it still belongs to this PID.
func (l *Lock) Release() {
	if l == nil || l.file == nil {
		return
	}
	if info, err := ReadInfo(); err == nil && info.PID == os.Getpid() {
		_ = os.Remove(InfoPath())
	}
	_ = syscall.Flock(int(l.file.Fd()), syscall.LOCK_UN)
	_ = l.file.Close()
	l.file = nil
}

// WriteInfo atomically writes the active daemon manifest to ~/.lanoffice/daemon.json.
func WriteInfo(info Info) error {
	if err := os.MkdirAll(HomeDir(), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return err
	}
	tmp := InfoPath() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, InfoPath())
}

// ReadInfo loads ~/.lanoffice/daemon.json if present.
func ReadInfo() (*Info, error) {
	raw, err := os.ReadFile(InfoPath())
	if err != nil {
		return nil, err
	}
	var info Info
	if err := json.Unmarshal(raw, &info); err != nil {
		return nil, err
	}
	return &info, nil
}

// CheckRunning returns the active daemon Info if ~/.lanoffice/daemon.json points to a healthy live server.
func CheckRunning() (*Info, bool) {
	info, err := ReadInfo()
	if err != nil || info == nil || info.LocalURL == "" {
		return nil, false
	}
	c := &http.Client{Timeout: 800 * time.Millisecond}
	resp, err := c.Get(strings.TrimRight(info.LocalURL, "/") + "/api/v1/status")
	if err != nil {
		return info, false
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return info, false
	}
	return info, true
}

// DiscoverServerURL returns the running singleton's local URL when explicitServer is empty,
// falling back to http://127.0.0.1:7890.
func DiscoverServerURL(explicitServer string) string {
	if s := strings.TrimSpace(explicitServer); s != "" {
		return strings.TrimRight(s, "/")
	}
	if info, ok := CheckRunning(); ok && info.LocalURL != "" {
		return strings.TrimRight(info.LocalURL, "/")
	}
	if info, err := ReadInfo(); err == nil && info != nil && info.LocalURL != "" {
		return strings.TrimRight(info.LocalURL, "/")
	}
	return "http://127.0.0.1:7890"
}

// StopRunning sends SIGTERM to the active singleton daemon and waits briefly for clean exit.
func StopRunning() (*Info, error) {
	info, ok := CheckRunning()
	if !ok {
		if info != nil && info.PID > 0 {
			// Stale manifest: clean up
			_ = os.Remove(InfoPath())
		}
		return nil, errors.New("no running lanoffice daemon found")
	}
	proc, err := os.FindProcess(info.PID)
	if err != nil {
		return info, err
	}
	if err := proc.Signal(syscall.SIGTERM); err != nil {
		return info, fmt.Errorf("signal pid %d: %w", info.PID, err)
	}
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if _, alive := CheckRunning(); !alive {
			_ = os.Remove(InfoPath())
			return info, nil
		}
		time.Sleep(120 * time.Millisecond)
	}
	return info, fmt.Errorf("daemon pid %d did not exit within 4s", info.PID)
}
