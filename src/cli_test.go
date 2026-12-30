package main

import (
	"bytes"
	"cmp"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// These run Shelfcat the way a person does: as a separate program. The test
// program stands in for shelfcat.exe when this is set.
const actAsShelfcat = "SHELFCAT_TEST_RUN_MAIN"

func TestMain(m *testing.M) {
	if os.Getenv(actAsShelfcat) != "" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func shelfcat(t *testing.T, dir string, args ...string) *exec.Cmd {
	// SHELFCAT_TEST_EXE tests a finished program instead, such as a release.
	c := exec.Command(cmp.Or(os.Getenv("SHELFCAT_TEST_EXE"), os.Args[0]), append([]string{"--dir", dir, "--port", "0", "--apps", "127.0.0.1:0"}, args...)...)
	c.Env = append(os.Environ(), actAsShelfcat+"=1", "GOCOVERDIR="+t.TempDir())
	return c
}

// run runs one command to its end.
func run(t *testing.T, dir string, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	c := shelfcat(t, dir, args...)
	var out, bad bytes.Buffer
	c.Stdout, c.Stderr = &out, &bad
	err := c.Run()
	if exit := (*exec.ExitError)(nil); err != nil && !errors.As(err, &exit) {
		t.Fatal(err)
	}
	return out.String(), bad.String(), c.ProcessState.ExitCode()
}

// output collects what a running program prints.
type output struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (o *output) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.b.Write(p)
}

func (o *output) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.b.String()
}

// up leaves Shelfcat running. The channel gets its exit code when it stops.
func up(t *testing.T, dir string, args ...string) (*output, chan int) {
	t.Helper()
	c, out, done := shelfcat(t, dir, append(args, "up")...), new(output), make(chan int, 1)
	c.Stdout, c.Stderr = out, out
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	go func() {
		c.Wait()
		done <- c.ProcessState.ExitCode()
		close(ended)
	}()
	t.Cleanup(func() { c.Process.Kill(); <-ended })
	eventually(t, "Shelfcat to start", 40*time.Second, func() bool { return strings.Contains(out.String(), "is running") })
	return out, done
}

