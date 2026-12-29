package main

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/YgorPerez/devq/internal/devqtest/fakedevice"
	"github.com/YgorPerez/devq/internal/filelock"
	"github.com/YgorPerez/devq/internal/proc"
)

// onDevice acts as an adb whose server port is given, on the devices of
// FAKE_DEVICES. A server is a process that listens on its port and a folder with
// one file per device it is connected to. It says whether the call was one.
func onDevice() bool {
	root := os.Getenv("FAKE_DEVICES")
	if len(os.Args) == 3 && os.Args[1] == "device-lock" {
		holdLock(fakedevice.Folder(os.Args[2]))
		return true
	}
	port, serial, usb := os.Getenv("ANDROID_ADB_SERVER_PORT"), os.Getenv("ANDROID_SERIAL"), ""
	args := os.Args[1:]
	for len(args) > 1 && strings.HasPrefix(args[0], "-") {
		switch args[0] {
		case "-P":
			port = args[1]
		case "-s":
			serial = args[1]
		case "--one-device":
			usb = args[1]
		}
		args = args[2:]
	}
	if root == "" || port == "" || len(args) == 0 || args[0] == "version" {
		return false
	}
	connected := filepath.Join(root, "server-"+port)
	if slices.Contains(args, "server") && slices.Contains(args, "nodaemon") {
		runServer(root, connected, port, usb)
		return true
	}
	c, err := net.Dial("tcp", "127.0.0.1:"+port)
	if err != nil {
		fail(fmt.Errorf("no server on port %s", port)) // adb would start an ordinary one
	}
	c.Close()
	if args[0] == "mdns" {
		return false
	}
	if args[0] == "connect" {
		serial = args[1]
		if !fakedevice.At(root, serial).Online() {
			fmt.Printf("failed to connect to %s\n", serial)
			return true
		}
		if err := os.WriteFile(filepath.Join(connected, fakedevice.Name(serial)), nil, 0o600); err != nil {
			fail(err)
		}
		fmt.Printf("connected to %s\n", serial)
		return true
	}
	if args[0] == "devices" {
		fmt.Println("List of devices attached")
		entries, err := os.ReadDir(connected)
		if err != nil {
			fail(err)
		}
		for i, e := range entries {
			fmt.Printf("%s device product:x model:x device:x transport_id:%d\n", strings.ReplaceAll(e.Name(), "_", ":"), i+1)
		}
		return true
	}
	d := fakedevice.At(root, serial)
	if _, err := os.Stat(filepath.Join(connected, fakedevice.Name(serial))); err != nil || !d.Online() {
		fail(fmt.Errorf("device '%s' not found", serial))
	}
	switch args[0] {
	case "get-state":
		if reason := d.Get("state-error"); reason != "" {
			fail(errors.New(reason))
		}
		fmt.Println("device")
	case "disconnect":
	case "shell":
		if args[1] == "-T" {
			args = args[1:]
		}
		deviceShell(d, strings.Join(args[1:], " "), !strings.Contains(serial, ":"))
	default:
		fail(fmt.Errorf("the fake device does not know %q", args))
	}
	return true
}

func runServer(root, connected, port, usb string) {
	if err := errors.Join(os.RemoveAll(connected), os.MkdirAll(connected, 0o700)); err != nil {
		fail(err)
	}
	if usb != "" && fakedevice.At(root, usb).Online() {
		if err := os.WriteFile(filepath.Join(connected, usb), nil, 0o600); err != nil {
			fail(err)
		}
	}
	// Whoever finds the port open finds the devices too.
	l, err := net.Listen("tcp", "127.0.0.1:"+port)
	if err != nil {
		fail(err)
	}
	for {
		c, err := l.Accept()
		if err != nil {
			fail(err)
		}
		c.Close()
	}
}

func deviceShell(d fakedevice.Folder, script string, usb bool) {
	switch {
	case script == "sleep 12":
		d.Set("sleeping", "yes")
		time.Sleep(12 * time.Second)
	case strings.HasPrefix(script, ": devq-lock"):
		// The device's side outlives this client, as a shell on the device does.
		self, err := os.Executable()
		if err != nil {
			fail(err)
		}
		cmd := exec.Command(self, "device-lock", string(d))
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		proc.Hide(cmd)
		if err := cmd.Run(); err != nil {
			os.Exit(max(1, cmd.ProcessState.ExitCode()))
		}
	case strings.HasSuffix(script, "/devq.visit"):
		d.Set("visit", "")
	case strings.HasPrefix(script, ": devq-visited"):
		if d.Get("stall-visit") != "" {
			d.Set("checking-visit", "yes")
			time.Sleep(90 * time.Second)
		}
		fmt.Print(visit(d))
		if d.Get("delay-identity") != "" {
			d.Set("visit-checked", "yes")
		}
	case strings.HasPrefix(script, ": devq-watch"):
		watch(d, usb)
	case strings.HasPrefix(script, ": devq-identity"):
		if d.Get("delay-identity") != "" {
			for start := time.Now(); d.Get("visit-checked") == ""; time.Sleep(10 * time.Millisecond) {
				if time.Since(start) > 15*time.Second {
					fail(errors.New("the holder never checked the visit marker"))
				}
			}
		}
		fmt.Print(d.Get("id"))
	case strings.HasPrefix(script, ": devq-probe"):
		if reason := d.Get("probe-error"); reason != "" {
			fail(errors.New(reason))
		}
		for _, m := range regexp.MustCompile(`echo '#(\w+)'`).FindAllStringSubmatch(script, -1) {
			fmt.Printf("#%s\n%s", m[1], section(d, m[1], usb))
		}
	default:
		fmt.Print(d.Run(script))
	}
}

