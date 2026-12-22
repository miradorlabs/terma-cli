package opencode

import "github.com/miradorlabs/terma-cli/internal/coach"

func runCommand(args []string) bool { return coach.SubcommandAfter(args, name, "run") }
