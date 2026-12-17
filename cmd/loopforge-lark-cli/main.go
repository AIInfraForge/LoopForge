// This isolated entry point is deliberately separate from the general runner.
package main

import (
	"agentflow/internal/feishucli"
	"os"
)

func main() {
	if feishucli.Execute(os.Args[1:], os.Stdin, os.Stdout) != nil {
		os.Exit(2)
	}
}
