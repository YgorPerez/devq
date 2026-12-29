package guard

import (
	"os"
	"slices"
	"strings"
)

// call is one adb command line, read the way adb reads it
// (client/commandline.cpp, adb_commandline).
type call struct {
	server  []string // -H, -P, -L with their values, to ask the same server
	serial  *string  // -s or ANDROID_SERIAL
	id      string   // -t
	kind    string   // -d is "usb", -e is "local"
	command string
	args    []string // after the command
	waits   bool     // a wait-for-... came before the command
	serves  bool     // this call becomes an adb server
	port    string   // of the server it talks to
}

func readCall(args []string) call {
	var c call
	var host, port, socket string
	// value takes the value of a flag written as "-Pvalue" or "-P value".
	value := func(flag string) string {
		if len(args[0]) > len(flag) {
			return args[0][len(flag):]
		}
		if len(args) < 2 {
			return "" // adb refuses the call itself
		}
		args = args[1:]
		return args[0]
	}
options:
	for ; len(args) > 0; args = args[1:] {
		arg := args[0]
		switch {
		case arg == "server", arg == "nodaemon", arg == "fork-server":
			c.serves = true
		case arg == "-a", arg == "--exit-on-write-error":
		case arg == "--reply-fd", arg == "--one-device":
			value(arg)
		case arg == "-d":
			c.kind = "usb"
		case arg == "-e":
			c.kind = "local"
		case strings.HasPrefix(arg, "-s"):
			serial := value("-s")
			c.serial = &serial
		case strings.HasPrefix(arg, "-t"):
			c.id = value("-t")
		case strings.HasPrefix(arg, "-H"):
			host = value("-H")
			c.server = append(c.server, "-H", host)
		case strings.HasPrefix(arg, "-P"):
			port = value("-P")
			c.server = append(c.server, "-P", port)
		case arg == "-L":
			socket = value("-L")
			c.server = append(c.server, "-L", socket)
		default:
			break options
		}
	}
	if len(c.server) == 0 {
		socket = os.Getenv("ADB_SERVER_SOCKET")
	}
	if port == "" {
		port = os.Getenv("ANDROID_ADB_SERVER_PORT")
	}
	if socket != "" {
		port = socket[strings.LastIndex(socket, ":")+1:]
	}
	c.port = port
	if serial, ok := os.LookupEnv("ANDROID_SERIAL"); ok && c.serial == nil && c.kind == "" {
		c.serial = &serial
	}
	if len(args) > 0 && strings.HasPrefix(args[0], "wait-for-") {
		c.waits = true
		args = args[1:]
	}
	if len(args) > 0 {
		c.command, c.args = args[0], args[1:]
	}
	return c
}

// reachesDevice says whether the call goes to a device, rather than to the
// server or nowhere. An unknown command counts as one that does.
func (c call) reachesDevice() bool {
	if c.waits {
		return true
	}
	first := ""
	if len(c.args) > 0 {
		first = c.args[0]
	}
	switch c.command {
	case "emu":
		// Without a serial it only ever looks for an emulator.
		return c.serial != nil
	case "forward":
		return first != "--list"
	case "reconnect":
		return first != "offline"
	}
	return !slices.Contains([]string{
		"", "devices", "connect", "disconnect", "pair", "kill-server", "start-server", "mdns", "keygen",
		"pubkey", "track-devices", "server-status", "host-features", "raw",
		"help", "--help", "/?", "version", "--version", "inc-server",
	}, c.command)
}
