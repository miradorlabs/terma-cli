package codex

import "github.com/miradorlabs/terma-cli/internal/coach"

func execRun(args []string) bool { return coach.SubcommandAfter(args, name, "exec", "e") }
