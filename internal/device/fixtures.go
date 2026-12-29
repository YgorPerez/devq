//go:build devqtest

package device

// Only the fake device harness has built-in addresses.
func init() {
	for i, d := range kept {
		switch d.Name {
		case "redmi":
			kept[i].Serial = "TESTPHONE0000001"
			kept[i].Address = "100.64.9.19:5555"
		case "tcl":
			kept[i].Address = "10.123.45.56:5555"
		case "firestick":
			kept[i].Address = "10.123.45.30:5555"
		}
	}
}
