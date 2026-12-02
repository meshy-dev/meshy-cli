// Package slicer detects the slicers installed on this machine and hands a
// model file to one of them. It keeps the results of meshy-cli 0.8.8's
// slicer commands: the same seven registered slicers, looked for in the same
// places, reported with the same paths spelled the same way.
//
// Detection is a pure function of an Env, so every platform's rules run in
// tests on any host:
//
//   - macOS: /Applications/<App>.app, then ~/Applications/<App>.app.
//   - Windows: <ProgramFiles or ProgramFiles(x86)>\<dir>\<exe>, where a
//     registered directory ending in * matches versioned installs ("Creality
//     Print 5.1") and the newest one that holds the executable wins.
//   - Linux: the three slicers with a known executable, looked up on PATH.
//     The other four are reported as unsupported rather than guessed.
//
// Launching runs only the detected path (on macOS, open -a <bundle>) with
// the model file as one argument: no shell, no command string, no fallback
// to the default application. A started process is reported as a launch
// request, never as proof that the slicer imported the file.
package slicer

import (
	"os"
	"os/user"
	"runtime"
	"slices"
	"strings"

	"github.com/meshy-dev/meshy-cli/internal/js"
)

// Descriptor is one registered slicer.
type Descriptor struct {
	// ID is the stable slug scripts use (orca-slicer).
	ID string
	// Name is the display name, spelled as the slicer spells itself.
	Name string
	// MacApp is the macOS bundle name without .app.
	MacApp string
	// WinExe is the Windows executable's file name.
	WinExe string
	// WinDir is the directory under Program Files; a trailing * matches a
	// version suffix.
	WinDir string
	// LinuxExe is the executable expected on PATH, empty when none is known.
	LinuxExe string
	// Multicolor is capability metadata: the slicer can drive multi-material
	// prints. It says nothing about a particular printer.
	Multicolor bool
}

var registry = []Descriptor{
	{ID: "orca-slicer", Name: "OrcaSlicer", MacApp: "OrcaSlicer", WinExe: "orca-slicer.exe", WinDir: "OrcaSlicer", LinuxExe: "orca-slicer", Multicolor: true},
	{ID: "bambu-studio", Name: "Bambu Studio", MacApp: "BambuStudio", WinExe: "bambu-studio.exe", WinDir: "BambuStudio", LinuxExe: "bambu-studio", Multicolor: true},
	{ID: "creality-print", Name: "Creality Print", MacApp: "Creality Print", WinExe: "CrealityPrint.exe", WinDir: "Creality Print*", Multicolor: true},
	{ID: "elegoo-slicer", Name: "Elegoo Slicer", MacApp: "ElegooSlicer", WinExe: "elegoo-slicer.exe", WinDir: "ElegooSlicer", Multicolor: true},
	{ID: "anycubic-slicer-next", Name: "Anycubic Slicer Next", MacApp: "AnycubicSlicerNext", WinExe: "AnycubicSlicerNext.exe", WinDir: "AnycubicSlicerNext", Multicolor: true},
	{ID: "prusa-slicer", Name: "PrusaSlicer", MacApp: "PrusaSlicer", WinExe: "prusa-slicer.exe", WinDir: "PrusaSlicer", LinuxExe: "prusa-slicer"},
	{ID: "ultimaker-cura", Name: "UltiMaker Cura", MacApp: "UltiMaker Cura", WinExe: "UltiMaker-Cura.exe", WinDir: "UltiMaker Cura*"},
}

// Registered returns the registered slicers in their fixed order, the order
// detection reports them in.
func Registered() []Descriptor { return slices.Clone(registry) }

// noLinuxExecutable is the unsupported reason of a slicer without a known
// Linux executable.
const noLinuxExecutable = "no registered Linux executable"

// Env is everything detection reads. Tests fill it in to simulate any
// platform; HostEnv returns this machine's.
type Env struct {
	// Platform is spelled as Node's process.platform: darwin, win32, linux…
	Platform string
	// Vars are the environment variables detection reads (PATH, PATHEXT,
	// ProgramFiles, ProgramFiles(x86)); a missing key is an unset variable.
	// A lookup falls back to a case-insensitive match, as on Windows.
	Vars map[string]string
	// Home is the user's home directory.
	Home string
	// Exists reports whether a path exists; nil asks the filesystem.
	Exists func(path string) bool
	// ReadDir lists the entry names of a directory, none when it cannot be
	// read; nil asks the filesystem.
	ReadDir func(dir string) []string
	// Which returns the path of an executable on PATH, or "" when there is
	// none; nil searches Vars' PATH with Platform's rules.
	Which func(name string) string
}

