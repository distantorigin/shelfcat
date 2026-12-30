// Shelfcat searches your friends' Audiobookshelf servers as if they were one,
// over encrypted peer-to-peer tunnels, with no accounts and no central server.
package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"time"

	"tailscale.com/envknob"
)

const usage = `Shelfcat searches your friends' Audiobookshelf servers as if they were one.

  shelfcat                   start, and open the page in your browser
  shelfcat up                start without opening a browser
  shelfcat stop              stop the one that's running
  shelfcat version           print the version

Everything can be done from the page. These do the same from a terminal:

  shelfcat invite NAME       make a code that connects a friend; you call them NAME
  shelfcat join CODE NAME    use a code from a friend; you call them NAME
  shelfcat friends           list your friends and who is online
  shelfcat remove NAME       cut a friend off, or cancel an unused invite

If you forget how to sign in to the page:

  shelfcat reset-login       choose a new username and password there

Options, before the command:
`

func main() {
	fs := flag.NewFlagSet("shelfcat", flag.ExitOnError)
	defDir := ""
	if d, err := os.UserConfigDir(); err == nil {
		defDir = filepath.Join(d, "shelfcat")
	}
	dir := fs.String("dir", cmp.Or(os.Getenv("SHELFCAT_DIR"), defDir), "where to keep keys and friends")
	port := fs.Int("port", 13390, "port for the page")
	listen := fs.String("listen", cmp.Or(os.Getenv("SHELFCAT_LISTEN"), "127.0.0.1"), "address for the page; 0.0.0.0 lets other devices open it")
	dialog := fs.Bool("dialog", false, "show problems in a window, for when there's no terminal")
	apps := fs.String("apps", fmt.Sprintf(":%d", appsPort), "address where Audiobookshelf apps connect, once turned on")
	verbose := fs.Bool("verbose", false, "print networking details")
	fs.Usage = func() {
		fmt.Fprint(os.Stderr, usage)
		fs.PrintDefaults()
	}
	fs.Parse(os.Args[1:])
	if *dir == "" {
		fatal(errors.New("no home folder found; use --dir"))
	}
	if full, err := filepath.Abs(*dir); err == nil {
		*dir = full // starting at login happens in another folder
	}
	logf := func(string, ...any) {}
	if *verbose {
		logf = log.Printf
	}
	a := &app{dir: *dir, options: startOptions(*dir, *port, *listen, *apps), apps: *apps, addr: net.JoinHostPort(*listen, strconv.Itoa(*port)), dialog: *dialog, logf: logf}
	if err := a.run(fs.Args()); err != nil {
		if errors.Is(err, errUsage) {
			fs.Usage()
			os.Exit(2)
		}
		if *dialog {
			showProblem("Shelfcat couldn't start: " + err.Error())
		}
		fatal(err)
	}
}

// startOptions are what someone chose, for starting at login.
func startOptions(dir string, port int, listen, apps string) []string {
	o := []string{"--dir=" + dir}
	if port != 13390 {
		o = append(o, fmt.Sprintf("--port=%d", port))
	}
	if listen != "127.0.0.1" {
		o = append(o, "--listen="+listen)
	}
	if apps != fmt.Sprintf(":%d", appsPort) {
		o = append(o, "--apps="+apps)
	}
	return o
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "shelfcat:", err)
	os.Exit(1)
}

var errUsage = errors.New("usage")

type app struct {
	dir, addr string
	apps      string
	options   []string
	dialog    bool // opened from a shortcut or icon
	logf      func(string, ...any)
	ctl       control
}

