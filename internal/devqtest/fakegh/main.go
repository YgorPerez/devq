// Command fakegh stands in for the GitHub CLI. It knows one account, YgorPerez,
// whose token is FAKE_GH_TOKEN, and answers only "auth token" for it, as the
// real one does. It appends each call to the file named by FAKE_GH_LOG.
package main

import (
	"fmt"
	"os"
	"strings"
)

func main() {
	call := strings.Join(os.Args[1:], " ")
	f, err := os.OpenFile(os.Getenv("FAKE_GH_LOG"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err == nil {
		_, err = fmt.Fprintln(f, call)
		f.Close()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "fakegh:", err)
		os.Exit(1)
	}
	host, asked := strings.CutPrefix(call, "auth token --user YgorPerez --hostname ")
	token := os.Getenv("FAKE_GH_TOKEN")
	if !asked || token == "" {
		fmt.Fprintln(os.Stderr, "no oauth token found for", host, "account YgorPerez")
		os.Exit(1)
	}
	fmt.Println(token)
}
