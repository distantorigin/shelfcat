package main

import (
	"errors"
	"os"
	"strings"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// showProblem is for when we were opened from a shortcut, without a terminal.
func showProblem(text string) {
	t, err := windows.UTF16PtrFromString(text)
	if err != nil {
		return
	}
	title, _ := windows.UTF16PtrFromString("Shelfcat")
	windows.MessageBox(0, t, title, windows.MB_ICONERROR|windows.MB_SETFOREGROUND)
}

// Programs listed here start when the user logs in. Tests change this.
var (
	runKey  = `Software\Microsoft\Windows\CurrentVersion\Run`
	runName = "Shelfcat"
)

func startsAtLogin() bool {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	_, _, err = k.GetStringValue(runName)
	return err == nil
}

func setStartAtLogin(on bool, options []string) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	if !on {
		if err := k.DeleteValue(runName); err != nil && !errors.Is(err, registry.ErrNotExist) {
			return err
		}
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	command := `conhost.exe --headless "` + exe + `"` // runs it without a window
	for _, o := range options {
		command += ` "` + o + `"`
	}
	if strings.Contains(exe+strings.Join(options, ""), `"`) {
		return errors.New("the folder name can't be used")
	}
	return k.SetStringValue(runName, command+" up")
}
