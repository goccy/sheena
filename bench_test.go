package sheena_test

import (
	"context"
	"testing"

	"github.com/goccy/sheena"
	"github.com/goccy/sheena/fs"
	"github.com/goccy/sheena/sh"
)

func corePolicy() sheena.Policy {
	return sheena.Policy{Command: sheena.CommandPolicy{Allow: sh.Core()}}
}

// BenchmarkNew measures sandbox construction cost — the "spin up many
// instances" claim. Watch allocs/op and B/op, not just ns/op.
func BenchmarkNew(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		if _, err := sheena.New(corePolicy()); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkNewSeeded measures construction with a seeded filesystem.
func BenchmarkNewSeeded(b *testing.B) {
	files := map[string]string{"/a.txt": "hello", "/b.txt": "world", "/dir/c.txt": "!"}
	b.ReportAllocs()
	for b.Loop() {
		p := corePolicy()
		p.FS = fs.Mem().Seed(files)
		if _, err := sheena.New(p); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkExecBashTrivial isolates parse + interp + dispatch overhead using a
// no-op builtin.
func BenchmarkExecBashTrivial(b *testing.B) {
	sb, _ := sheena.New(corePolicy())
	ctx := context.Background()
	b.ReportAllocs()
	for b.Loop() {
		if _, err := sb.ExecBash(ctx, "true"); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkExecBashPipeline measures a representative multi-command pipeline.
func BenchmarkExecBashPipeline(b *testing.B) {
	p := corePolicy()
	p.FS = fs.Mem().Seed(map[string]string{"/a.txt": "hello\nworld\nhello\n"})
	sb, _ := sheena.New(p)
	ctx := context.Background()
	b.ReportAllocs()
	for b.Loop() {
		if _, err := sb.ExecBash(ctx, "cat a.txt | grep hello | wc -l"); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkExecBashParallel confirms throughput under concurrency: many tool
// calls on one host must not contend on a global lock.
func BenchmarkExecBashParallel(b *testing.B) {
	p := corePolicy()
	p.FS = fs.Mem().Seed(map[string]string{"/a.txt": "hello\nworld\n"})
	sb, _ := sheena.New(p)
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		ctx := context.Background()
		for pb.Next() {
			if _, err := sb.ExecBash(ctx, "cat a.txt | grep world"); err != nil {
				b.Fatal(err)
			}
		}
	})
}

// BenchmarkLifecycle measures a full per-tool-call lifecycle: construct a fresh
// sandbox and run one command, the shape of an agent host handling many
// independent tool calls.
func BenchmarkLifecycle(b *testing.B) {
	ctx := context.Background()
	files := map[string]string{"/a.txt": "x"}
	b.ReportAllocs()
	for b.Loop() {
		p := corePolicy()
		p.FS = fs.Mem().Seed(files)
		sb, err := sheena.New(p)
		if err != nil {
			b.Fatal(err)
		}
		if _, err := sb.ExecBash(ctx, "cat a.txt"); err != nil {
			b.Fatal(err)
		}
	}
}
