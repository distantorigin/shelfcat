package main

// This makes the downloads in dist: an installer for Windows, and a zip for
// each kind of system. The installer needs NSIS (https://nsis.sourceforge.io).

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"debug/macho"
	"encoding/binary"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	startWindows = `Most people should use shelfcat-windows-setup.exe instead of this zip. This is
for running Shelfcat without installing it.

1. Extract this zip: right-click it and choose "Extract All". Put the folder
   somewhere it can stay, such as Documents. Don't run Shelfcat from inside
   the zip.
2. Double-click shelfcat.exe. Its page opens in your browser. Leave the black
   window open; closing it stops Shelfcat.

Windows may say "Windows protected your PC", because this program isn't signed
by a registered company. If you trust whoever gave you this, choose
"More info", then "Run anyway".
`
	startMac = `1. Drag Shelfcat into your Applications folder. Do this before opening it.
2. Open Shelfcat. Its page opens in your browser. Open it again whenever you
   want to get back to that page.

Your Mac may refuse to open it, because this program isn't signed by a
registered developer. If you trust whoever gave you this, go to System
Settings, then Privacy & Security, and choose "Open Anyway".

To remove Shelfcat, stop it on its Settings page, then drag it to the Trash.

Nobody has tried Shelfcat on a Mac yet, so you may run into problems.
`
	startLinux = `1. In a terminal, go to this folder and run ./install.sh
   It installs Shelfcat for you only, and doesn't need root.
2. Choose Shelfcat in your applications menu. Its page opens in your browser.

To remove it, run ./install.sh --remove

For a server without a desktop, see docs/install.md.
`
	startAll = `
Next, on Shelfcat's page:

- Choose a username and password for the page.
- Friends: paste the invite code you were sent, or make one to send.
- Settings: connect your own Audiobookshelf, if you have one. You can also have
  Shelfcat start by itself when you log in.
- Search: find a book, then add it to your library or download it.

If the page doesn't open, go to http://localhost:13390 in your browser.
README.md and the docs folder have everything else.
`
	startDocker = `You need Docker with Compose, on a computer that stays on.

1. Copy this folder to the server.
2. In a terminal, go to the folder and run: docker compose up -d
3. Right away, open http://YOUR-SERVER'S-IP-ADDRESS:13390 in a browser on your
   network, and choose a username and password. Until you do, anyone on your
   network could.
4. Under Settings, connect your Audiobookshelf. If it runs on the same server,
   its address is http://host.docker.internal:13378

If you forget the password, run this, then reload the page:

   docker compose exec shelfcat shelfcat reset-login

To update, replace the files in the folder with new ones, then run:

   docker compose up -d --build

Your friends and settings are kept in a Docker volume, not in this folder.
Don't open these ports to the internet: the connections aren't encrypted. To
use Shelfcat away from home, choose "Connect to Tailscale" under Settings.
README.md and the docs folder have everything else.
`
)

// target is one kind of computer.
type target struct{ os, arch string }

var (
	windows  = target{"windows", "amd64"}
	macARM   = target{"darwin", "arm64"}
	macIntel = target{"darwin", "amd64"}
	linuxX64 = target{"linux", "amd64"}
	linuxARM = target{"linux", "arm64"}
)

// file is one file of a download.
type file struct {
	name string
	mode os.FileMode
	data []byte
}

func program(name string, data []byte) file { return file{name, 0o755, data} }
func plain(name string, data []byte) file   { return file{name, 0o644, data} }

