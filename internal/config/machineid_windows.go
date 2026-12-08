package config

import (
	"strings"

	"golang.org/x/sys/windows/registry"
)

const windowsCryptographyKey = `SOFTWARE\Microsoft\Cryptography`

func platformMachineID() string {
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, windowsCryptographyKey, registry.QUERY_VALUE|registry.WOW64_64KEY)
	if err != nil {
		return ""
	}
	defer func() { _ = key.Close() }()
	id, _, err := key.GetStringValue("MachineGuid")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(id)
}
