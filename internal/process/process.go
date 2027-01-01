//go:build darwin || linux

package process

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

const OutputLimit = 32 << 20

type Request struct {
	ID         string        `json:"id"`
	Argv       []string      `json:"argv"`
	Dir        string        `json:"dir"`
	Env        []string      `json:"env"`
	Input      string        `json:"input"`
	Timeout    time.Duration `json:"timeout"`
	Limit      int64         `json:"limit"`
	LogPath    string        `json:"log_path,omitempty"`
	Redactions []string      `json:"redactions,omitempty"`
	Ownership  *os.File      `json:"-"`
}
type Result struct {
	ExitCode  int           `json:"exit_code"`
	Category  string        `json:"category"`
	Output    string        `json:"output"`
	Truncated bool          `json:"truncated"`
	Duration  time.Duration `json:"duration"`
}
type limitedWriter struct {
	mu        sync.Mutex
	b         bytes.Buffer
	limit     int64
	truncated bool
	file      *os.File
	pending   string
	secrets   []string
	tail      int
}

func (w *limitedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := len(p)
	w.pending += string(p)
	for _, secret := range w.secrets {
		w.pending = strings.ReplaceAll(w.pending, secret, "[REDACTED]")
	}
	end := max(0, len(w.pending)-w.tail)
	err := w.append([]byte(w.pending[:end]))
	w.pending = w.pending[end:]
	return n, err
}
func (w *limitedWriter) append(p []byte) error {
	n := len(p)
	remaining := w.limit - int64(w.b.Len())
	if int64(n) > remaining {
		w.truncated = true
		p = p[:max(0, remaining)]
	}
	if w.file != nil {
		if _, err := w.file.Write(p); err != nil {
			return err
		}
	}
	_, err := w.b.Write(p)
	return err
}
func (w *limitedWriter) finish() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, secret := range w.secrets {
		w.pending = strings.ReplaceAll(w.pending, secret, "[REDACTED]")
	}
	return w.append([]byte(w.pending))
}

