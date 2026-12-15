package codex

import (
	"bufio"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/pisession"
)

func readCodexLine(br *bufio.Reader, scratch *[]byte) ([]byte, error) {
	line, _, _, err := pisession.ReadLineScratch(br, scratch, codexLineMax)
	return line, err
}
