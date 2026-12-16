package procinfo

import (
	"bytes"
	"encoding/binary"
	"time"
)

type Process struct {
	PID     int
	Started time.Time
	Env     []string
}

func parseProcArgs2(raw []byte) []string {
	if len(raw) < 4 {
		return nil
	}
	argc := int(binary.LittleEndian.Uint32(raw))
	fields := bytes.Split(raw[4:], []byte{0})
	i := 1
	for i < len(fields) && len(fields[i]) == 0 {
		i++
	}
	i += argc
	var env []string
	for ; i < len(fields) && len(fields[i]) > 0; i++ {
		env = append(env, string(fields[i]))
	}
	return env
}
