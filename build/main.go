// Builds, checks and packages Shelfcat.
//
//	go run ./build            make the program for this computer, in bin
//	go run ./build check      check formatting and mistakes, and run the tests
//	go run ./build release    make the downloads for every system, in dist
package main

import (
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

func main() {
	log.SetFlags(0)
	// Paths here are relative to the main folder, wherever this is run from.
	check(os.Chdir(filepath.Dir(strings.TrimSpace(target{}.goTool("env", "GOMOD")))))
	switch strings.Join(os.Args[1:], " ") {
	case "":
		t := target{runtime.GOOS, runtime.GOARCH}
		name := "bin/shelfcat"
		if t.os == "windows" {
			name += ".exe"
		}
		check(os.MkdirAll("bin", 0o755))
		check(os.WriteFile(name, t.build(buildTags()), 0o755))
		fmt.Println("Made " + name)
	case "check":
		checkAll()
	case "release":
		release()
	default:
		log.Fatal("usage: go run ./build [check | release]")
	}
}

func check(err error) {
	if err != nil {
		log.Fatal(err)
	}
}

// checkAll does what has to pass before a change is done.
func checkAll() {
	steps := [][]string{{"", "gofmt", "-l", "."}}
	for _, system := range []string{"windows", "darwin", "linux"} {
		steps = append(steps, []string{system, "go", "vet", "./..."})
	}
	var wg sync.WaitGroup
	bad := make([]string, len(steps))
	for i, step := range steps {
		wg.Go(func() {
			c := exec.Command(step[1], step[2:]...)
			if step[0] != "" {
				c.Env = append(os.Environ(), "GOOS="+step[0], "CGO_ENABLED=0")
			}
			out, err := c.CombinedOutput()
			if text := strings.TrimSpace(string(out)); err != nil || step[1] == "gofmt" && text != "" {
				bad[i] = fmt.Sprintf("%s %s:\n%s\n", strings.Join(step[1:], " "), step[0], text)
			}
		})
	}
	wg.Wait()
	if text := strings.Join(bad, ""); text != "" {
		log.Fatal(text)
	}
	fmt.Println("Formatting and vet are fine. Running the tests...")
	c := exec.Command("go", "test", "./src")
	c.Stdout, c.Stderr = os.Stdout, os.Stderr
	if c.Run() != nil {
		os.Exit(1)
	}
}
