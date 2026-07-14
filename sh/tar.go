package sh

import (
	"archive/tar"
	"bytes"
	"fmt"
	"io"
	"path"
	"strings"
)

// Tar creates, extracts, or lists tar archives over the virtual filesystem.
// Supported flags: c/x/t (mode), f FILE (archive), z (gzip), v (verbose),
// C DIR (base directory).
type tarCmd struct{}

func (tarCmd) Name() string { return "tar" }

type tarOpts struct {
	mode           byte // 'c', 'x', or 't'
	gz, verbose    bool
	archive, chdir string
	members        []string
}

func (tarCmd) Run(ec *ExecContext) error {
	o, err := parseTarArgs(ec.Args[1:])
	if err != nil {
		return ec.Fail(2, "tar: %v\n", err)
	}
	if o.chdir == "" {
		o.chdir = ec.Dir
	}
	switch o.mode {
	case 'c':
		return tarCreate(ec, o)
	case 'x':
		return tarExtract(ec, o)
	case 't':
		return tarList(ec, o)
	default:
		return ec.Fail(2, "tar: you must specify one of -c, -x, -t\n")
	}
}

func parseTarArgs(args []string) (tarOpts, error) {
	var o tarOpts
	i := 0
	for i < len(args) {
		a := args[i]
		cluster := strings.HasPrefix(a, "-")
		if i == 0 && !cluster && isTarCluster(a) {
			cluster = true
			a = "-" + a
		}
		if !cluster {
			o.members = append(o.members, a)
			i++
			continue
		}
		for _, c := range a[1:] {
			switch c {
			case 'c', 'x', 't':
				o.mode = byte(c)
			case 'z':
				o.gz = true
			case 'v':
				o.verbose = true
			case 'f':
				i++
				if i < len(args) {
					o.archive = args[i]
				}
			case 'C':
				i++
				if i < len(args) {
					o.chdir = args[i]
				}
			default:
				return o, fmt.Errorf("invalid option -- '%c'", c)
			}
		}
		i++
	}
	return o, nil
}

func isTarCluster(s string) bool {
	for _, c := range s {
		if !strings.ContainsRune("cxtzvfC", c) {
			return false
		}
	}
	return s != ""
}

func tarCreate(ec *ExecContext, o tarOpts) error {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	exit := 0
	for _, m := range o.members {
		if err := tarAddPath(ec, tw, o.chdir, m); err != nil {
			ec.Errorf("tar: %s: %s\n", m, errMsg(err))
			exit = 1
		}
	}
	if err := tw.Close(); err != nil {
		return ec.Fail(1, "tar: %v\n", err)
	}
	out := buf.Bytes()
	if o.gz {
		comp, err := gzCompress(out)
		if err != nil {
			return ec.Fail(1, "tar: %v\n", err)
		}
		out = comp
	}
	if o.archive == "" || o.archive == "-" {
		if writeAll(ec.Stdout, out) != nil {
			return Exit(1)
		}
		return Exit(exit)
	}
	if err := ec.FS.WriteFile(ec.Resolve(o.archive), out, 0o644); err != nil {
		return ec.Fail(1, "tar: %s: %s\n", o.archive, errMsg(err))
	}
	return Exit(exit)
}

func tarAddPath(ec *ExecContext, tw *tar.Writer, base, name string) error {
	abs := ec.Resolve(joinDisp(base, name))
	info, err := ec.FS.Stat(abs)
	if err != nil {
		return err
	}
	hdr := &tar.Header{Name: name, Mode: 0o644, ModTime: info.ModTime()}
	if info.IsDir() {
		hdr.Typeflag = tar.TypeDir
		hdr.Name = name + "/"
		hdr.Mode = 0o755
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		entries, rerr := ec.FS.ReadDir(abs)
		if rerr != nil {
			return rerr
		}
		for _, e := range entries {
			if err := tarAddPath(ec, tw, base, joinDisp(name, e.Name())); err != nil {
				return err
			}
		}
		return nil
	}
	data, rerr := ec.FS.ReadFile(abs)
	if rerr != nil {
		return rerr
	}
	hdr.Typeflag = tar.TypeReg
	hdr.Size = int64(len(data))
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	return writeAll(tw, data)
}

func tarReader(ec *ExecContext, o tarOpts) (*tar.Reader, error) {
	var data []byte
	if o.archive == "" || o.archive == "-" {
		d, err := readAll(ec)
		if err != nil {
			return nil, err
		}
		data = d
	} else {
		d, err := ec.FS.ReadFile(ec.Resolve(o.archive))
		if err != nil {
			return nil, err
		}
		data = d
	}
	if o.gz {
		d, err := gzDecompress(data)
		if err != nil {
			return nil, err
		}
		data = d
	}
	return tar.NewReader(bytes.NewReader(data)), nil
}

func tarExtract(ec *ExecContext, o tarOpts) error {
	tr, err := tarReader(ec, o)
	if err != nil {
		return ec.Fail(1, "tar: %s\n", errMsg(err))
	}
	root := ec.Resolve(o.chdir)
	exit := 0
	for {
		hdr, nerr := tr.Next()
		if nerr == io.EOF {
			break
		}
		if nerr != nil {
			return ec.Fail(1, "tar: %v\n", nerr)
		}
		target := ec.Resolve(joinDisp(o.chdir, hdr.Name))
		// Reject members whose path (after "..") escapes the extraction
		// directory. This cannot reach the host (Clean roots at "/"), but it must
		// not overwrite unrelated sandbox files either.
		prefix := root
		if prefix != "/" {
			prefix += "/"
		}
		if target != root && !strings.HasPrefix(target, prefix) {
			ec.Errorf("tar: %s: refusing to extract outside %s\n", hdr.Name, o.chdir)
			exit = 1
			continue
		}
		if o.verbose {
			fmt.Fprintln(ec.Stdout, hdr.Name)
		}
		if hdr.Typeflag == tar.TypeDir {
			if err := ec.FS.MkdirAll(target, 0o755); err != nil {
				return ec.Fail(1, "tar: %s\n", errMsg(err))
			}
			continue
		}
		if err := ec.FS.MkdirAll(path.Dir(target), 0o755); err != nil {
			return ec.Fail(1, "tar: %s\n", errMsg(err))
		}
		data, rerr := readCapped(tr, maxDecompressedBytes)
		if rerr != nil {
			return ec.Fail(1, "tar: %v\n", rerr)
		}
		if err := ec.FS.WriteFile(target, data, 0o644); err != nil {
			return ec.Fail(1, "tar: %s\n", errMsg(err))
		}
	}
	return Exit(exit)
}

func tarList(ec *ExecContext, o tarOpts) error {
	tr, err := tarReader(ec, o)
	if err != nil {
		return ec.Fail(1, "tar: %s\n", errMsg(err))
	}
	for {
		hdr, nerr := tr.Next()
		if nerr == io.EOF {
			break
		}
		if nerr != nil {
			return ec.Fail(1, "tar: %v\n", nerr)
		}
		fmt.Fprintln(ec.Stdout, hdr.Name)
	}
	return nil
}

var Tar Command = tarCmd{}
