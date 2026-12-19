// Command kubectl-kap is the kubectl plugin of the Kube Agent Platform. With
// the binary on the PATH, it runs as "kubectl kap".
package main

import (
	"os"

	"github.com/MinhQuang02/kube-agent-platform/internal/cli"
)

func main() {
	os.Exit(cli.Execute(os.Args[1:], os.Stdout, os.Stderr))
}
