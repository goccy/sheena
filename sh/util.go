package sh

import (
	"bufio"
	"io"
	"strings"
)

// stringLines splits data into lines, dropping the empty element that a trailing
// newline would otherwise produce.
func stringLines(data []byte) []string {
	if len(data) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

// gatherInput reads all operands (or stdin when there are none) into a single
// buffer. A "-" operand reads stdin. It returns the data and an exit code that
// is 1 if any file could not be read (diagnostics are written to stderr).
func gatherInput(ec *ExecContext, cmd string, files []string) ([]byte, int) {
	if len(files) == 0 {
		data, err := readAll(ec)
		if err != nil {
			ec.Errorf("%s: %v\n", cmd, err)
			return nil, 1
		}
		return data, 0
	}
	var buf []byte
	exit := 0
	for _, name := range files {
		var (
			data []byte
			err  error
		)
		if name == "-" {
			data, err = readAll(ec)
		} else {
			data, err = ec.FS.ReadFile(ec.Resolve(name))
		}
		if err != nil {
			ec.Errorf("%s: %s: %s\n", cmd, name, errMsg(err))
			exit = 1
			continue
		}
		buf = append(buf, data...)
	}
	return buf, exit
}

// joinDisp joins a display path with a child name, preserving prefixes like
// "./" or a relative root that path.Join would collapse.
func joinDisp(dir, name string) string {
	if dir == "/" {
		return "/" + name
	}
	return dir + "/" + name
}

// writeAll writes all of data to w, returning any write error.
func writeAll(w io.Writer, data []byte) error {
	_, err := w.Write(data)
	return err
}

// readAll reads all of stdin.
func readAll(ec *ExecContext) ([]byte, error) {
	if ec.Stdin == nil {
		return nil, nil
	}
	return io.ReadAll(ec.Stdin)
}

// maxLineBytes bounds a single scanned line so a pathological input cannot grow
// the scanner buffer without limit.
const maxLineBytes = 16 << 20

// newLineScanner returns a bufio.Scanner configured with a generous but bounded
// line buffer.
func newLineScanner(r io.Reader) *bufio.Scanner {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), maxLineBytes)
	return sc
}
