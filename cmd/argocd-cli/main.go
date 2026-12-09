package main

import (
	commands "github.com/cognelis/argocd-cli/native/cli"
	"os"
)

func main() { os.Exit(commands.Run(os.Args[1:])) }
