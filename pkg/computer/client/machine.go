package client

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// machineSalt keeps the hash from matching the same machine id hashed by
// anything else.
const machineSalt = "helloseal-bridge machine:"

// MachineID is this machine's id for pairing (bridge.DeviceStartRequest):
// the system's own id (/etc/machine-id on Linux, IOPlatformUUID on macOS,
// MachineGuid on Windows) hashed, so the raw id never leaves the machine.
// "" when the system has none.
func MachineID() string {
	return hashMachineID(systemMachineID())
}

func hashMachineID(raw string) string {
	raw = strings.ToLower(strings.TrimSpace(raw))
	if raw == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(machineSalt + raw))
	return hex.EncodeToString(sum[:])
}
