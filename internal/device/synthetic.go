package device

import "slices"

// Fixtures gives the test driver and tagged CLI the same synthetic devices,
// without reading the host machine's private settings.
func Fixtures() []Device {
	list := slices.Clone(kept)
	for i, d := range list {
		switch d.Name {
		case "redmi":
			list[i].Serial = "TESTPHONE0000001"
			list[i].Address = "100.64.9.19:5555"
		case "tcl":
			list[i].Address = "10.123.45.56:5555"
		case "firestick":
			list[i].Address = "10.123.45.30:5555"
		}
	}
	return list
}
