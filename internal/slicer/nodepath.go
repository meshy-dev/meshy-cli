package slicer

import "strings"

// Detection reports paths spelled exactly as 0.8.8 spelled them with Node's
// path.posix.join and path.win32.join, for any simulated platform on any
// host; filepath.Join knows only the host's rules and spells some results
// differently ("" instead of ".", no trailing separator). These are ports of
// Node's functions for the inputs detection builds: a base directory from
// the environment or the home directory, then fixed names. Node 24's extra
// handling of reserved device names (CON:, \\?\COM1:) and of relative paths
// with a colon past the drive letter is left out; no such base reaches here
// in practice.

// posixJoin is Node's path.posix.join.
func posixJoin(parts ...string) string {
	joined := joinNonEmpty(parts, "/")
	if joined == "" {
		return "."
	}
	return posixNormalize(joined)
}

func posixNormalize(path string) string {
	if path == "" {
		return "."
	}
	isAbsolute := path[0] == '/'
	trailingSeparator := path[len(path)-1] == '/'
	path = normalizeString(path, !isAbsolute, '/', isPosixSeparator)
	if path == "" {
		if isAbsolute {
			return "/"
		}
		if trailingSeparator {
			return "./"
		}
		return "."
	}
	if trailingSeparator {
		path += "/"
	}
	if isAbsolute {
		return "/" + path
	}
	return path
}

// win32Join is Node's path.win32.join.
func win32Join(parts ...string) string {
	joined := joinNonEmpty(parts, `\`)
	if joined == "" {
		return "."
	}
	var first string
	for _, p := range parts {
		if p != "" {
			first = p
			break
		}
	}
	// A joined path that starts with two separators would read as a UNC
	// path, unless the first part plainly is one: exactly two separators
	// and then a name.
	needsReplace := true
	slashCount := 0
	if isWin32Separator(first[0]) {
		slashCount++
		if len(first) > 1 && isWin32Separator(first[1]) {
			slashCount++
			if len(first) > 2 {
				if isWin32Separator(first[2]) {
					slashCount++
				} else {
					needsReplace = false
				}
			}
		}
	}
	if needsReplace {
		for slashCount < len(joined) && isWin32Separator(joined[slashCount]) {
			slashCount++
		}
		if slashCount >= 2 {
			joined = `\` + joined[slashCount:]
		}
	}
	return win32Normalize(joined)
}

func win32Normalize(path string) string {
	n := len(path)
	if n == 0 {
		return "."
	}
	if n == 1 {
		if path[0] == '/' {
			return `\`
		}
		return path
	}
	rootEnd := 0
	device := ""
	hasDevice := false
	isAbsolute := false
	if isWin32Separator(path[0]) {
		isAbsolute = true
		if isWin32Separator(path[1]) {
			// Possibly a UNC root: \\server\share.
			j, last := 2, 2
			for j < n && !isWin32Separator(path[j]) {
				j++
			}
			if j < n && j != last {
				server := path[last:j]
				last = j
				for j < n && isWin32Separator(path[j]) {
					j++
				}
				if j < n && j != last {
					last = j
					for j < n && !isWin32Separator(path[j]) {
						j++
					}
					if j == n {
						// Only a UNC root, nothing left to normalize.
						return `\\` + server + `\` + path[last:] + `\`
					}
					if j != last {
						device, hasDevice = `\\`+server+`\`+path[last:j], true
						rootEnd = j
					}
				}
			}
		} else {
			rootEnd = 1
		}
	} else if isDriveLetter(path[0]) && path[1] == ':' {
		device, hasDevice = path[:2], true
		rootEnd = 2
		if n > 2 && isWin32Separator(path[2]) {
			isAbsolute = true
			rootEnd = 3
		}
	}
	tail := ""
	if rootEnd < n {
		tail = normalizeString(path[rootEnd:], !isAbsolute, '\\', isWin32Separator)
	}
	if tail == "" && !isAbsolute {
		tail = "."
	}
	if tail != "" && isWin32Separator(path[n-1]) {
		tail += `\`
	}
	switch {
	case !hasDevice && isAbsolute:
		return `\` + tail
	case !hasDevice:
		return tail
	case isAbsolute:
		return device + `\` + tail
	}
	return device + tail
}

// normalizeString resolves . and .. segments and collapses repeated
// separators; it is the helper both of Node's normalize functions share.
func normalizeString(path string, allowAboveRoot bool, separator byte, isSeparator func(byte) bool) string {
	res := ""
	lastSegmentLength := 0
	lastSlash := -1
	dots := 0
	var code byte
	for i := 0; i <= len(path); i++ {
		switch {
		case i < len(path):
			code = path[i]
		case isSeparator(code):
			return res
		default:
			code = '/'
		}
		if isSeparator(code) {
			switch {
			case lastSlash == i-1 || dots == 1:
				// An empty or a "." segment.
			case dots == 2:
				if len(res) < 2 || lastSegmentLength != 2 || !strings.HasSuffix(res, "..") {
					if len(res) > 2 {
						if k := strings.LastIndexByte(res, separator); k == -1 {
							res = ""
							lastSegmentLength = 0
						} else {
							res = res[:k]
							lastSegmentLength = len(res) - 1 - strings.LastIndexByte(res, separator)
						}
						lastSlash = i
						dots = 0
						continue
					} else if res != "" {
						res = ""
						lastSegmentLength = 0
						lastSlash = i
						dots = 0
						continue
					}
				}
				if allowAboveRoot {
					if res != "" {
						res += string(separator) + ".."
					} else {
						res = ".."
					}
					lastSegmentLength = 2
				}
			default:
				if res != "" {
					res += string(separator) + path[lastSlash+1:i]
				} else {
					res = path[lastSlash+1 : i]
				}
				lastSegmentLength = i - lastSlash - 1
			}
			lastSlash = i
			dots = 0
		} else if code == '.' && dots != -1 {
			dots++
		} else {
			dots = -1
		}
	}
	return res
}

func joinNonEmpty(parts []string, separator string) string {
	return strings.Join(nonEmpty(append([]string(nil), parts...)), separator)
}

func isPosixSeparator(c byte) bool { return c == '/' }

func isWin32Separator(c byte) bool { return c == '/' || c == '\\' }

func isDriveLetter(c byte) bool { return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') }
