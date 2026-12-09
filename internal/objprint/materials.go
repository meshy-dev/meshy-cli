package objprint

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/meshy-dev/meshy-cli/internal/files"
	"github.com/meshy-dev/meshy-cli/internal/js"
	"github.com/meshy-dev/meshy-cli/internal/output"
)

// Warning codes of the material plan.
const (
	warnOutside      = "material_dependency_outside_input_dir"
	warnMissing      = "material_dependency_missing"
	warnNotCopied    = "material_dependencies_not_copied"
	warnAlreadyThere = "material_dependency_already_present"
	warnUnreadable   = "material_dependency_unreadable"
	locatedFound     = "found"
	locatedOutside   = "outside"
	locatedMissing   = "missing"
)

type located struct {
	kind string
	path string // as resolved from the reference
	real string // with every symbolic link resolved
}

// locateDependency resolves a material reference relative to baseDir,
// admitting only a regular file whose real path stays inside rootReal. A
// URL, an absolute path (POSIX or Windows, on every host) and anything
// escaping the tree are never read. A reference with backslashes is also
// tried with slashes, since MTL files written on Windows use them.
func locateDependency(ref, baseDir, rootReal string) (located, error) {
	if ref == "" || isURL(ref) || hasPrefixFold(ref, "data:") {
		return located{kind: locatedOutside}, nil
	}
	candidates := []string{ref}
	if strings.Contains(ref, `\`) {
		candidates = append(candidates, strings.ReplaceAll(ref, `\`, "/"))
	}
	sawMissing := false
	for _, c := range candidates {
		if posixAbs(c) || windowsAbs(c) {
			return located{kind: locatedOutside}, nil
		}
		abs := filepath.Join(baseDir, c)
		real, err := files.RealPath(abs)
		if err != nil {
			sawMissing = true
			continue
		}
		if !files.Contains(rootReal, real) {
			return located{kind: locatedOutside}, nil
		}
		fi, err := os.Stat(real)
		if err != nil && !notFound(err) {
			return located{}, output.Errorf(output.CodeLocalIO, "cannot access %s: %v", abs, err)
		}
		if err == nil && fi.Mode().IsRegular() {
			return located{kind: locatedFound, path: abs, real: real}, nil
		}
		sawMissing = true
	}
	if sawMissing {
		return located{kind: locatedMissing}, nil
	}
	return located{kind: locatedOutside}, nil
}

// isURL reports whether s starts with a URL scheme and "://".
func isURL(s string) bool {
	if s == "" || !isASCIILetter(s[0]) {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		switch {
		case isASCIILetter(c), c >= '0' && c <= '9', c == '+', c == '.', c == '-':
		case c == ':':
			return strings.HasPrefix(s[i:], "://")
		default:
			return false
		}
	}
	return false
}

func isASCIILetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

func hasPrefixFold(s, prefix string) bool {
	return len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
}

// posixAbs is Node's path.posix.isAbsolute.
func posixAbs(p string) bool { return strings.HasPrefix(p, "/") }

// windowsAbs is Node's path.win32.isAbsolute: a leading slash or
// backslash, or a drive letter, a colon and one of them.
func windowsAbs(p string) bool {
	if p == "" {
		return false
	}
	if p[0] == '/' || p[0] == '\\' {
		return true
	}
	return len(p) > 2 && isASCIILetter(p[0]) && p[1] == ':' && (p[2] == '/' || p[2] == '\\')
}

func notFound(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

// isTextureKey reports whether an MTL keyword names a texture file:
// map_<anything of letters, digits and _>, bump, disp, decal, refl or norm,
// in any ASCII case.
func isTextureKey(key string) bool {
	k := asciiLower(key)
	switch k {
	case "bump", "disp", "decal", "refl", "norm":
		return true
	}
	rest, ok := strings.CutPrefix(k, "map_")
	if !ok || rest == "" {
		return false
	}
	for i := 0; i < len(rest); i++ {
		c := rest[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_') {
			return false
		}
	}
	return true
}

// asciiLower lowers ASCII letters only, so no other script's case folding
// (the long s, the Kelvin sign) can turn a keyword into a texture key.
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

// textureReferences lists the texture files an MTL names
// (map_Kd [-options] file), in order, each once. Prepare takes the last
// word after options as the name; when measuring, the options are read as
// the MTL format defines them and the rest of the line, spaces and all, is
// the name, and a line whose options are not known is listed in unknown.
func textureReferences(text string, measuring bool) (refs, unknown []string) {
	for _, raw := range strings.Split(text, "\n") {
		line := trim(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key := keywordOf(line)
		if !isTextureKey(key) {
			continue
		}
		rest := trim(line[len(key):])
		if rest == "" {
			continue
		}
		// Options (-s 1 1 1, -bm 0.5) come before the file name; without
		// options the whole remainder is the name, so spaces in it survive.
		ref := rest
		if strings.HasPrefix(rest, "-") {
			if measuring {
				var ok bool
				if ref, ok = afterTextureOptions(rest); !ok {
					unknown = append(unknown, line)
					continue
				}
			} else {
				f := fields(rest)
				ref = f[len(f)-1]
			}
		}
		if !slices.Contains(refs, ref) {
			refs = append(refs, ref)
		}
	}
	return refs, unknown
}

// textureOptions are the options of an MTL texture statement and how many
// values each takes: at least the first, at most the second, the extra
// ones only when they are numbers.
var textureOptions = map[string][2]int{
	"-blendu": {1, 1}, "-blendv": {1, 1}, "-bm": {1, 1}, "-boost": {1, 1},
	"-cc": {1, 1}, "-clamp": {1, 1}, "-imfchan": {1, 1}, "-texres": {1, 1},
	"-type": {1, 1}, "-mm": {2, 2}, "-o": {1, 3}, "-s": {1, 3}, "-t": {1, 3},
}

// afterTextureOptions is the file name that follows the options at the
// start of rest, spaces in it kept; ok is false for an option it does not
// know or a line with no name left.
func afterTextureOptions(rest string) (name string, ok bool) {
	next := func(s string) (string, string) {
		s = strings.TrimLeftFunc(s, js.IsSpace)
		if i := strings.IndexFunc(s, js.IsSpace); i >= 0 {
			return s[:i], s[i:]
		}
		return s, ""
	}
	s := rest
	for {
		s = strings.TrimLeftFunc(s, js.IsSpace)
		if !strings.HasPrefix(s, "-") {
			break
		}
		opt, after := next(s)
		n, known := textureOptions[asciiLower(opt)]
		if !known {
			return "", false
		}
		s = after
		for i := 0; i < n[1]; i++ {
			value, after := next(s)
			if value == "" {
				return "", false
			}
			if _, number := parseCoord(value); i >= n[0] && !number {
				break
			}
			s = after
		}
	}
	name = trim(s)
	return name, name != ""
}

// materialCopy is one dependency to copy: target is where it goes beside
// the output, real the same place with its symbolic links resolved (and
// proven inside the write root).
type materialCopy struct {
	ref, source, target, real string
}

type materialPlan struct {
	copies   []materialCopy
	missing  []string
	warnings []output.Warning
	// texturesUnknown is set when an MTL file could not be read, so the
	// textures it names are not in textures.
	texturesUnknown bool
	// textures are the texture files the MTL files name, each once: the
	// reference as written and the file's real path, "" when it is not
	// found inside the input's tree (a warning says which).
	textures []Texture
}

// Texture is a texture file an MTL names. Path is its real path, or ""
// when it is missing or outside the input's directory tree.
type Texture struct {
	Ref, Path string
}

// measuring is how inspect model plans: an MTL file or texture it cannot
// reach or read is a warning (the textures it would name are unknown), not
// an error, and stop is asked before each MTL file.
type measuring struct {
	stop func() error
}

// planMaterials resolves every mtllib and the textures inside each MTL,
// relative to the input's directory and only inside it. With wantCopies it
// also lists where each found file goes below outputDir, keeping its place
// relative to the input. m is nil for prepare-print, which fails on a file
// it cannot reach or read.
func planMaterials(refs []string, inputDir, outputDir string, wantCopies bool, m *measuring) (*materialPlan, error) {
	plan := &materialPlan{missing: []string{}, warnings: []output.Warning{}}
	inputReal, err := files.RealPath(inputDir)
	if err != nil {
		return nil, output.Errorf(output.CodeLocalIO, "cannot resolve %s: %v", inputDir, err)
	}
	targets := map[string]bool{}

	note := func(ref string, l located, origin string) {
		plan.missing = append(plan.missing, ref)
		if l.kind == locatedOutside {
			plan.warnings = append(plan.warnings, output.Warning{
				Code:    warnOutside,
				Message: fmt.Sprintf("%s references '%s', which is a URL, an absolute path or escapes the input's directory; it was not read or copied", origin, ref),
			})
			return
		}
		plan.warnings = append(plan.warnings, output.Warning{
			Code:    warnMissing,
			Message: fmt.Sprintf("%s references '%s', which does not exist next to the input", origin, ref),
		})
	}
	// unreadable records, when measuring, a file that could not be reached
	// or read; it reports whether err was handled so.
	unreadable := func(ref, origin string, err error) bool {
		if m == nil {
			return false
		}
		plan.warnings = append(plan.warnings, output.Warning{
			Code:    warnUnreadable,
			Message: fmt.Sprintf("%s references '%s', which cannot be read (%v)", origin, ref, err),
		})
		return true
	}
	schedule := func(ref, real string) {
		if !wantCopies {
			return
		}
		target := filepath.Join(outputDir, relativeTo(inputReal, real))
		if targets[target] {
			return
		}
		targets[target] = true
		plan.copies = append(plan.copies, materialCopy{ref: ref, source: real, target: target, real: target})
	}

	for _, written := range refs {
		// "mtllib a.mtl b.mtl" lists several files, but names with spaces
		// exist in the wild: the whole remainder is tried first, and split
		// only when it is not a file.
		names := []string{written}
		if hasSpace(written) {
			l, err := locateDependency(written, inputDir, inputReal)
			if err != nil && m == nil {
				return nil, err
			}
			if err != nil || l.kind != locatedFound {
				names = fields(written)
			}
		}
		for _, name := range names {
			if m != nil {
				if err := m.stop(); err != nil {
					return nil, err
				}
			}
			l, err := locateDependency(name, inputDir, inputReal)
			if err != nil {
				if !unreadable(name, "mtllib", err) {
					return nil, err
				}
				plan.texturesUnknown = true
				continue
			}
			if l.kind != locatedFound {
				note(name, l, "mtllib")
				plan.texturesUnknown = m != nil
				continue
			}
			schedule(name, l.real)
			raw, err := os.ReadFile(l.real)
			if err != nil {
				if !unreadable(name, "mtllib", err) {
					return nil, &output.Error{Code: output.CodeLocalIO, Message: fmt.Sprintf("failed to read material file %s: %v", l.path, err), Err: err}
				}
				plan.texturesUnknown = true
				continue
			}
			mtlDir := filepath.Dir(l.real)
			texs, unknown := textureReferences(string(decodeUTF8(raw)), m != nil)
			for _, line := range unknown {
				// Only when measuring: the texture this line names is not
				// known, so neither is the largest side.
				plan.warnings = append(plan.warnings, output.Warning{
					Code:    warnUnreadable,
					Message: fmt.Sprintf("%s has '%s', whose options inspect model does not know; its texture is not measured", name, line),
				})
				plan.textures = append(plan.textures, Texture{Ref: line})
			}
			for _, tex := range texs {
				t, err := locateDependency(tex, mtlDir, inputReal)
				if err != nil && !unreadable(tex, name, err) {
					return nil, err
				}
				if err != nil || t.kind != locatedFound {
					if err == nil {
						note(tex, t, name)
					}
					if m != nil && !slices.ContainsFunc(plan.textures, func(x Texture) bool { return x.Path == "" && x.Ref == tex }) {
						plan.textures = append(plan.textures, Texture{Ref: tex})
					}
					continue
				}
				if m != nil && !slices.ContainsFunc(plan.textures, func(x Texture) bool { return x.Path == t.real }) {
					plan.textures = append(plan.textures, Texture{Ref: tex, Path: t.real})
				}
				schedule(tex, t.real)
			}
		}
	}
	return plan, nil
}

// relativeTo is path relative to root, for a path Contains found inside
// it. When the two spell a directory differently (case on a
// case-insensitive volume), the relative part is what follows the existing
// ancestor of path that is root.
func relativeTo(root, path string) string {
	if rel, err := filepath.Rel(root, path); err == nil && rel != ".." &&
		!strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel) {
		return rel
	}
	rootInfo, err := os.Stat(root)
	if err == nil {
		var tail []string
		for cur := path; ; {
			if fi, err := os.Stat(cur); err == nil && os.SameFile(fi, rootInfo) {
				return filepath.Join(tail...)
			}
			parent := filepath.Dir(cur)
			if parent == cur {
				break
			}
			tail = append([]string{filepath.Base(cur)}, tail...)
			cur = parent
		}
	}
	rel, _ := filepath.Rel(root, path)
	return rel
}

// copyDependency copies a material dependency to target without
// overwriting anything; a file with identical content already there counts
// as present, and copied is false.
func copyDependency(source, target string) (copied bool, err error) {
	fi, err := os.Lstat(target)
	switch {
	case err == nil:
		if fi.Mode().IsRegular() {
			same, err := sameContent(source, target)
			if err != nil {
				return false, err
			}
			if same {
				return false, nil
			}
		}
		return false, output.Errorf(output.CodeLocalIO, "refusing to overwrite %s: a different file already exists there (needed for material dependency %s)", target, filepath.Base(source))
	case !notFound(err):
		return false, &output.Error{Code: output.CodeLocalIO, Message: fmt.Sprintf("cannot access %s: %v", target, err), Err: err}
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o777); err != nil {
		return false, &output.Error{Code: output.CodeLocalIO, Message: fmt.Sprintf("cannot create directory %s: %v", filepath.Dir(target), err), Err: err}
	}
	if err := copyPublished(source, target); err != nil {
		return false, err
	}
	return true, nil
}

// copyPublished copies source to a temporary file beside target, with
// source's permissions as a plain file copy keeps them, and publishes it
// without overwriting.
func copyPublished(source, target string) error {
	fail := func(err error) error {
		return &output.Error{Code: output.CodeLocalIO, Message: fmt.Sprintf("failed to copy %s → %s: %v", source, target, err), Err: err}
	}
	src, err := os.Open(source)
	if err != nil {
		return fail(err)
	}
	defer src.Close()
	tmp, err := files.CreateTemp(target)
	if err != nil {
		return err
	}
	_, err = io.Copy(tmp, src)
	if err == nil {
		if fi, serr := src.Stat(); serr == nil {
			// Best effort: a volume without Unix permissions keeps its own.
			_ = tmp.Chmod(fi.Mode().Perm())
		}
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp.Name())
		return fail(err)
	}
	if err := files.PublishNew(tmp.Name(), target); err != nil {
		if errors.Is(err, files.ErrExists) {
			return refuseExisting(target, err)
		}
		return err
	}
	return nil
}

// sameContent reports whether two files hold the same bytes.
func sameContent(a, b string) (bool, error) {
	fail := func(err error) (bool, error) {
		return false, &output.Error{Code: output.CodeLocalIO, Message: fmt.Sprintf("cannot compare %s with %s: %v", a, b, err), Err: err}
	}
	ai, err := os.Stat(a)
	if err != nil {
		return fail(err)
	}
	bi, err := os.Stat(b)
	if err != nil {
		return fail(err)
	}
	if ai.Size() != bi.Size() {
		return false, nil
	}
	fa, err := os.Open(a)
	if err != nil {
		return fail(err)
	}
	defer fa.Close()
	fb, err := os.Open(b)
	if err != nil {
		return fail(err)
	}
	defer fb.Close()
	ba, bb := make([]byte, 64*1024), make([]byte, 64*1024)
	for {
		na, ea := io.ReadFull(fa, ba)
		nb, eb := io.ReadFull(fb, bb)
		if na != nb || !bytes.Equal(ba[:na], bb[:nb]) {
			return false, nil
		}
		aDone := ea == io.EOF || errors.Is(ea, io.ErrUnexpectedEOF)
		bDone := eb == io.EOF || errors.Is(eb, io.ErrUnexpectedEOF)
		if ea != nil && !aDone {
			return fail(ea)
		}
		if eb != nil && !bDone {
			return fail(eb)
		}
		if aDone || bDone {
			return aDone == bDone, nil
		}
	}
}