func TestCommandLine(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	ann, bee := newDir(t, reg), newDir(t, reg)
	_, annDone := up(t, ann)
	up(t, bee)

	check := func(dir, want string, wantCode int, args ...string) string {
		t.Helper()
		out, bad, code := run(t, dir, args...)
		if !strings.Contains(out+bad, want) || code != wantCode {
			t.Errorf("shelfcat %s: exit code %d, want %d with %q:\n%s%s", strings.Join(args, " "), code, wantCode, want, out, bad)
		}
		if wantCode != 0 && out != "" && !strings.Contains(out, "Connecting") {
			t.Errorf("shelfcat %s: a problem was reported on standard output: %s", args, out)
		}
		return out
	}
	check(ann, "already running", 0, "up")
	check(ann, "No friends yet", 0, "friends")
	link := regexp.MustCompile(`shelfcat:[\w-]+`).FindString(check(ann, "works once", 0, "invite", "bee"))
	check(ann, "bee: invited, hasn't joined yet", 0, "friends")
	check(ann, "already an unused invite", 1, "invite", "bee")
	check(ann, "can't be used as a name", 1, "invite", "Not A Name")
	check(ann, "your own invite", 1, "join", link, "me")
	check(bee, "isn't a complete", 1, "join", link[:len(link)-20], "ann")
	check(bee, "Connected to ann", 0, "join", link, "ann")
	check(bee, "already connected to them, as ann", 1, "join", link, "ann-again")
	for dir, want := range map[string]string{ann: "bee: online", bee: "ann: online"} {
		eventually(t, want, 40*time.Second, func() bool { out, _, _ := run(t, dir, "friends"); return strings.Contains(out, want) })
	}
	check(ann, "can no longer connect", 0, "remove", "bee")
	check(ann, "don't have a friend or invite", 1, "remove", "bee")
	check(ann, "No friends yet", 0, "friends")

	loginOf := func() *PageLogin { st, _ := loadState(ann); return st.Page }
	if loginOf() == nil {
		t.Fatal("no login to forget")
	}
	check(ann, "choose a new username", 0, "reset-login")
	if loginOf() != nil {
		t.Error("reset-login did nothing while running")
	}

	check(ann, "", 0, "stop")
	select {
	case code := <-annDone:
		if code != 0 {
			t.Errorf("stopped with exit code %d", code)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("still running after stop")
	}
	check(ann, "isn't running", 0, "stop")

	st, _ := loadState(ann)
	st.Page = &PageLogin{Name: "ann"}
	st.save(ann)
	check(ann, "choose a new username", 0, "reset-login")
	if loginOf() != nil {
		t.Error("reset-login did nothing while stopped")
	}
}

func TestCommandLineMistakes(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, args := range [][]string{{"nonsense"}, {"invite"}, {"join", "link"}, {"friends", "extra"}, {"--nonsense"}} {
		if out, bad, code := run(t, dir, args...); code != 2 || out != "" || !strings.Contains(bad, "shelfcat invite NAME") {
			t.Errorf("shelfcat %v: exit code %d\n%s%s", args, code, out, bad)
		}
	}
	if out, _, code := run(t, dir, "version"); code != 0 || !regexp.MustCompile(`^Shelfcat \d+(\.\d+)+\r?\n$`).MatchString(out) {
		t.Errorf("version: %d %q", code, out)
	}
	// Left behind by a crash, or damaged: neither may count as running.
	for _, control := range []string{`{"Addr":"127.0.0.1:1","Token":"x"}`, `{"Addr":`, ``} {
		os.WriteFile(filepath.Join(dir, "control.json"), []byte(control), 0o600)
		if out, _, code := run(t, dir, "stop"); code != 0 || !strings.Contains(out, "isn't running") {
			t.Errorf("stop with control.json %q: %d %s", control, code, out)
		}
	}
	// A damaged file of keys is reported, not replaced.
	state := filepath.Join(dir, "state.json")
	os.WriteFile(state, []byte("{oops"), 0o600)
	if _, bad, code := run(t, dir, "up"); code != 1 || !strings.Contains(bad, "reading saved state") {
		t.Errorf("damaged state: %d %s", code, bad)
	}
	if b, _ := os.ReadFile(state); string(b) != "{oops" {
		t.Errorf("the damaged file was replaced with %s", b)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	if _, bad, code := run(t, newDir(t, testRelay(t)), "--port", port, "up"); code != 1 || !strings.Contains(bad, "try another --port") {
		t.Errorf("port in use: %d %s", code, bad)
	}
}

// With the setting on, friends still connect, but no address is ever found
// or offered to them.
func TestHideIP(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	dirs := map[bool]string{}
	outs := map[bool]*output{}
	for _, hide := range []bool{true, false} {
		dirs[hide] = newDir(t, reg)
		st, err := loadState(dirs[hide])
		if err != nil {
			t.Fatal(err)
		}
		st.HideIP = hide
		if err := st.save(dirs[hide]); err != nil {
			t.Fatal(err)
		}
		outs[hide], _ = up(t, dirs[hide], "--verbose")
	}
	out, _, _ := run(t, dirs[true], "invite", "bee")
	link := regexp.MustCompile(`shelfcat:[\w-]+`).FindString(out)
	if out, bad, _ := run(t, dirs[false], "join", link, "ann"); !strings.Contains(out, "Connected") {
		t.Fatal(out, bad)
	}
	eventually(t, "the hidden one to be online", 40*time.Second, func() bool {
		out, _, _ := run(t, dirs[false], "friends")
		return strings.Contains(out, "ann: online")
	})
	const found = "endpoints changed"
	if log := outs[true].String(); strings.Contains(log, found) || !strings.Contains(log, "disabled udp4") {
		t.Error("addresses were found while hidden")
	}
	// Check that this test would notice.
	eventually(t, "the other one to find its addresses", 20*time.Second, func() bool { return strings.Contains(outs[false].String(), found) })
}
