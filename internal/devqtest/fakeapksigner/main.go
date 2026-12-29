package main

import (
	"fmt"
	"os"
	"strings"
)

func main() {
	if os.Getenv("FAKE_UNSIGNED") != "" {
		os.Exit(1)
	}
	fmt.Println("Signer #1 certificate SHA-256 digest: " + strings.Repeat("a", 64))
}
