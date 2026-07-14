package sheena_test

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/goccy/sheena"
	"github.com/goccy/sheena/fs"
	"github.com/goccy/sheena/sh"
)

// ExampleSandbox shows the basic flow: allow commands, seed files, run, read.
func ExampleSandbox() {
	sb, _ := sheena.New(sheena.Policy{
		Command: sheena.CommandPolicy{Allow: []sh.Command{sh.Grep}},
		FS:      fs.Mem().Seed(map[string]string{"/data/users.txt": "alice\nbob\ncarol\n"}),
	})
	r, _ := sb.ExecBash(context.Background(), "grep -c '' /data/users.txt")
	fmt.Print(r.Stdout)
	// Output:
	// 3
}

// ExampleSandbox_CallTool shows the SDK-neutral tool surface. echo is a shell
// builtin, so this works even with no commands allowed.
func ExampleSandbox_CallTool() {
	sb, _ := sheena.New(sheena.Policy{})
	for _, tool := range sb.Tools() {
		fmt.Println("tool:", tool.Name)
	}
	r, _ := sb.CallTool(context.Background(), "bash", json.RawMessage(`{"command":"echo hello from sheena"}`))
	fmt.Print(r.Stdout)
	// Output:
	// tool: bash
	// hello from sheena
}

// ExampleSandbox_isolatedFilesystem shows that writes go to the sandbox's
// in-memory filesystem, never the host.
func ExampleSandbox_isolatedFilesystem() {
	sb, _ := sheena.New(sheena.Policy{
		Command: sheena.CommandPolicy{Allow: []sh.Command{sh.Mkdir, sh.Cat}},
	})
	r, _ := sb.ExecBash(context.Background(), "mkdir -p /tmp && echo secret > /tmp/data.txt && cat /tmp/data.txt")
	fmt.Print(r.Stdout)
	// Output:
	// secret
}

// ExampleSandbox_pathTraversalBlocked shows that ".." cannot escape the sandbox
// namespace: the host's /etc/passwd is simply not present.
func ExampleSandbox_pathTraversalBlocked() {
	sb, _ := sheena.New(sheena.Policy{
		Command: sheena.CommandPolicy{Allow: []sh.Command{sh.Cat}, WorkDir: "/work"},
		FS:      fs.Mem().Seed(map[string]string{"/work/note.txt": "hi"}),
	})
	r, _ := sb.ExecBash(context.Background(), "cat ../../../etc/passwd")
	fmt.Printf("exit=%d\n", r.ExitCode)
	fmt.Print(r.Stderr)
	// Output:
	// exit=1
	// cat: ../../../etc/passwd: No such file or directory
}

// ExampleSandbox_textProcessing shows a multi-command pipeline over the
// text-processing tools.
func ExampleSandbox_textProcessing() {
	sb, _ := sheena.New(sheena.Policy{
		Command: sheena.CommandPolicy{Allow: []sh.Command{sh.Sort, sh.Uniq, sh.Head}},
		FS:      fs.Mem().Seed(map[string]string{"/log.txt": "bob\nalice\nbob\ncarol\nalice\nbob\n"}),
	})
	r, _ := sb.ExecBash(context.Background(), "sort /log.txt | uniq -c | sort -rn | head -n 1")
	fmt.Print(r.Stdout)
	// Output:
	//       3 bob
}

// ExampleSandbox_customCommand shows a user-defined command. It runs under the
// same sandbox constraints as the built-ins (its ExecContext exposes only the
// policy-bound filesystem, network, and streams) and is callable from bash.
func ExampleSandbox_customCommand() {
	greet := sh.NewCommandFunc("greet", func(ec *sh.ExecContext) error {
		fmt.Fprintf(ec.Stdout, "hello, %s\n", ec.Args[1])
		return nil
	})
	sb, _ := sheena.New(sheena.Policy{
		Command: sheena.CommandPolicy{Allow: []sh.Command{greet, sh.Sort}},
	})
	r, _ := sb.ExecBash(context.Background(), "greet world; echo bye | sort")
	fmt.Print(r.Stdout)
	// Output:
	// hello, world
	// bye
}

// ExampleSandbox_noHostCommands shows that only allowed commands are available;
// host binaries are never executed.
func ExampleSandbox_noHostCommands() {
	sb, _ := sheena.New(sheena.Policy{})
	r, _ := sb.ExecBash(context.Background(), "curl http://example.com")
	fmt.Printf("exit=%d\n", r.ExitCode)
	fmt.Print(r.Stderr)
	// Output:
	// exit=127
	// curl: command not found
}
