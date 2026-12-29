// Command faketailscale stands in for tailscale in tests. The machines of the
// tailnet are the folders in FAKE_TAILNET; "file cp" copies into one of them.
// A file <machine>.offline beside the folder makes that machine unreachable.
// FAKE_TAILSCALE_SELF is this machine's name.
// With FAKE_TAILSCALE_FAILS set, every copy fails after half of the file.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

type peer struct {
	HostName, DNSName string
	TailscaleIPs      []string
	UserID            int
	Online            bool
}

func run(args []string) error {
	call := strings.Join(args, " ")
	log, err := os.OpenFile(os.Getenv("FAKE_TAILSCALE_LOG"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	fmt.Fprintln(log, call)
	log.Close()

	tailnet := os.Getenv("FAKE_TAILNET")
	entries, err := os.ReadDir(tailnet)
	if err != nil {
		return fmt.Errorf("tailscale is stopped: %w", err)
	}
	peers := map[string]peer{}
	folders := map[string]peer{}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		_, err := os.Stat(filepath.Join(tailnet, e.Name()+".offline"))
		p := peer{HostName: e.Name(), DNSName: strings.ToLower(e.Name()) + ".example.ts.net.",
			TailscaleIPs: []string{fmt.Sprintf("100.64.0.%d", len(peers)+1)}, UserID: 1, Online: err != nil}
		peers[e.Name()] = p
		folders[p.TailscaleIPs[0]] = p
	}
	if call == "status --json" {
		// A phone of another user with the name of a machine must not get its files.
		peers["stranger"] = peer{HostName: "demo-note", DNSName: "other.example.ts.net.", TailscaleIPs: []string{"100.64.0.99"}, UserID: 2, Online: true}
		name := os.Getenv("FAKE_TAILSCALE_SELF")
		self := peer{HostName: name, DNSName: strings.ToLower(name) + ".example.ts.net.", UserID: 1}
		return json.NewEncoder(os.Stdout).Encode(map[string]any{"BackendState": "Running", "Self": self, "Peer": peers})
	}
	if len(args) != 6 || strings.Join(args[:3], " ") != "file cp --name" {
		return fmt.Errorf("faketailscale does not know %q", call)
	}
	to, ok := folders[strings.TrimSuffix(args[5], ":")]
	if !ok || !to.Online {
		return fmt.Errorf("can't send to %s: node is offline", args[5])
	}
	in, err := os.Open(args[4])
	if err != nil {
		return err
	}
	defer in.Close()
	if os.Getenv("FAKE_TAILSCALE_FAILS") != "" {
		return errors.New("502 Bad Gateway: connection reset by peer")
	}
	for n := 0; ; n++ {
		name := args[3]
		if n > 0 {
			name = fmt.Sprintf("%s (%d)", name, n)
		}
		out, err := os.OpenFile(filepath.Join(tailnet, to.HostName, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return err
		}
		_, err = io.Copy(out, in)
		return errors.Join(err, out.Close())
	}
}
