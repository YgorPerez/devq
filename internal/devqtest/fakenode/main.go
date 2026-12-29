// Command fakenode stands in for the Node that runs agent-device. Its daemon is
// the file daemon.json in the state folder. It appends each call to the file
// named by FAKE_NODE_LOG.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
)

func main() {
	state := os.Getenv("AGENT_DEVICE_STATE_DIR")
	line, err := json.Marshal(map[string]any{
		"args":  os.Args[1:],
		"state": state,
		"port":  os.Getenv("ANDROID_ADB_SERVER_PORT"),
		"allow": os.Getenv("AGENT_DEVICE_ANDROID_DEVICE_ALLOWLIST"),
		"url":   os.Getenv("AGENT_DEVICE_DAEMON_BASE_URL"),
	})
	if err == nil {
		var f *os.File
		if f, err = os.OpenFile(os.Getenv("FAKE_NODE_LOG"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
			_, err = f.Write(append(line, '\n'))
			f.Close()
		}
	}
	daemon := filepath.Join(state, "daemon.json")
	if err == nil {
		if slices.Contains(os.Args, "stop") {
			err = os.Remove(daemon)
		} else {
			err = os.WriteFile(daemon, []byte("{}"), 0o600)
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "fakenode:", err)
		os.Exit(1)
	}
	fmt.Println("agent-device ran")
}
