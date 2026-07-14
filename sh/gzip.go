package sh

// Gzip compresses files (replacing name with name.gz) or, with no operands,
// compresses stdin to stdout. Flags: -c write to stdout, -k keep the input.
type gzipCmd struct{}

func (gzipCmd) Name() string { return "gzip" }

func (gzipCmd) Run(ec *ExecContext) error {
	o, err := parseOpts(ec.Args[1:], "ck", "")
	if err != nil {
		return ec.Fail(2, "gzip: %v\n", err)
	}
	toStdout, keep := o.set['c'], o.set['k']

	if len(o.args) == 0 {
		data, rerr := readAll(ec)
		if rerr != nil {
			return ec.Fail(1, "gzip: %v\n", rerr)
		}
		comp, cerr := gzCompress(data)
		if cerr != nil {
			return ec.Fail(1, "gzip: %v\n", cerr)
		}
		return Exit(boolToExit(writeAll(ec.Stdout, comp) != nil))
	}

	exit := 0
	for _, name := range o.args {
		abs := ec.Resolve(name)
		data, rerr := ec.FS.ReadFile(abs)
		if rerr != nil {
			ec.Errorf("gzip: %s: %s\n", name, errMsg(rerr))
			exit = 1
			continue
		}
		comp, cerr := gzCompress(data)
		if cerr != nil {
			ec.Errorf("gzip: %v\n", cerr)
			exit = 1
			continue
		}
		if toStdout {
			if writeAll(ec.Stdout, comp) != nil {
				exit = 1
			}
			continue
		}
		if werr := ec.FS.WriteFile(abs+".gz", comp, 0o644); werr != nil {
			ec.Errorf("gzip: %s: %s\n", name, errMsg(werr))
			exit = 1
			continue
		}
		if !keep {
			_ = ec.FS.Remove(abs)
		}
	}
	return Exit(exit)
}

// boolToExit maps a failure flag to an exit code.
func boolToExit(failed bool) int {
	if failed {
		return 1
	}
	return 0
}

var Gzip Command = gzipCmd{}
