package main

import (
	_ "embed"
	"strings"
)

// The version is in a file of its own because build/release.go reads it too.
//
//go:embed version.txt
var versionFile string

var version = strings.TrimSpace(versionFile)
