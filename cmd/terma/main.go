package main

import (
	"os"

	"github.com/miradorlabs/terma-cli/internal/agents/builtin"
	"github.com/miradorlabs/terma-cli/internal/cli"
)

var version = "dev"

func main() { os.Exit(cli.New(builtin.Agents, version).Execute()) }
