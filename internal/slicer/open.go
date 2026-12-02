package slicer

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/meshy-dev/meshy-cli/internal/output"
)

// launchable are the file types a slicer can be asked to open, in the order
// the usage error lists them. Anything else is a usage error.
var launchable = []string{"obj", "stl", "3mf", "glb", "gltf", "step", "stp", "ply", "amf"}

// LaunchableExtensions returns the extensions open accepts, without dots.
func LaunchableExtensions() []string { return slices.Clone(launchable) }

// macLauncher is the helper that opens a file in an application on macOS.
const macLauncher = "open"

// defaultLauncherTimeout bounds the wait for macOS's open helper.
const defaultLauncherTimeout = 5 * time.Second

// Process is a started launch process.
type Process interface {
	// PID is the operating system's process id.
	PID() int
	// WaitExit waits at most timeout for the process to end and returns its
	// exit code: nil when it is still running at the deadline or a signal
	// ended it. Open calls it at most once.
	WaitExit(timeout time.Duration) *int
	// Release lets the process run on without the CLI waiting for it.
	Release()
}

// Spawner starts command with args as separate argv elements, detached from
// the CLI, its standard streams on the null device, without a shell.
type Spawner func(command string, args []string) (Process, error)

// Launcher is how macOS's open helper ended.
type Launcher struct {
	Command string `json:"command"`
	// ExitCode is nil when the helper was still running at the deadline.
	ExitCode *int `json:"exit_code"`
}

// Launch is the result of slicer open. LaunchRequested says the process
// started, not that the slicer imported the file.
type Launch struct {
	LaunchRequested bool     `json:"launch_requested"`
	Slicer          Detected `json:"slicer"`
	// File is the absolute path handed to the slicer.
	File     string   `json:"file"`
	PID      int      `json:"pid"`
	Argv     []string `json:"argv"`
	Platform string   `json:"platform"`
	// Launcher is set on macOS only.
	Launcher *Launcher `json:"launcher"`
}

// OpenOptions are what Open needs besides the file and the slicer.
type OpenOptions struct {
	// Env is the detection environment; Open detects with it.
	Env Env
	// Cwd resolves a relative file; empty is the process's working
	// directory.
	Cwd string
	// Spawn starts the launch process; nil is Spawn, a real start.
	Spawn Spawner
	// LauncherTimeout bounds the wait for macOS's open helper; zero is five
	// seconds.
	LauncherTimeout time.Duration
}

type notDetectedDetails struct {
	Checked []string `json:"checked"`
}

type launcherFailedDetails struct {
	Argv     []string `json:"argv"`
	ExitCode int      `json:"exit_code"`
}

// Open hands file to the registered slicer nameOrID, which must be detected
// in o.Env, and returns once the process started (on macOS, once the open
// helper reported back or its deadline passed). It never waits for the
// slicer itself. Failures are *output.Error values: usage for an unknown
// slicer or file type, not_found for a slicer that is not detected or a
// missing file, local_io when the file cannot be read or the launch fails.
func Open(file, nameOrID string, o OpenOptions) (*Launch, error) {
	descriptor, ok := Find(nameOrID)
	if !ok {
		names := make([]string, len(registry))
		for i, s := range registry {
			names[i] = fmt.Sprintf("%s (%s)", s.Name, s.ID)
		}
		return nil, output.Errorf(output.CodeUsage, "unknown slicer '%s'. Registered slicers: %s", nameOrID, strings.Join(names, ", "))
	}

	env := o.Env.withDefaults()
	detection := Detect(env)
	platform := detection.Platform
	i := slices.IndexFunc(detection.Slicers, func(d Detected) bool { return d.ID == descriptor.ID })
	if i < 0 {
		msg := fmt.Sprintf("%s is not installed in a known location on %s", descriptor.Name, platform)
		if j := slices.IndexFunc(detection.Unsupported, func(u Unsupported) bool { return u.ID == descriptor.ID }); j >= 0 {
			msg = fmt.Sprintf("%s cannot be detected on %s: %s", descriptor.Name, platform, detection.Unsupported[j].Reason)
		}
		return nil, &output.Error{
			Code:     output.CodeNotFound,
			Message:  msg,
			Hint:     "meshy slicer detect",
			Recovery: &output.Recovery{Action: "run_hint", Command: "meshy slicer detect"},
			Details:  notDetectedDetails{Checked: probeSlicer(descriptor, env).checked},
		}
	}
	detected := detection.Slicers[i]

	absFile, err := resolve(o.Cwd, file)
	if err != nil {
		return nil, &output.Error{Code: output.CodeLocalIO, Message: fmt.Sprintf("cannot resolve %s: %v", file, err), Err: err}
	}
	info, err := os.Stat(absFile)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || isMissingPath(err) {
			return nil, &output.Error{Code: output.CodeNotFound, Message: "model file not found: " + absFile, Err: err}
		}
		return nil, &output.Error{Code: output.CodeLocalIO, Message: fmt.Sprintf("cannot access %s: %v", absFile, causeOf(err)), Err: err}
	}
	if !info.Mode().IsRegular() {
		return nil, output.Errorf(output.CodeNotFound, "model path is not a regular file: %s", absFile)
	}
	if ext := extension(absFile); !slices.Contains(launchable, ext) {
		shown := "(none)"
		if ext != "" {
			shown = "." + ext
		}
		return nil, output.Errorf(output.CodeUsage, "unsupported model file extension '%s' for %s; expected one of %s",
			shown, absFile, strings.Join(launchable, ", "))
	}

	command, args := detected.Path, []string{absFile}
	if platform == "darwin" {
		command, args = macLauncher, []string{"-a", detected.Path, absFile}
	}
	argv := append([]string{command}, args...)
	spawn := o.Spawn
	if spawn == nil {
		spawn = Spawn
	}
	child, err := spawn(command, args)
	if err != nil {
		return nil, &output.Error{
			Code:    output.CodeLocalIO,
			Message: fmt.Sprintf("failed to launch %s (%s): %v", descriptor.Name, command, err),
			Err:     err,
		}
	}

	// Read before Release, which forgets the process id.
	pid := child.PID()
	var launcher *Launcher
	if platform == "darwin" {
		// open exits once the application has been asked to open the file,
		// and fails when it cannot: worth a bounded wait, unlike a slicer.
		timeout := o.LauncherTimeout
		if timeout <= 0 {
			timeout = defaultLauncherTimeout
		}
		code := child.WaitExit(timeout)
		if code != nil && *code != 0 {
			return nil, &output.Error{
				Code:    output.CodeLocalIO,
				Message: fmt.Sprintf("open exited with code %d: %s at %s did not accept %s", *code, descriptor.Name, detected.Path, absFile),
				Details: launcherFailedDetails{Argv: argv, ExitCode: *code},
			}
		}
		launcher = &Launcher{Command: command, ExitCode: code}
	} else {
		child.Release()
	}

	return &Launch{
		LaunchRequested: true,
		Slicer:          detected,
		File:            absFile,
		PID:             pid,
		Argv:            argv,
		Platform:        platform,
		Launcher:        launcher,
	}, nil
}

