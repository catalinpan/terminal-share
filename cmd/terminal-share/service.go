package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/terminal-share/terminal-share/internal/proto"
)

// The always-on server, as a per-user service: a systemd user unit on Linux,
// a launchd agent on macOS. Never a system (root) service: commands must run
// as you.

const (
	unitName      = "terminal-share.service"
	launchdLabel  = "terminal-share.server"
	serviceArgs   = "server --idle-exit=0"
	serviceIntro  = "The server will start at login and keep running; shares no longer start it on demand."
	serviceRemove = "The server now starts with the first share and stops when idle."
)

func cmdService(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: terminal-share service install|uninstall|status")
	}
	switch runtime.GOOS {
	case "linux":
		return systemdService(args[0])
	case "darwin":
		return launchdService(args[0])
	default:
		return fmt.Errorf("no service support on %s", runtime.GOOS)
	}
}

func run(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return nil
}

// stopOnDemandServer stops a server started by a share, so the managed one
// can take over the port and socket.
func stopOnDemandServer() {
	_, _ = request(proto.Request{Op: "stop"})
}

func systemdService(action string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	userUnit := filepath.Join(home, ".config", "systemd", "user", unitName)
	switch action {
	case "install":
		// Write a unit for this binary, wherever it was installed.
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		unit := fmt.Sprintf(`[Unit]
Description=terminal-share server (shared terminals and folders over MCP)
After=network.target

[Service]
Type=simple
ExecStart=%s %s
Restart=on-failure
RestartSec=2

[Install]
WantedBy=default.target
`, exe, serviceArgs)
		if err := os.MkdirAll(filepath.Dir(userUnit), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(userUnit, []byte(unit), 0o644); err != nil {
			return err
		}
		fmt.Println("wrote", userUnit)
		stopOnDemandServer()
		if err := run("systemctl", "--user", "daemon-reload"); err != nil {
			return err
		}
		if err := run("systemctl", "--user", "enable", "--now", unitName); err != nil {
			return err
		}
		fmt.Println(serviceIntro)
	case "uninstall":
		_ = run("systemctl", "--user", "disable", "--now", unitName)
		if err := os.Remove(userUnit); err == nil {
			fmt.Println("removed", userUnit)
			_ = run("systemctl", "--user", "daemon-reload")
		}
		fmt.Println(serviceRemove)
	case "status":
		return run("systemctl", "--user", "status", "--no-pager", unitName)
	default:
		return fmt.Errorf("unknown action %q (install, uninstall or status)", action)
	}
	return nil
}

func launchdService(action string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	plist := filepath.Join(home, "Library", "LaunchAgents", launchdLabel+".plist")
	domain := "gui/" + strconv.Itoa(os.Getuid())
	switch action {
	case "install":
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		if real, err := filepath.EvalSymlinks(exe); err == nil {
			exe = real
		}
		// The server writes its own server.log when `logs` is on.
		logFile := "/dev/null"
		var argXML strings.Builder
		for _, a := range append([]string{exe}, strings.Fields(serviceArgs)...) {
			fmt.Fprintf(&argXML, "\t\t<string>%s</string>\n", xmlEscape(a))
		}
		doc := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>%s</string>
	<key>ProgramArguments</key>
	<array>
%s	</array>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<dict>
		<key>SuccessfulExit</key>
		<false/>
	</dict>
	<key>StandardOutPath</key>
	<string>%s</string>
	<key>StandardErrorPath</key>
	<string>%s</string>
</dict>
</plist>
`, launchdLabel, argXML.String(), xmlEscape(logFile), xmlEscape(logFile))
		if err := os.MkdirAll(filepath.Dir(plist), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(plist, []byte(doc), 0o644); err != nil {
			return err
		}
		fmt.Println("wrote", plist)
		stopOnDemandServer()
		_ = exec.Command("launchctl", "bootout", domain+"/"+launchdLabel).Run() // reinstall
		if err := run("launchctl", "bootstrap", domain, plist); err != nil {
			return err
		}
		fmt.Println(serviceIntro)
	case "uninstall":
		_ = exec.Command("launchctl", "bootout", domain+"/"+launchdLabel).Run()
		if err := os.Remove(plist); err == nil {
			fmt.Println("removed", plist)
		}
		fmt.Println(serviceRemove)
	case "status":
		return run("launchctl", "print", domain+"/"+launchdLabel)
	default:
		return fmt.Errorf("unknown action %q (install, uninstall or status)", action)
	}
	return nil
}

func xmlEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}