// section is one part of the answer to a probe.
func section(d fakedevice.Folder, name string, usb bool) string {
	switch name {
	case "clock":
		closed := ""
		if info, err := os.Stat(d.Path("closed")); err == nil {
			closed = strconv.FormatInt(info.ModTime().Unix(), 10)
		}
		now := time.Now()
		return fmt.Sprintf("%d.%09d\n%s\n", now.Unix(), now.Nanosecond(), closed)
	case "net":
		own := "   3: 382D7B0A:15B3 0A2D7B0A:C001 01 00000000:00000000\n"
		if usb {
			own = ""
		}
		return own + others(d) + d.Get("net") + visit(d)
	}
	return d.Get(name)
}

// others are the connections of the adb servers of other machines.
func others(d fakedevice.Folder) string {
	var out strings.Builder
	servers, _ := filepath.Glob(filepath.Join(filepath.Dir(string(d)), "server-*", filepath.Base(string(d))))
	for _, s := range servers {
		_, port, _ := strings.Cut(filepath.Base(filepath.Dir(s)), "-")
		if port == os.Getenv("ANDROID_ADB_SERVER_PORT") {
			continue
		}
		if c, err := net.DialTimeout("tcp", "127.0.0.1:"+port, 100*time.Millisecond); err == nil {
			c.Close()
			out.WriteString("   4: 382D7B0A:15B3 572D7B0A:C002 01 00000000:00000000\n")
		}
	}
	return out.String()
}

func visit(d fakedevice.Folder) string {
	if info, err := os.Stat(d.Path("visit")); err == nil && time.Since(info.ModTime()) < 20*time.Second {
		return "VISIT\n"
	}
	return ""
}

func watch(d fakedevice.Folder, usb bool) {
	seen := len(d.Get("events"))
	ticks := make(chan bool)
	go func() {
		in := bufio.NewScanner(os.Stdin)
		for in.Scan() {
			ticks <- true
		}
		close(ticks)
	}()
	for {
		select {
		case _, ok := <-ticks:
			if !ok {
				return
			}
			if _, err := os.Stat(d.Path("deaf")); err == nil {
				continue
			}
			fmt.Printf("NET\n%sEND\n", section(d, "net", usb))
		case <-time.After(20 * time.Millisecond):
		}
		if !d.Online() {
			os.Exit(1)
		}
		if all := d.Get("events"); len(all) > seen {
			fmt.Print(all[seen:])
			seen = len(all)
		}
	}
}

// holdLock is the lock script on the device. A system lock on a file stands for
// flock, and ends with this process.
func holdLock(d fakedevice.Folder) {
	err := filelock.Try(d.Path("lock"), func() error {
		in := bufio.NewReader(os.Stdin)
		owner, err := in.ReadString('\n')
		if err != nil {
			return err
		}
		d.Set("owner", owner)
		undo := func() {
			d.Run(d.Get("undo"))
			d.Remove("undo")
		}
		fmt.Println("LOCKED")
		lines := make(chan string)
		go func() {
			defer close(lines)
			for {
				line, err := in.ReadString('\n')
				if err != nil {
					return
				}
				lines <- strings.TrimSuffix(line, "\n")
			}
		}()
		began, monitor := false, false
		for {
			var line string
			ok := true
			select {
			case line, ok = <-lines:
			case <-time.After(50 * time.Millisecond):
				ok = d.Online()
				if monitor && d.Get("no-monitor") != "" {
					fmt.Println("NOINPUT")
					monitor = false
				}
				if event := d.Get("physical"); monitor && event != "" {
					fmt.Println("/dev/input/event2: " + event)
					d.Remove("physical")
				}
			}
			switch {
			case !ok && began:
				undo()
			case line == "leftover":
				said := "OK"
				if d.Get("undo") != "" {
					said = "LEFT"
				}
				undo()
				began = true
				fmt.Println(said)
			case line == "monitor":
				if d.Get("no-monitor") != "" {
					fmt.Println("NOINPUT")
					continue
				}
				monitor = true
				fmt.Println("OK")
			case strings.HasPrefix(line, "yield "):
				d.Set("human", strings.TrimPrefix(line, "yield ")+"\n")
				fmt.Println("OK")
				d.Remove("closed")
				if began {
					d.Remove("undo")
				}
				d.Remove("owner")
				return nil
			case line == "ping":
				fmt.Println("PONG")
			case strings.HasPrefix(line, "undo "):
				d.Set("undo", line[5:]+"\n"+d.Get("undo"))
				fmt.Println("OK")
			}
			if !ok || line == "bye" {
				if d.Get("slow-drop") != "" {
					time.Sleep(2 * time.Second)
				}
				d.Remove("owner")
				if began {
					d.Remove("undo")
					d.Set("closed", "")
				}
				return nil
			}
		}
	})
	if err != nil {
		fmt.Printf("BUSY %s\n", strings.TrimSpace(d.Get("owner")))
		os.Exit(75)
	}
}