func (a *app) run(args []string) error {
	cmd := "open"
	if len(args) > 0 {
		cmd, args = args[0], args[1:]
	}
	want := map[string]int{"open": 0, "up": 0, "stop": 0, "invite": 1, "join": 2, "friends": 0, "remove": 1, "reset-login": 0, "version": 0}
	if n, ok := want[cmd]; !ok || n != len(args) {
		return errUsage
	}
	if cmd == "version" {
		fmt.Println("Shelfcat " + version)
		return nil
	}

	// Talk to the running shelfcat, or become it.
	started := false
	var quit chan struct{}
	running := a.findRunning()
	if cmd == "stop" {
		if !running {
			fmt.Println("Shelfcat isn't running.")
			return nil
		}
		_, err := a.call("stop", apiRequest{})
		for range 50 { // so that it can be started again straight away
			if err != nil || !a.findRunning() {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		return err
	}
	if cmd == "reset-login" {
		if err := a.resetLogin(running); err != nil {
			return err
		}
		if !a.dialog {
			fmt.Println("Done. Open Shelfcat's page to choose a new username and password.")
			return nil
		}
		cmd = "open"
	}
	if !running {
		fmt.Println("Starting...")
		if st, err := loadState(a.dir); err != nil {
			return err
		} else if st.HideIP {
			// Read by the networking code when it opens its sockets.
			envknob.Setenv("TS_DEBUG_ALWAYS_USE_DERP", "true")
		}
		n, err := startNode(a.dir, a.logf, nodeOptions{appsAddr: a.apps, updates: releasesURL})
		if err != nil {
			return err
		}
		s, stop, err := startWeb(n, a.addr)
		if err == nil {
			defer stop() // last, as that's what the stop command waits for
			defer n.Close()
			a.ctl = control{s.addr, s.token}
			started, quit, s.options = true, s.quit, a.options
		} else if n.Close(); !a.findRunning() { // or it was opened twice in a row
			return fmt.Errorf("starting the page (try another --port): %w", err)
		}
	}
	page := (&web{addr: a.ctl.Addr}).url()

	switch cmd {
	case "open":
		openBrowser(page)
	case "up":
		if !started {
			fmt.Println("Shelfcat is already running:", page)
		}
	case "invite":
		res, err := a.call("invite", apiRequest{Name: args[0]})
		if err != nil {
			return err
		}
		fmt.Printf("Send this code to %s privately. It works once, within a day. They paste it\nunder Friends on their own Shelfcat page:\n\n%s\n", args[0], res.Link)
	case "join":
		fmt.Println("Connecting...")
		if _, err := a.call("join", apiRequest{Link: args[0], Name: args[1]}); err != nil {
			return err
		}
		fmt.Printf("Connected to %s.\n", args[1])
	case "friends":
		if started {
			time.Sleep(8 * time.Second) // give the first check time to finish
		}
		res, err := a.call("friends", apiRequest{})
		if err != nil {
			return err
		}
		if len(res.Friends) == 0 {
			fmt.Println("No friends yet.")
		}
		for _, f := range res.Friends {
			status := "offline"
			if f.Pending {
				status = "invited, hasn't joined yet"
			} else if f.Online {
				status = "online"
			}
			fmt.Printf("%s: %s\n", f.Name, status)
		}
		return nil
	case "remove":
		if _, err := a.call("remove", apiRequest{Name: args[0]}); err != nil {
			return err
		}
		fmt.Printf("%s can no longer connect to you.\n", args[0])
		return nil
	}

	if started {
		fmt.Printf("\nShelfcat is running: %s\nLeave this open. Press Ctrl+C to stop.\n", page)
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
		select {
		case <-sig:
		case <-quit:
		}
	}
	return nil
}

func (a *app) resetLogin(running bool) error {
	if running {
		_, err := a.call("reset-login", apiRequest{})
		return err
	}
	st, err := loadState(a.dir)
	if err != nil || st.Page == nil {
		return err
	}
	st.Page = nil
	return st.save(a.dir)
}

func openBrowser(url string) {
	switch runtime.GOOS {
	case "windows":
		exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
	case "darwin":
		exec.Command("open", url).Start()
	default:
		exec.Command("xdg-open", url).Start()
	}
}

func (a *app) findRunning() bool {
	b, err := os.ReadFile(filepath.Join(a.dir, "control.json"))
	if err != nil || json.Unmarshal(b, &a.ctl) != nil {
		return false
	}
	_, err = a.call("status", apiRequest{})
	return err == nil
}

func (a *app) call(method string, req apiRequest) (*apiResponse, error) {
	b, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	hr, err := http.NewRequest("POST", "http://"+a.ctl.Addr+"/api/"+method, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	hr.Header.Set(tokenHeader, a.ctl.Token)
	c := &http.Client{Timeout: time.Minute, Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}}
	res, err := c.Do(hr)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("shelfcat replied %s", res.Status)
	}
	out := new(apiResponse)
	if err := json.NewDecoder(res.Body).Decode(out); err != nil {
		return nil, err
	}
	if out.Error != "" {
		return nil, errors.New(out.Error)
	}
	return out, nil
}
