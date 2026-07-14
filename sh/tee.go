package sh

import (
	"io"
	"os"
)

// Tee copies stdin to stdout and to each named file. -a appends instead of
// truncating.
type teeCmd struct{}

func (teeCmd) Name() string { return "tee" }

func (teeCmd) Run(ec *ExecContext) error {
	o, err := parseOpts(ec.Args[1:], "a", "")
	if err != nil {
		return ec.Fail(2, "tee: %v\n", err)
	}
	flag := os.O_CREATE | os.O_WRONLY | os.O_TRUNC
	if o.set['a'] {
		flag = os.O_CREATE | os.O_WRONLY | os.O_APPEND
	}
	// tee holds every target open at once to multiplex the stream. On a
	// host-backed mount each is a real OS descriptor, so bound the count to keep
	// a single command from exhausting the host's file-descriptor table.
	if len(o.args) > maxTeeTargets {
		return ec.Fail(1, "tee: too many output files (max %d)\n", maxTeeTargets)
	}

	writers := []io.Writer{ec.Stdout}
	exit := 0
	for _, name := range o.args {
		f, oerr := ec.FS.OpenFile(ec.Resolve(name), flag, 0o644)
		if oerr != nil {
			ec.Errorf("tee: %s: %s\n", name, errMsg(oerr))
			exit = 1
			continue
		}
		defer func() { _ = f.Close() }()
		writers = append(writers, f)
	}

	// Stream stdin to every writer so a downstream reader sees data as it
	// arrives and the whole input is not buffered in memory.
	if _, werr := io.Copy(io.MultiWriter(writers...), ec.StdinReader()); werr != nil {
		ec.Errorf("tee: %v\n", werr)
		exit = 1
	}
	return Exit(exit)
}

// maxTeeTargets bounds how many files tee opens concurrently, so it cannot
// exhaust the host's descriptor table on a host-backed mount.
const maxTeeTargets = 64

var Tee Command = teeCmd{}
