package claude

import (
	"bufio"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/pisession"
)

func readLineSlice(br *bufio.Reader, scratch *[]byte) ([]byte, error) {
	line, _, _, err := pisession.ReadLineScratch(br, scratch, claudeLineMax)
	return line, err
}