// hostVars are the variables HostEnv reads.
var hostVars = []string{"PATH", "PATHEXT", "ProgramFiles", "ProgramFiles(x86)"}

// HostEnv is this machine's detection environment, its variables read with
// getenv. An empty variable counts as unset, since getenv cannot tell them
// apart.
func HostEnv(getenv func(string) string) Env {
	vars := map[string]string{}
	for _, name := range hostVars {
		if v := getenv(name); v != "" {
			vars[name] = v
		}
	}
	return Env{Platform: NodePlatform(runtime.GOOS), Vars: vars, Home: homeDir(getenv)}
}

// NodePlatform spells a GOOS value as Node's process.platform, which the
// results carry.
func NodePlatform(goos string) string {
	switch goos {
	case "windows":
		return "win32"
	case "solaris", "illumos":
		return "sunos"
	}
	return goos
}

// homeDir is Node's os.homedir(): USERPROFILE on Windows and HOME
// elsewhere, or the account database's entry when the variable is unset.
func homeDir(getenv func(string) string) string {
	name := "HOME"
	if runtime.GOOS == "windows" {
		name = "USERPROFILE"
	}
	if h := getenv(name); h != "" {
		return h
	}
	if u, err := user.Current(); err == nil {
		return u.HomeDir
	}
	return ""
}

// withDefaults fills the functions a caller left nil with the real
// filesystem.
func (e Env) withDefaults() Env {
	if e.Exists == nil {
		e.Exists = func(path string) bool {
			_, err := os.Stat(path)
			return err == nil
		}
	}
	if e.ReadDir == nil {
		e.ReadDir = func(dir string) []string {
			entries, err := os.ReadDir(dir)
			if err != nil {
				return nil
			}
			names := make([]string, len(entries))
			for i, entry := range entries {
				names[i] = entry.Name()
			}
			return names
		}
	}
	if e.Which == nil {
		e.Which = whichFromPath(e.Vars, e.Platform, isExecutableFile)
	}
	return e
}

// envValue looks a variable up by its exact name, then case-insensitively:
// Windows variables are case-insensitive, and a map is not. Of several keys
// differing only in case, the first in byte order wins.
func envValue(vars map[string]string, name string) (string, bool) {
	if v, ok := vars[name]; ok {
		return v, true
	}
	keys := make([]string, 0, len(vars))
	for k := range vars {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		if strings.EqualFold(k, name) {
			return vars[k], true
		}
	}
	return "", false
}

// isExecutableFile is a regular file that, except on win32, this process may
// execute.
func isExecutableFile(path, platform string) bool {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	return platform == "win32" || canExecute(path) == nil
}

// whichFromPath searches PATH with the platform's delimiter and, on win32,
// its PATHEXT extensions. Each candidate is checked with isExec.
func whichFromPath(vars map[string]string, platform string, isExec func(path, platform string) bool) func(string) string {
	return func(name string) string {
		isWin := platform == "win32"
		join, delimiter := posixJoin, ":"
		if isWin {
			join, delimiter = win32Join, ";"
		}
		path, _ := envValue(vars, "PATH")
		exts := []string{""}
		if isWin {
			pathext, ok := envValue(vars, "PATHEXT")
			if !ok {
				pathext = ".EXE;.CMD;.BAT;.COM"
			}
			exts = nonEmpty(strings.Split(pathext, ";"))
		}
		for _, dir := range nonEmpty(strings.Split(path, delimiter)) {
			for _, ext := range exts {
				file := name
				if ext != "" && !strings.HasSuffix(strings.ToLower(name), strings.ToLower(ext)) {
					file = name + ext
				}
				if candidate := join(dir, file); isExec(candidate, platform) {
					return candidate
				}
			}
		}
		return ""
	}
}

func nonEmpty(parts []string) []string {
	return slices.DeleteFunc(parts, func(s string) bool { return s == "" })
}

