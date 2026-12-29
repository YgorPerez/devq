// Command fakeadb stands in for adb in tests. It appends each call it gets, as
// one JSON line, to the file named by FAKE_ADB_LOG, and then acts as adb would
// for the few commands below. Every other command does nothing.
//
// FAKE_ADB_DEVICES and FAKE_ADB_MDNS are the lines that "devices" and "mdns
// services" list. Text after the program's own bytes is its version, so a test
// makes a newer adb by appending to a copy. With FAKE_ADB_SILENT set, "devices"
// waits for a server that never answers.
//
// With FAKE_DEVICES set, calls to a server port act on the devices in that
// folder instead; see device.go.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strconv"
	"syscall"
	"time"

	"github.com/YgorPerez/devq/internal/proc"
)

func main() {
	line, err := json.Marshal(map[string]any{
		"args":         os.Args[1:],
		"serial":       os.Getenv("ANDROID_SERIAL"),
		"version":      version(),
		"auto_connect": os.Getenv("ADB_MDNS_AUTO_CONNECT"),
		"port":         os.Getenv("ANDROID_ADB_SERVER_PORT"),
		"usb":          os.Getenv("ADB_USB"),
	})
	if err == nil {
		err = appendLine(os.Getenv("FAKE_ADB_LOG"), line)
	}
	if err != nil {
		fail(err)
	}
	if onDevice() {
		return
	}
	i := slices.IndexFunc(os.Args, func(arg string) bool {
		return slices.Contains([]string{"version", "devices", "mdns", "start-server", "shell", "logcat", "fake-server"}, arg)
	})
	if i < 0 {
		return
	}
	args := os.Args[i+1:]
	switch os.Args[i] {
	case "version":
		self, err := os.Executable()
		if err != nil {
			fail(err)
		}
		fmt.Printf("Android Debug Bridge version 1.0.41\nVersion %s\nInstalled as %s\n", version(), self)
	case "devices":
		if os.Getenv("FAKE_ADB_SILENT") != "" {
			time.Sleep(time.Minute)
			return
		}
		startServer(os.Stdout)
		fmt.Printf("List of devices attached\n%s\n\n", os.Getenv("FAKE_ADB_DEVICES"))
	case "mdns":
		fmt.Printf("List of discovered mdns services\n%s\n", os.Getenv("FAKE_ADB_MDNS"))
	case "shell":
		shell(args)
	case "logcat":
		logcat()
	case "start-server":
		startServer(nil)
	case "fake-server":
		serve(args[0])
	}
}

// shell copies its input to its output, says something on stderr and ends with
// the exit code it was given.
func shell(args []string) {
	if _, err := io.Copy(os.Stdout, os.Stdin); err != nil {
		fail(err)
	}
	if len(args) == 2 && args[0] == "exit" {
		code, err := strconv.Atoi(args[1])
		if err != nil {
			fail(err)
		}
		fmt.Fprintln(os.Stderr, "from the device")
		os.Exit(code)
	}
}

// logcat runs until it is told to stop, and then ends with 42.
func logcat() {
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	fmt.Println("ready")
	select {
	case <-stop:
		fmt.Println("stopped")
		os.Exit(42)
	case <-time.After(time.Minute):
	}
}

// startServer leaves a server behind, as adb does, when FAKE_ADB_SERVER names it.
// The server keeps out open.
func startServer(out io.Writer) {
	name := os.Getenv("FAKE_ADB_SERVER")
	if name == "" {
		return
	}
	self, err := os.Executable()
	if err != nil {
		fail(err)
	}
	server := exec.Command(self, "fake-server", name)
	server.Stdout = out
	proc.Hide(server)
	if err := server.Start(); err != nil {
		fail(err)
	}
}

// serve answers the file <name>.ask with the file <name>.answer, and ends.
func serve(name string) {
	for range 3000 {
		if _, err := os.Stat(name + ".ask"); err == nil {
			if err := os.WriteFile(name+".answer", nil, 0o600); err != nil {
				fail(err)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func version() string {
	self, err := os.Executable()
	if err != nil {
		fail(err)
	}
	data, err := os.ReadFile(self)
	if err != nil {
		return "unknown" // the file is being renamed right now
	}
	mark := []byte("\nfake adb " + "version ")
	if i := bytes.LastIndex(data, mark); i >= 0 {
		return string(data[i+len(mark):])
	}
	return "none"
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "fakeadb:", err)
	os.Exit(1)
}

func appendLine(path string, line []byte) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(append(line, '\n')); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