// resolve makes file absolute against cwd, or against the process's working
// directory when cwd is empty, as Node's path.resolve(process.cwd(), file)
// does.
func resolve(cwd, file string) (string, error) {
	if filepath.IsAbs(file) {
		return filepath.Clean(file), nil
	}
	if cwd == "" {
		if runtime.GOOS == "windows" {
			// GetFullPathName resolves \model.stl and C:model.stl against
			// the right drive, as Node does.
			return filepath.Abs(file)
		}
		wd, err := physicalWd()
		if err != nil {
			return "", err
		}
		cwd = wd
	}
	return filepath.Join(cwd, file), nil
}

// physicalWd is the working directory as getcwd(3) spells it, which is what
// Node's process.cwd() returns. os.Getwd prefers $PWD when it names the same
// directory, so after cd /tmp on macOS it would say /tmp where Node says
// /private/tmp.
func physicalWd() (string, error) {
	if syscall.ImplementsGetwd {
		if wd, err := syscall.Getwd(); err == nil {
			return wd, nil
		}
	}
	return os.Getwd()
}

// extension is Node's path.extname without the dot, lowercased: the text
// after the last dot of the last element, empty when the element has no dot,
// starts with its only dots ("..", ".stl") or ends in a dot.
func extension(path string) string {
	base := filepath.Base(path)
	if base == ".." {
		return ""
	}
	dot := strings.LastIndexByte(base, '.')
	if dot <= 0 {
		return ""
	}
	return strings.ToLower(base[dot+1:])
}

// causeOf is the reason inside a path error, whose own message repeats the
// operation and the path.
func causeOf(err error) error {
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		return pathErr.Err
	}
	return err
}

// Spawn starts command for real: detached from the CLI (its own session, or
// on Windows its own process group without a console), with its standard
// streams on the null device and without a shell.
func Spawn(command string, args []string) (Process, error) {
	exe := command
	if command == macLauncher {
		// Only the macOS helper is looked up on PATH. A slicer's command is
		// its detected path and runs as is: exec.Command would look a bare
		// name up on PATH again, and the file detection found must be the
		// one launched.
		p, err := exec.LookPath(command)
		if err != nil {
			return nil, err
		}
		exe = p
	}
	// Nil Stdin, Stdout and Stderr are the null device.
	c := &exec.Cmd{Path: exe, Args: append([]string{command}, args...), SysProcAttr: detachAttr()}
	if err := c.Start(); err != nil {
		return nil, err
	}
	return &process{cmd: c}, nil
}

type process struct{ cmd *exec.Cmd }

func (p *process) PID() int { return p.cmd.Process.Pid }

func (p *process) WaitExit(timeout time.Duration) *int {
	exited := make(chan *int, 1)
	go func() {
		// Wait's error repeats the exit status or says the wait failed;
		// ProcessState tells both cases apart.
		_ = p.cmd.Wait()
		if ps := p.cmd.ProcessState; ps != nil && ps.Exited() {
			code := ps.ExitCode()
			exited <- &code
			return
		}
		exited <- nil
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case code := <-exited:
		return code
	case <-timer.C:
		return nil
	}
}

func (p *process) Release() { _ = p.cmd.Process.Release() }