func release() {
	check(os.MkdirAll("dist", 0o755))
	tags := buildTags()
	version := strings.TrimSpace(string(read("src/version.txt")))

	built, notices := map[target][]byte{}, map[string][]byte{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, 2) // each build already uses several cores
	for _, t := range []target{windows, macARM, macIntel, linuxX64, linuxARM} {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			b := t.build(tags)
			mu.Lock()
			built[t] = b
			mu.Unlock()
		})
	}
	for _, os := range []string{"windows", "darwin", "linux"} {
		wg.Go(func() {
			l := licenses(os, tags)
			mu.Lock()
			notices[os] = l
			mu.Unlock()
		})
	}
	wg.Wait()

	var guides []file
	names, err := filepath.Glob("docs/*.md")
	check(err)
	for _, name := range names {
		guides = append(guides, plain(filepath.ToSlash(name), read(name)))
	}
	docs := func(os, start string) []file {
		out := []file{plain("Start here.txt", []byte("Shelfcat "+version+"\n\n"+start)), plain("README.md", read("README.md")),
			plain("LICENSE.txt", read("LICENSE")), plain("Third-party licenses.txt", notices[os])}
		return append(out, guides...)
	}
	windowsDocs := docs("windows", startWindows+startAll)
	const app = "Shelfcat.app/Contents/"
	made := []string{
		windowsInstaller(version, append([]file{program("shelfcat.exe", built[windows]), plain("icon.ico", read("packaging/windows/icon.ico"))}, windowsDocs...)),
		zipped("windows", append([]file{program("shelfcat.exe", built[windows])}, windowsDocs...)),
		zipped("mac", append([]file{
			plain(app+"Info.plist", bytes.ReplaceAll(read("packaging/mac/Info.plist"), []byte("VERSION"), []byte(version))),
			program(app+"MacOS/open-shelfcat", read("packaging/mac/open-shelfcat.sh")),
			program(app+"MacOS/shelfcat", universal(built[macARM], built[macIntel])),
			plain(app+"Resources/icon.icns", read("packaging/mac/icon.icns")),
		}, docs("darwin", startMac+startAll)...)),
		zipped("linux", append([]file{
			program("install.sh", read("packaging/linux/install.sh")),
			program("shelfcat-x64", built[linuxX64]),
			program("shelfcat-arm64", built[linuxARM]),
			plain("icon.png", read("packaging/linux/icon.png")),
			plain("shelfcat.service", read("packaging/linux/shelfcat.service")),
		}, docs("linux", startLinux+startAll)...)),
		// Docker calls the processors by the same names as Go.
		zipped("docker", append([]file{
			plain("compose.yaml", read("compose.yaml")),
			plain("Dockerfile", read("packaging/docker/Dockerfile")),
			program("shelfcat-amd64", built[linuxX64]),
			program("shelfcat-arm64", built[linuxARM]),
		}, docs("linux", startDocker)...)),
	}
	var sums strings.Builder
	for _, name := range made {
		if name != "" {
			b := read(filepath.Join("dist", name))
			fmt.Printf("dist/%s  %.1f MB\n", name, float64(len(b))/1e6)
			fmt.Fprintf(&sums, "%x  %s\n", sha256.Sum256(b), name)
		}
	}
	check(os.WriteFile("dist/SHA256SUMS.txt", []byte(sums.String()), 0o644))
}

// read reads a file of ours. Git may have given text files Windows line
// endings, which shell scripts can't have.
func read(name string) []byte {
	b, err := os.ReadFile(name)
	check(err)
	if ext := filepath.Ext(name); slices.Contains([]string{"", ".sh", ".md", ".yaml", ".plist", ".txt", ".service"}, ext) {
		b = bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n"))
	}
	return b
}

// goTool runs go for one kind of computer.
func (t target) goTool(args ...string) string {
	c := exec.Command("go", args...)
	c.Env = append(os.Environ(), "GOOS="+t.os, "GOARCH="+t.arch, "CGO_ENABLED=0")
	c.Stderr = os.Stderr
	out, err := c.Output()
	if err != nil {
		log.Fatalf("%s: go %s: %v", t, args[0], err)
	}
	return string(out)
}

// buildTags leaves out the parts of Tailscale that tailcat doesn't use.
func buildTags() string {
	dir := strings.TrimSpace(target{}.goTool("list", "-m", "-f", "{{.Dir}}", "github.com/tailscale/tailcat"))
	var tags []string
	for line := range strings.Lines(string(read(filepath.Join(dir, "build-tags.txt")))) {
		if !strings.HasPrefix(line, "#") {
			tags = append(tags, strings.FieldsFunc(line, func(r rune) bool { return r == ',' || r <= ' ' })...)
		}
	}
	return strings.Join(tags, ",")
}

func (t target) build(tags string) []byte {
	tmp, err := os.MkdirTemp("", "shelfcat-release-")
	check(err)
	defer os.RemoveAll(tmp)
	exe := filepath.Join(tmp, "shelfcat")
	t.goTool("build", "-trimpath", "-ldflags", "-s -w", "-tags", tags, "-o", exe, "./src")
	b, err := os.ReadFile(exe)
	check(err)
	return b
}

// zipped makes a zip with everything in one folder, and returns its name.
func zipped(system string, files []file) string {
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	for _, f := range files {
		h := &zip.FileHeader{Name: "shelfcat/" + f.name, Method: zip.Deflate, Modified: time.Now()}
		h.SetMode(f.mode)
		w, err := z.CreateHeader(h)
		check(err)
		_, err = w.Write(f.data)
		check(err)
	}
	check(z.Close())
	name := "shelfcat-" + system + ".zip"
	check(os.WriteFile(filepath.Join("dist", name), buf.Bytes(), 0o644))
	return name
}

