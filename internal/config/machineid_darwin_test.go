package config

import (
	"os/exec"
	"testing"
)

func TestParseIOPlatformUUID(t *testing.T) {
	sample := `+-o Root  <class IORegistryEntry, id 0x100000100, retain 25>
  +-o Mac16,1  <class IOPlatformExpertDevice, id 0x100000110, registered, matched, active, busy 0 (512 ms), retain 40>
    {
      "IOPlatformSerialNumber" = "C02TEST12345"
      "IOPlatformUUID" = "191D7C36-4157-501C-BEB9-1703349D5DB6"
    }`
	if got := parseIOPlatformUUID(sample); got != "191D7C36-4157-501C-BEB9-1703349D5DB6" {
		t.Fatalf("parseIOPlatformUUID = %q, want 191D7C36-4157-501C-BEB9-1703349D5DB6", got)
	}
	if got := parseIOPlatformUUID(`"IOPlatformSerialNumber" = "C02TEST12345"`); got != "" {
		t.Fatalf("parseIOPlatformUUID without UUID = %q, want empty", got)
	}
}

func TestPlatformMachineIDOnDarwin(t *testing.T) {
	if _, err := exec.Command("/usr/sbin/ioreg", "-rd1", "-c", "IOPlatformExpertDevice").Output(); err != nil {
		t.Skipf("ioreg unavailable in this environment: %v", err)
	}
	id := normalizeMachineID(platformMachineID())
	if id == "" {
		t.Fatal("platformMachineID returned empty on macOS")
	}
}
