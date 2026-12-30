//go:build !windows

package main

import (
	"errors"
	"fmt"
	"html"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// showProblem is for when we were opened from an icon, without a terminal.
func showProblem(text string) {
	if runtime.GOOS == "darwin" {
		// The text is passed as an argument, so that it can't be run.
		exec.Command("osascript", "-e", "on run a", "-e", `display alert "Shelfcat" message (item 1 of a) as critical`, "-e", "end run", text).Run()
		return
	}
	exec.Command("notify-send", "Shelfcat", text).Run()
}

// startupFile is what makes the system start us at login: a launch agent on
// a Mac, and an autostart entry on Linux desktops.
func startupFile() (string, error) {
	if runtime.GOOS == "darwin" {
		home, err := os.UserHomeDir()
		return filepath.Join(home, "Library/LaunchAgents/shelfcat.plist"), err
	}
	conf, err := os.UserConfigDir()
	return filepath.Join(conf, "autostart/shelfcat.desktop"), err
}

func startsAtLogin() bool {
	name, err := startupFile()
	if err != nil {
		return false
	}
	_, err = os.Stat(name)
	return err == nil
}

func setStartAtLogin(on bool, options []string) error {
	name, err := startupFile()
	if err != nil {
		return err
	}
	if !on {
		if err := os.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	command := append([]string{exe}, options...)
	if strings.ContainsAny(strings.Join(command, ""), "\"\\`$\n") {
		return errors.New("the folder name can't be used")
	}
	text := "[Desktop Entry]\nType=Application\nName=Shelfcat\nExec=\"" + strings.ReplaceAll(strings.Join(command, `" "`), "%", "%%") + "\" up\n"
	if runtime.GOOS == "darwin" {
		text = fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>Label</key><string>shelfcat</string>
<key>ProgramArguments</key><array><string>%s</string><string>up</string></array>
<key>RunAtLoad</key><true/>
</dict></plist>
`, strings.ReplaceAll(html.EscapeString(strings.Join(command, "\n")), "\n", "</string><string>"))
	}
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		return err
	}
	return os.WriteFile(name, []byte(text), 0o644)
}