// Detected is a slicer found on this machine.
type Detected struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Path       string `json:"path"`
	Multicolor bool   `json:"multicolor"`
	Platform   string `json:"platform"`
}

// Unsupported is a registered slicer that cannot be detected on this
// platform, with the reason.
type Unsupported struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// Detection is the result of slicer detect. An empty Slicers is a successful
// answer.
type Detection struct {
	Platform    string        `json:"platform"`
	Slicers     []Detected    `json:"slicers"`
	Unsupported []Unsupported `json:"unsupported"`
}

// probe is where one slicer was looked for and what was found.
type probe struct {
	// path is the detected path, "" when none.
	path string
	// checked are the places looked at, in order.
	checked []string
	// unsupported is why the slicer cannot be detected here, "" when it can.
	unsupported string
}

func probeDarwin(s Descriptor, env Env) probe {
	checked := []string{
		posixJoin("/Applications", s.MacApp+".app"),
		posixJoin(env.Home, "Applications", s.MacApp+".app"),
	}
	for _, candidate := range checked {
		if env.Exists(candidate) {
			return probe{path: candidate, checked: checked}
		}
	}
	return probe{checked: checked}
}

func probeWindows(s Descriptor, env Env) probe {
	bases := []string{`C:\Program Files`, `C:\Program Files (x86)`}
	for i, name := range []string{"ProgramFiles", "ProgramFiles(x86)"} {
		if v, ok := envValue(env.Vars, name); ok {
			bases[i] = v
		}
	}
	checked := []string{}
	for _, base := range bases {
		dirs := []string{s.WinDir}
		if prefix, versioned := strings.CutSuffix(s.WinDir, "*"); versioned {
			prefix = strings.ToLower(prefix)
			dirs = nil
			for _, entry := range env.ReadDir(base) {
				if strings.HasPrefix(strings.ToLower(entry), prefix) {
					dirs = append(dirs, entry)
				}
			}
			// Highest version first: the newest install that actually
			// holds the executable wins.
			slices.SortStableFunc(dirs, compareNatural)
			slices.Reverse(dirs)
			if len(dirs) == 0 {
				checked = append(checked, win32Join(base, s.WinDir, s.WinExe))
			}
		}
		for _, dir := range dirs {
			candidate := win32Join(base, dir, s.WinExe)
			checked = append(checked, candidate)
			if env.Exists(candidate) {
				return probe{path: candidate, checked: checked}
			}
		}
	}
	return probe{checked: checked}
}

func probeLinux(s Descriptor, env Env) probe {
	if s.LinuxExe == "" {
		return probe{checked: []string{}, unsupported: noLinuxExecutable}
	}
	return probe{path: env.Which(s.LinuxExe), checked: []string{s.LinuxExe + " on PATH"}}
}

// probeSlicer looks for one slicer; env must have its defaults filled in.
func probeSlicer(s Descriptor, env Env) probe {
	switch env.Platform {
	case "darwin":
		return probeDarwin(s, env)
	case "win32":
		return probeWindows(s, env)
	case "linux":
		return probeLinux(s, env)
	}
	return probe{checked: []string{}, unsupported: "no detection rule for platform '" + env.Platform + "'"}
}

// Detect reports the registered slicers found in env, in registry order,
// and those that cannot be detected on its platform.
func Detect(env Env) Detection {
	env = env.withDefaults()
	d := Detection{Platform: env.Platform, Slicers: []Detected{}, Unsupported: []Unsupported{}}
	for _, s := range registry {
		p := probeSlicer(s, env)
		switch {
		case p.path != "":
			d.Slicers = append(d.Slicers, Detected{ID: s.ID, Name: s.Name, Path: p.path, Multicolor: s.Multicolor, Platform: env.Platform})
		case p.unsupported != "":
			d.Unsupported = append(d.Unsupported, Unsupported{ID: s.ID, Name: s.Name, Reason: p.unsupported})
		}
	}
	return d
}

// Find returns the registered slicer whose id or display name is
// nameOrID, ignoring case and surrounding whitespace.
func Find(nameOrID string) (Descriptor, bool) {
	q := strings.ToLower(js.Trim(nameOrID))
	for _, s := range registry {
		if s.ID == q || strings.ToLower(s.Name) == q {
			return s, true
		}
	}
	return Descriptor{}, false
}
