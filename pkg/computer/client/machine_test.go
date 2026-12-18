package client

import "testing"

func TestHashMachineID(t *testing.T) {
	if hashMachineID("  \n") != "" {
		t.Fatal("an empty machine id hashed to something")
	}
	id := hashMachineID("4C4C4544-0042-3510-8051-B4C04F4E4B32\n")
	if len(id) != 64 {
		t.Fatalf("hash = %q", id)
	}
	if id != hashMachineID("4c4c4544-0042-3510-8051-b4c04f4e4b32") {
		t.Fatal("the same id in another case or with a newline hashed differently")
	}
	if id == hashMachineID("4c4c4544-0042-3510-8051-b4c04f4e4b33") {
		t.Fatal("two ids hashed the same")
	}
}
