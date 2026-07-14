package sh

import "strings"

// Gunzip decompresses name.gz files (restoring name) or, with no operands,
// decompresses stdin to stdout. Flags: -c write to stdout, -k keep the input.
type gunzipCmd struct{}

func (gunzipCmd) Name() string { return "gunzip" }

func (gunzipCmd) Run(ec *ExecContext) error {
	o, err := parseOpts(ec.Args[1:], "ck", "")
	if err != nil {
		return ec.Fail(2, "gunzip: %v\n", err)
	}
	toStdout, keep := o.set['c'], o.set['k']

	if len(o.args) == 0 {
		data, rerr := readAll(ec)
		if rerr != nil {
			return ec.Fail(1, "gunzip: %v\n", rerr)
		}
		out, derr := gzDecompress(data)
		if derr != nil {
			return ec.Fail(1, "gunzip: %v\n", derr)
		}
		return Exit(boolToExit(writeAll(ec.Stdout, out) != nil))
	}

	exit := 0
	for _, name := range o.args {
		abs := ec.Resolve(name)
		data, rerr := ec.FS.ReadFile(abs)
		if rerr != nil {
			ec.Errorf("gunzip: %s: %s\n", name, errMsg(rerr))
			exit = 1
			continue
		}
		out, derr := gzDecompress(data)
		if derr != nil {
			ec.Errorf("gunzip: %s: %v\n", name, derr)
			exit = 1
			continue
		}
		if toStdout {
			if writeAll(ec.Stdout, out) != nil {
				exit = 1
			}
			continue
		}
		if !strings.HasSuffix(abs, ".gz") {
			ec.Errorf("gunzip: %s: unknown suffix -- ignored\n", name)
			exit = 1
			continue
		}
		if werr := ec.FS.WriteFile(strings.TrimSuffix(abs, ".gz"), out, 0o644); werr != nil {
			ec.Errorf("gunzip: %s: %s\n", name, errMsg(werr))
			exit = 1
			continue
		}
		if !keep {
			_ = ec.FS.Remove(abs)
		}
	}
	return Exit(exit)
}

var Gunzip Command = gunzipCmd{}
