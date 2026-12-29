package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func main() {
	if os.Getenv("ANDROID_SERIAL") == "" || os.Getenv("ANDROID_ADB_SERVER_PORT") == "" {
		os.Exit(1)
	}
	if path := os.Getenv("FAKE_REMOTE_PRESS"); path != "" {
		if err := os.WriteFile(path, []byte("EV_KEY KEY_PLAY DOWN"), 0600); err != nil {
			os.Exit(1)
		}
		time.Sleep(time.Second)
	}
	if dir := os.Getenv("FAKE_PAIR_DIR"); dir != "" {
		name := os.Args[1]
		marker := filepath.Join(dir, "paired")
		if os.Getenv("DEVQ_PEER_SERIAL") != "" || os.Getenv("DEVQ_PEER_PORT") != "" {
			os.Exit(1)
		}
		if os.Args[2] == "redmi" {
			var peer struct {
				Serial string
				Port   int
			}
			if json.NewDecoder(os.Stdin).Decode(&peer) != nil || strings.ReplaceAll(peer.Serial, ":", "_") != os.Getenv("FAKE_EXPECT_PEER") || peer.Port <= 0 || peer.Port == 1234 {
				os.Exit(1)
			}
			fmt.Fprintln(os.Stdout, peer.Serial)
			fmt.Fprintln(os.Stderr, os.Getenv("ANDROID_SERIAL"))
			file, err := os.OpenFile(marker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if err != nil || file.Close() != nil {
				os.Exit(1)
			}
			return
		}
		data, err := os.ReadFile(filepath.Join(dir, name))
		var facts map[string]any
		if err != nil || json.Unmarshal(data, &facts) != nil {
			os.Exit(1)
		}
		if _, err := os.Stat(marker); err == nil {
			facts["pairing"] = true
			facts["peer"] = map[string]string{"tcl": "redmi", "redmi": "tcl"}[name]
		}
		if err := json.NewEncoder(os.Stdout).Encode(facts); err != nil {
			os.Exit(1)
		}
		return
	}
	fmt.Println(os.Getenv("FAKE_FACTS"))
}