// Run owns a process group, including descendants that outlive the direct child.
func Run(ctx context.Context, request Request) (Result, error) {
	start := time.Now()
	result := Result{ExitCode: -1}
	if len(request.Argv) == 0 {
		return result, fmt.Errorf("пустой argv")
	}
	if request.Timeout <= 0 {
		return result, fmt.Errorf("таймаут должен быть положительным")
	}
	ctx, cancel := context.WithTimeout(ctx, request.Timeout)
	defer cancel()
	limit := request.Limit
	if limit <= 0 {
		limit = OutputLimit
	}
	w := &limitedWriter{limit: limit}
	for _, secret := range request.Redactions {
		if secret != "" {
			w.secrets = append(w.secrets, secret)
			w.tail = max(w.tail, len(secret)-1)
		}
	}
	for _, variable := range request.Env {
		name, value, ok := strings.Cut(variable, "=")
		upper := strings.ToUpper(name)
		if ok && value != "" && (strings.Contains(upper, "TOKEN") || strings.Contains(upper, "SECRET") || strings.Contains(upper, "PASSWORD") || strings.Contains(upper, "API_KEY")) {
			w.secrets = append(w.secrets, value)
			w.tail = max(w.tail, len(value)-1)
		}
	}
	if request.LogPath != "" {
		file, err := os.OpenFile(request.LogPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
		if err != nil {
			return result, err
		}
		w.file = file
		defer file.Close()
	}
	cmd := exec.Command(request.Argv[0], request.Argv[1:]...)
	cmd.Dir = request.Dir
	cmd.Env = request.Env
	cmd.Stdin = strings.NewReader(request.Input)
	cmd.Stdout = w
	cmd.Stderr = w
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if request.Ownership != nil {
		cmd.ExtraFiles = []*os.File{request.Ownership}
	}
	if err := cmd.Start(); err != nil {
		result.Category = "start_error"
		return result, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var err error
	select {
	case err = <-done:
		// A grandchild may have closed the pipes and kept running.
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	case <-ctx.Done():
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		select {
		case err = <-done:
		case <-time.After(5 * time.Second):
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			err = <-done
		}
	}
	// The direct child's exit does not imply that its group is empty.
	if syscall.Kill(-cmd.Process.Pid, 0) == nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	if flushErr := w.finish(); flushErr != nil && err == nil {
		err = flushErr
	}
	result.Output = w.b.String()
	result.Truncated = w.truncated
	result.Duration = time.Since(start)
	if cmd.ProcessState != nil {
		result.ExitCode = cmd.ProcessState.ExitCode()
	}
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		result.Category = "timeout"
	case ctx.Err() != nil:
		result.Category = "cancelled"
	case err != nil:
		result.Category = "exit_error"
	default:
		result.Category = "success"
	}
	return result, err
}

func Env(extra map[string]string) []string {
	values := map[string]string{}
	for _, name := range []string{"PATH", "HOME", "TMPDIR", "LANG", "LC_ALL", "USER", "SHELL", "XDG_CACHE_HOME", "GOCACHE", "GOPATH", "GORACE"} {
		if value, ok := os.LookupEnv(name); ok {
			values[name] = value
		}
	}
	for name, value := range extra {
		values[name] = value
	}
	result := make([]string, 0, len(values))
	for name, value := range values {
		result = append(result, name+"="+value)
	}
	return result
}
func Redact(value string, secrets []string) string {
	for _, secret := range secrets {
		if secret != "" {
			value = strings.ReplaceAll(value, secret, "[REDACTED]")
		}
	}
	return value
}

func Atomic(path string, data []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer root.Close()
	return AtomicAt(root, filepath.Base(path), data, mode, false)
}

// AtomicAt replaces a file only after its complete contents are durable.
// Callers resolve symlinks before selecting the destination directory.
func AtomicAt(root *os.Root, name string, data []byte, mode os.FileMode, exclusive bool) error {
	dir, err := root.OpenRoot(filepath.Dir(name))
	if err != nil {
		return err
	}
	defer dir.Close()
	var nonce [16]byte
	if _, err = rand.Read(nonce[:]); err != nil {
		return err
	}
	temp := fmt.Sprintf(".write-%x", nonce)
	f, err := dir.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	defer dir.Remove(temp)
	if err = f.Chmod(mode); err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if exclusive {
		err = dir.Link(temp, filepath.Base(name))
	} else {
		err = dir.Rename(temp, filepath.Base(name))
	}
	if err != nil {
		return err
	}
	parent, err := dir.Open(".")
	if err != nil {
		return err
	}
	defer parent.Close()
	return parent.Sync()
}

// Execute uses a durable worker handshake. Losing the controller closes stdin,
// which cancels the worker's command group and leaves a recoverable result.
func Execute(ctx context.Context, dir string, request Request) (Result, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return Result{}, err
	}
	metadata := request
	metadata.Env = nil
	metadata.Input = ""
	metadata.Redactions = nil
	data, err := json.Marshal(metadata)
	if err != nil {
		return Result{}, err
	}
	path := filepath.Join(dir, request.ID+".json")
	if err = Atomic(path, data, 0600); err != nil {
		return Result{}, err
	}
	exe, err := os.Executable()
	if err != nil {
		return Result{}, err
	}
	cmd := exec.Command(exe, "__worker", path)
	cmd.Env = Env(nil)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return Result{}, err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err = cmd.Start(); err != nil {
		return Result{}, err
	}
	if err = json.NewEncoder(stdin).Encode(request); err != nil {
		stdin.Close()
		_ = cmd.Wait()
		return Result{}, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	defer stdin.Close()
	select {
	case err = <-done:
	case <-ctx.Done():
		stdin.Close()
		err = <-done
	}
	var result Result
	data, readErr := os.ReadFile(path + ".result")
	if readErr == nil {
		readErr = json.Unmarshal(data, &result)
	}
	if readErr != nil {
		return result, fmt.Errorf("outcome_unknown: %w; worker: %s", readErr, stderr.String())
	}
	if result.Category != "success" {
		return result, fmt.Errorf("%s (exit %d)", result.Category, result.ExitCode)
	}
	return result, err
}

// Worker runs only in the private __worker entry point of the executable.
func Worker(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var request Request
	if err = json.Unmarshal(data, &request); err != nil {
		return err
	}
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return err
	}
	decoder := json.NewDecoder(os.Stdin)
	if err = decoder.Decode(&request); err != nil {
		return err
	}
	rootLockPath := filepath.Join(filepath.Dir(path), fmt.Sprintf(".root-%x.lock", sha256.Sum256([]byte(request.Dir))))
	rootLock, err := os.OpenFile(rootLockPath, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer rootLock.Close()
	if err = syscall.Flock(int(rootLock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("рабочий каталог занят прежним исполнителем: %w", err)
	}
	if err = Atomic(path+".owner", []byte(fmt.Sprintf("%d", os.Getpid())), 0600); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _, _ = io.Copy(io.Discard, decoder.Buffered()); _, _ = io.Copy(io.Discard, os.Stdin); cancel() }()
	request.LogPath = path + ".log"
	request.Ownership = rootLock
	result, runErr := Run(ctx, request)
	if runErr != nil && result.Category == "" {
		result.Category = "start_error"
		result.Output = runErr.Error()
	}
	for _, variable := range request.Env {
		name, value, ok := strings.Cut(variable, "=")
		upper := strings.ToUpper(name)
		if ok && value != "" && (strings.Contains(upper, "TOKEN") || strings.Contains(upper, "SECRET") || strings.Contains(upper, "PASSWORD") || strings.Contains(upper, "API_KEY")) {
			result.Output = strings.ReplaceAll(result.Output, value, "[REDACTED]")
		}
	}
	data, err = json.Marshal(result)
	if err != nil {
		return err
	}
	return Atomic(path+".result", data, 0600)
}

// Settle waits for a previous worker's ownership lock, never signaling a reused PID.
func Settle(ctx context.Context, dir string) error {
	paths, err := filepath.Glob(filepath.Join(dir, "*.json.lock"))
	if err != nil {
		return err
	}
	rootPaths, err := filepath.Glob(filepath.Join(dir, ".root-*.lock"))
	if err != nil {
		return err
	}
	paths = append(paths, rootPaths...)
	for _, path := range paths {
		file, err := os.OpenFile(path, os.O_RDWR, 0600)
		if err != nil {
			return err
		}
		for {
			err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
			if err == nil {
				_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
				break
			}
			select {
			case <-ctx.Done():
				file.Close()
				return fmt.Errorf("прежний исполнитель ещё активен: %w", ctx.Err())
			case <-time.After(100 * time.Millisecond):
			}
		}
		file.Close()
	}
	return nil
}
