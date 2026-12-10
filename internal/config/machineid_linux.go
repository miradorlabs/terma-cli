package config

import "os"

var linuxMachineIDPaths = []string{
	"/etc/machine-id",
	"/var/lib/dbus/machine-id",
}

func platformMachineID() string {
	return readFirstMachineIDFile(linuxMachineIDPaths...)
}

func readFirstMachineIDFile(paths ...string) string {
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		if id := normalizeMachineID(string(data)); id != "" {
			return id
		}
	}
	return ""
}