// windowsInstaller returns "" if NSIS isn't here to make it.
func windowsInstaller(version string, files []file) string {
	const name = "shelfcat-windows-setup.exe"
	nsis, err := exec.LookPath("makensis")
	if err != nil {
		nsis = `C:\Program Files (x86)\NSIS\makensis.exe`
		if _, err := os.Stat(nsis); err != nil {
			check(os.RemoveAll(filepath.Join("dist", name))) // rather than leave an old one
			fmt.Println("Skipping " + name + ", because NSIS isn't installed.")
			return ""
		}
	}
	tmp, err := os.MkdirTemp("", "shelfcat-release-")
	check(err)
	defer os.RemoveAll(tmp)
	for _, f := range files {
		name := filepath.Join(tmp, f.name)
		check(os.MkdirAll(filepath.Dir(name), 0o755))
		check(os.WriteFile(name, f.data, f.mode))
	}
	out, err := filepath.Abs(filepath.Join("dist", name))
	check(err)
	if text, err := exec.Command(nsis, "-V2", "-WX", "-DVERSION="+version, "-DFROM="+tmp, "-DOUT="+out, "packaging/windows/installer.nsi").CombinedOutput(); err != nil {
		log.Fatalf("makensis: %v\n%s", err, text)
	}
	return name
}

// universal joins programs for both kinds of Mac into one that runs on either.
func universal(programs ...[]byte) []byte {
	const align = 14 // as a power of 2; what Apple silicon needs
	be := binary.BigEndian
	head := be.AppendUint32(nil, macho.MagicFat)
	head = be.AppendUint32(head, uint32(len(programs)))
	at := 1 << align
	var body []byte
	for _, p := range programs {
		f, err := macho.NewFile(bytes.NewReader(p))
		check(err)
		for _, v := range []uint32{uint32(f.Cpu), f.SubCpu, uint32(at + len(body)), uint32(len(p)), align} {
			head = be.AppendUint32(head, v)
		}
		body = append(body, p...)
		body = append(body, make([]byte, -len(body)&(1<<align-1))...)
	}
	out := append(append(head, make([]byte, at-len(head))...), body...)
	_, err := macho.NewFatFile(bytes.NewReader(out))
	check(err)
	return out
}

var licenseFile = regexp.MustCompile(`(?i)^(un)?(licen[cs]e|copying|notice|patents)([-._](txt|md|mit|bsd|apache|apache2|apache-2\.0))?$`)

// licenses collects the notices of everything built into the program, which
// have to come with it. Some modules have more in the folders of code they
// got from elsewhere.
func licenses(system, tags string) []byte {
	t := target{system, "amd64"} // the same for the others
	type notice struct{ of, text string }
	notices := []notice{{"Go", string(read(filepath.Join(strings.TrimSpace(t.goTool("env", "GOROOT")), "LICENSE")))}}
	done, found := map[string]bool{}, map[string]bool{}
	const format = "{{with .Module}}{{if not .Main}}{{.Path}}|{{.Dir}}|{{$.Dir}}{{end}}{{end}}"
	for line := range strings.Lines(t.goTool("list", "-deps", "-tags", tags, "-f", format, "./src")) {
		f := strings.Split(strings.TrimSpace(line), "|")
		if len(f) != 3 {
			continue
		}
		module, root := f[0], f[1]
		found[module] = found[module] || false
		for dir := f[2]; ; dir = filepath.Dir(dir) {
			if !done[dir] {
				done[dir] = true
				files, err := os.ReadDir(dir)
				check(err)
				for _, file := range files {
					if file.IsDir() || !licenseFile.MatchString(file.Name()) {
						continue
					}
					rel, err := filepath.Rel(root, filepath.Join(dir, file.Name()))
					check(err)
					notices = append(notices, notice{module + " (" + filepath.ToSlash(rel) + ")", string(read(filepath.Join(dir, file.Name())))})
					if dir == root {
						found[module] = true
					}
				}
			}
			if dir == root {
				break
			}
		}
	}
	for module, ok := range found {
		if !ok {
			log.Fatalf("%s: no license found for %s", system, module)
		}
	}
	slices.SortStableFunc(notices[1:], func(a, b notice) int { return strings.Compare(a.of, b.of) })
	var out strings.Builder
	out.WriteString("Shelfcat includes the software below, under these licenses.\n")
	for _, n := range notices {
		fmt.Fprintf(&out, "\n%s\n%s\n\n%s\n", strings.Repeat("=", 72), n.of, strings.TrimSpace(strings.ReplaceAll(n.text, "\r\n", "\n")))
	}
	return []byte(out.String())
}
