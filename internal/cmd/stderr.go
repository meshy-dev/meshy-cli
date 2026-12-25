package cmd

import (
	"io"
	"os"
	"os/signal"
	"syscall"
)

// stderrFile is the process's stderr, for a run that must outlive the reader
// of it: one that took a task's id from the first line and closed the pipe,
// say. Go ends the process on a write to a stderr nobody reads, and the
// result of a paid task would then never reach stdout. Here such a write
// fails like any other, and the run goes on. stdout keeps Go's behavior: a
// run whose result nobody reads has nothing left to do.
type stderrFile struct{ f *os.File }

func (s stderrFile) Write(b []byte) (int, error) {
	// Only for the write, as the Notify covers every descriptor.
	broken := make(chan os.Signal, 1)
	signal.Notify(broken, syscall.SIGPIPE)
	defer signal.Stop(broken)
	return s.f.Write(b)
}

// guardStderr is w as a stderrFile when it is a file.
func guardStderr(w io.Writer) io.Writer {
	if f, ok := w.(*os.File); ok {
		return stderrFile{f}
	}
	return w
}

// childStream is w as a child process gets it: the file itself, so that a
// program that draws its progress on a terminal still finds one.
func childStream(w io.Writer) io.Writer {
	if s, ok := w.(stderrFile); ok {
		return s.f
	}
	return w
}
