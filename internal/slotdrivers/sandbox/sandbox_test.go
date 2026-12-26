package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/creack/pty"
	"github.com/regb/workitem/internal/testutil"
	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
	"github.com/regb/workitem/slotdriver/slotdrivertest"
)

const serveVariable = "WI_TEST_SANDBOX_SERVE"

func TestMain(m *testing.M) {
	if dir := os.Getenv(serveVariable); dir != "" {
		d := NewSeatbelt(dir)
		if runtime.GOOS == "linux" {
			d = NewBwrap(dir)
		}
		slotprotocol.Main(context.Background(), d, os.Args[len(os.Args)-1:])
	}
	os.Exit(testutil.RunIsolatedTests(m.Run))
}

// shortDir is a temporary directory with a short, resolved path: macOS
// limits Unix socket addresses, and policies name resolved paths.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "wsb-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

// requireSeatbelt skips where macOS's sandbox-exec cannot run.
func requireSeatbelt(t *testing.T) {
	t.Helper()
	if err := NewSeatbelt("/tmp").Available(); err != nil {
		t.Skipf("real sandbox unavailable: %v", err)
	}
	// A process already in a sandbox cannot apply another.
	out, err := runPlain(SandboxExec, "-p", "(version 1)(allow default)", "/usr/bin/true")
	if err != nil {
		t.Skipf("real sandbox unavailable: sandbox-exec: %v %s", err, out)
	}
}

func TestConfigValidation(t *testing.T) {
	for _, raw := range []string{
		`{"dir":"slots"}`,
		`{"dir":"/x","extra":1}`,
		`{"dir":"/x","read":["/"]}`,
		`{"dir":"/x","read":["/Users"]}`,
		`{"dir":"/x","write":["relative/path"]}`,
		`{"dir":"/x","home":{"../escape":"/a/b"}}`,
		`{"dir":"/x","home":{".claude/x":"relative"}}`,
		`{"dir":"/x","environment":{"WI_ID":"x"}}`,
		`{"dir":"/x","network":"everything"}`,
		`{"dir":"/x","executables":["bin/tool"]}`,
	} {
		if _, err := ParseConfig(json.RawMessage(raw), ""); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	c, err := ParseConfig(json.RawMessage(`{"home":{".claude/.credentials.json":"/a/b/c"},"network":"none","terminals":false}`), "/default/dir")
	if err != nil {
		t.Fatal(err)
	}
	if c.Dir != "/default/dir" || c.NetworkRule() != NetworkNone || c.TerminalsAllowed() {
		t.Fatalf("parsed %+v", c)
	}
	if c, _ := ParseConfig(nil, "/d"); c.NetworkRule() != NetworkHTTPS || !c.TerminalsAllowed() {
		t.Fatalf("defaults %+v", c)
	}
}

func TestSeatbeltProfileGrantsExactlyWhatIsNamed(t *testing.T) {
	p := Policy{
		Root: "/s/root", Bin: "/s/sandbox/bin", Network: NetworkHTTPS, Terminals: true,
		Executables:   []Executable{{Name: "git", Path: "/nix/store/a-git/bin/git", Requires: []Path{{Path: "/nix/store/a-git", Dir: true}, {Path: "/nix/store/b-lib", Dir: true}}}},
		Read:          []Path{{Path: "/home/u/.claude/.credentials.json"}, {Path: "/run/user/1/wi/credential"}},
		Connect:       []string{"/run/user/1/wi/api.sock"},
		Listen:        []string{"/run/user/1/wi/agents/abc"},
		DenyTerminals: []string{"/dev/ttys001"},
	}
	profile := SeatbeltProfile(p)
	for _, want := range []string{
		"(deny default)",
		`(allow file-read* file-write* (subpath "/s/root"))`,
		`(allow file-read* process-exec (subpath "/nix/store/a-git") (subpath "/nix/store/b-lib"))`,
		`(allow file-read* (literal "/home/u/.claude/.credentials.json") (literal "/run/user/1/wi/credential"))`,
		`(allow file-read* network-outbound (literal "/run/user/1/wi/api.sock"))`,
		`(subpath "/run/user/1/wi/agents/abc")`,
		`(remote tcp "*:443")`,
		`(deny network-outbound (remote ip "localhost:*"))`,
		`(deny file-read* file-write* file-ioctl (literal "/dev/ttys001"))`,
	} {
		if !strings.Contains(profile, want) {
			t.Errorf("profile lacks %s:\n%s", want, profile)
		}
	}
	// The API socket's directory, the state root and the operator's
	// credential are never named: only the exact files.
	for _, never := range []string{`(subpath "/run/user/1/wi")`, `(subpath "/run/user/1/wi/agents")`, "SecurityServer", "process-exec (subpath \"/s/root\")"} {
		if strings.Contains(profile, never) {
			t.Errorf("profile names %s:\n%s", never, profile)
		}
	}
	// Denials are last: Seatbelt takes the last matching rule.
	if strings.LastIndex(profile, "(deny file-read*") < strings.LastIndex(profile, "(allow") {
		t.Errorf("terminal denial is not last:\n%s", profile)
	}
	p.ExecRoot, p.Network = true, NetworkNone
	profile = SeatbeltProfile(p)
	if !strings.Contains(profile, `(allow process-exec (subpath "/s/root"))`) || strings.Contains(profile, "remote tcp") || strings.Contains(profile, "dnssd") {
		t.Errorf("exec_slot or network none not applied:\n%s", profile)
	}
	if quote(`a"b\c`) != `"a\"b\\c"` {
		t.Errorf("quote: %s", quote(`a"b\c`))
	}
}

func TestBwrapArgs(t *testing.T) {
	p := Policy{
		Root: "/s/root", Bin: "/s/sandbox/bin", Network: NetworkNone,
		Executables: []Executable{{Name: "claude", Path: "/opt/claude/bin/claude"}},
		Read:        []Path{{Path: "/home/u/.claude/.credentials.json"}},
		Write:       []Path{{Path: "/home/u/.pi/agent/auth.json"}},
		Connect:     []string{"/run/user/1/wi/api.sock"},
		Listen:      []string{"/run/user/1/wi/agents/abc"},
	}
	args := strings.Join(BwrapArgs(p, "/s/root/checkout", "-zsh", false), " ")
	for _, want := range []string{
		"--unshare-all", "--new-session", "--dev /dev", "--die-with-parent",
		"--ro-bind /opt/claude/bin/claude /opt/claude/bin/claude",
		"--ro-bind-try /home/u/.claude/.credentials.json /home/u/.claude/.credentials.json",
		"--bind-try /home/u/.pi/agent/auth.json /home/u/.pi/agent/auth.json",
		"--bind /s/root /s/root", "--ro-bind /s/sandbox/bin /s/sandbox/bin",
		"--bind /run/user/1/wi/api.sock /run/user/1/wi/api.sock",
		"--bind /run/user/1/wi/agents/abc /run/user/1/wi/agents/abc",
		"--chdir /s/root/checkout", "--argv0 -zsh",
	} {
		if !strings.Contains(args, want) {
			t.Errorf("bwrap arguments lack %q: %s", want, args)
		}
	}
	if strings.Contains(args, "--share-net") || !strings.HasSuffix(args, " --") {
		t.Errorf("network none shared, or no separator: %s", args)
	}
	p.Network = NetworkHTTPS
	args = strings.Join(BwrapArgs(p, "", "", true), " ")
	if !strings.Contains(args, "--share-net") || strings.Contains(args, "--new-session") {
		t.Errorf("https or terminal not applied: %s", args)
	}
}

func TestResolveFollowsScriptsAndLinks(t *testing.T) {
	dir := shortDir(t)
	interpreter := filepath.Join(dir, "interp")
	if err := os.WriteFile(interpreter, []byte("#!/bin/sh\nexec /bin/sh \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(dir, "tool")
	if err := os.WriteFile(script, []byte("#!"+interpreter+"\necho tool\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(script, filepath.Join(bin, "named")); err != nil {
		t.Fatal(err)
	}
	executable, err := (Resolver{PATH: bin}).Resolve(context.Background(), "named")
	if err != nil {
		t.Fatal(err)
	}
	if executable.Name != "named" || executable.Path != script || !slices.Contains(executable.Requires, Path{Path: interpreter}) {
		t.Fatalf("resolved %+v", executable)
	}
	if _, err := (Resolver{PATH: bin}).Resolve(context.Background(), "missing"); err == nil {
		t.Fatal("a missing executable resolved")
	}
	if got := nixStorePath("/nix/store/abc-git-2/bin/git"); got != "/nix/store/abc-git-2" {
		t.Fatalf("store path %q", got)
	}
	if got := dedupe([]Path{{Path: "/a/b"}, {Path: "/a", Dir: true}, {Path: "/a/b/c", Dir: true}, {Path: "/z"}, {Path: "/z"}}); len(got) != 2 {
		t.Fatalf("dedupe %+v", got)
	}
}

func TestSeatbeltConformance(t *testing.T) {
	requireSeatbelt(t)
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := shortDir(t)
	config, _ := json.Marshal(Config{Dir: filepath.Join(dir, "slots")})
	slotdrivertest.Run(t, slotdrivertest.Suite{
		Command: []string{executable},
		Config:  config,
		Env:     append(os.Environ(), serveVariable+"="+dir),
	})
}

// seatbeltSlot creates a slot of a seatbelt driver for direct calls.
func seatbeltSlot(t *testing.T, config Config) (Driver, json.RawMessage, json.RawMessage, string) {
	t.Helper()
	requireSeatbelt(t)
	dir := shortDir(t)
	if config.Dir == "" {
		config.Dir = filepath.Join(dir, "slots")
	}
	raw, _ := json.Marshal(config)
	d := NewSeatbelt(config.Dir)
	slot, err := d.Create(context.Background(), raw, slotprotocol.CreateRequest{SlotID: "s1", Owner: "test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Destroy(context.Background(), raw, slot.Handle) })
	return d, raw, slot.Handle, slot.Root
}

func execIn(t *testing.T, d Driver, raw, handle json.RawMessage, request slotprotocol.ExecRequest) (string, int) {
	t.Helper()
	var out bytes.Buffer
	code, err := d.Exec(context.Background(), raw, handle, request, slotprotocol.Stdio{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &out})
	if err != nil {
		t.Fatal(err)
	}
	return out.String(), code
}

// TestSeatbeltEnclosesTheSlot checks the policy against the real kernel:
// the slot and what is granted are reachable, the rest is refused.
func TestSeatbeltEnclosesTheSlot(t *testing.T) {
	outside := shortDir(t)
	secret := filepath.Join(outside, "secret")
	granted := filepath.Join(outside, "granted")
	login := filepath.Join(outside, "login.json")
	for _, file := range []string{secret, granted, login} {
		if err := os.WriteFile(file, []byte("content of "+filepath.Base(file)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	d, raw, handle, root := seatbeltSlot(t, Config{Home: map[string]string{".agent/login.json": login}, Network: NetworkNone})
	if !strings.HasSuffix(root, "/s1/root") {
		t.Fatalf("root %q", root)
	}
	run := func(script string, grants ...slotprotocol.Grant) (string, int) {
		return execIn(t, d, raw, handle, slotprotocol.ExecRequest{Argv: []string{"/bin/sh", "-c", script}, Grants: grants})
	}
	if out, code := run(`printf ok > "$HOME/f" && cat "$HOME/f" && test "$TMPDIR" = "` + root + `/tmp"`); code != 0 || out != "ok" {
		t.Fatalf("slot not writable: %d %q", code, out)
	}
	if out, code := run(`cat "$HOME/.agent/login.json"`); code != 0 || out != "content of login.json" {
		t.Fatalf("home link: %d %q", code, out)
	}
	if out, code := run(`cat "$1"`, slotprotocol.Grant{Path: granted, Access: slotprotocol.GrantRead}); code == 0 {
		t.Fatalf("an argument-less script read something: %q", out)
	}
	if out, code := execIn(t, d, raw, handle, slotprotocol.ExecRequest{Argv: []string{"/bin/sh", "-c", `cat "$0"`, granted}, Grants: []slotprotocol.Grant{{Path: granted, Access: slotprotocol.GrantRead}}}); code != 0 || out != "content of granted" {
		t.Fatalf("granted file: %d %q", code, out)
	}
	if out, code := execIn(t, d, raw, handle, slotprotocol.ExecRequest{Argv: []string{"/bin/sh", "-c", `cat "$0"`, secret}, Grants: []slotprotocol.Grant{{Path: granted, Access: slotprotocol.GrantRead}}}); code == 0 || !strings.Contains(out, "not permitted") {
		t.Fatalf("secret readable: %d %q", code, out)
	}
	if out, code := execIn(t, d, raw, handle, slotprotocol.ExecRequest{Argv: []string{"/bin/sh", "-c", `printf x > "$0"`, granted}, Grants: []slotprotocol.Grant{{Path: granted, Access: slotprotocol.GrantRead}}}); code == 0 {
		t.Fatalf("read grant allowed a write: %q", out)
	}
	if out, code := execIn(t, d, raw, handle, slotprotocol.ExecRequest{Argv: []string{"/bin/ls", outside}}); code == 0 {
		t.Fatalf("listed outside the slot: %q", out)
	}
	// A link planted in the slot leads nowhere.
	if out, code := execIn(t, d, raw, handle, slotprotocol.ExecRequest{Argv: []string{"/bin/sh", "-c", `ln -s "$0" "$HOME/planted" && cat "$HOME/planted"`, secret}}); code == 0 {
		t.Fatalf("followed a planted link: %q", out)
	}
	// The system's programs run; what they could reach beyond the slot
	// is still refused: other applications, the Keychain, the user's files.
	if out, code := execIn(t, d, raw, handle, slotprotocol.ExecRequest{Argv: []string{"/bin/sh", "-c", `/usr/bin/osascript -e 1`}}); code != 0 || out != "1\n" {
		t.Fatalf("a system program: %d %q", code, out)
	}
	for _, script := range []string{
		`/usr/bin/osascript -e 'tell application "System Events" to get name of every process'`,
		`/usr/bin/security find-generic-password -s wi-sandbox-test-none`,
		`/usr/bin/open -g -a TextEdit`,
		`/usr/bin/less "$0" </dev/null`,
	} {
		// less reports a refused file and exits 0.
		if out, code := execIn(t, d, raw, handle, slotprotocol.ExecRequest{Argv: []string{"/bin/sh", "-c", script, secret}}); strings.Contains(out, "content of secret") || code == 0 && !strings.Contains(out, "not permitted") {
			t.Fatalf("%s reached beyond the slot: %q", script, out)
		}
	}
	// With executables listed, a program outside them does not run.
	listed, listedRaw, listedHandle, _ := seatbeltSlot(t, Config{Network: NetworkNone, ExecutablesDefault: ExecutablesListed})
	if out, code := execIn(t, listed, listedRaw, listedHandle, slotprotocol.ExecRequest{Argv: []string{"/bin/sh", "-c", `/usr/bin/osascript -e 1`}}); code == 0 {
		t.Fatalf("ran an executable that was not granted: %q", out)
	}
	if out, code := execIn(t, listed, listedRaw, listedHandle, slotprotocol.ExecRequest{Argv: []string{"/bin/sh", "-c", `printf '#!/bin/sh\necho "$@"\n' > "$HOME/e" && chmod +x "$HOME/e" && "$HOME/e" ran`}}); code == 0 {
		t.Fatalf("ran an executable from the slot: %q", out)
	}
	// The environment is the slot's and the request's only.
	t.Setenv("WI_TEST_SECRET_ENV", "leaked")
	if out, _ := execIn(t, d, raw, handle, slotprotocol.ExecRequest{Argv: []string{"/bin/sh", "-c", `env`}, Env: map[string]string{"GIVEN": "yes"}}); strings.Contains(out, "leaked") || !strings.Contains(out, "GIVEN=yes") {
		t.Fatalf("environment: %q", out)
	}
}

func TestSeatbeltGrantsSocketsAndExecutables(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("Seatbelt is macOS only")
	}
	d, raw, handle, _ := seatbeltSlot(t, Config{Network: NetworkNone})
	outside := shortDir(t)
	tool := filepath.Join(outside, "tool")
	if err := os.WriteFile(tool, []byte("#!/bin/sh\necho granted tool\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, code := execIn(t, d, raw, handle, slotprotocol.ExecRequest{Argv: []string{"/bin/sh", "-c", `tool`}}); code == 0 {
		t.Fatalf("ungranted tool ran: %q", out)
	}
	if out, code := execIn(t, d, raw, handle, slotprotocol.ExecRequest{Argv: []string{"/bin/sh", "-c", `tool`}, Grants: []slotprotocol.Grant{{Path: tool, Access: slotprotocol.GrantExecute}}}); code != 0 || out != "granted tool\n" {
		t.Fatalf("granted tool on PATH: %d %q", code, out)
	}
	if out, code := execIn(t, d, raw, handle, slotprotocol.ExecRequest{Argv: []string{"/bin/sh", "-c", `printf '#!/bin/sh\necho "$@"\n' > "$HOME/e" && chmod +x "$HOME/e" && "$HOME/e" ran`}}); code != 0 || out != "ran\n" {
		t.Fatalf("exec_slot: %d %q", code, out)
	}
}

// TestSeatbeltRefusesLinksInGrantedPaths checks on the real kernel that a
// process may write its granted host paths but not turn them, or anything
// in a granted directory, into a link to a host file.
func TestSeatbeltRefusesLinksInGrantedPaths(t *testing.T) {
	d, raw, handle, _ := seatbeltSlot(t, Config{Network: NetworkNone})
	outside := shortDir(t)
	secret := filepath.Join(outside, "secret")
	logFile := filepath.Join(outside, "runtime.log")
	conversation := filepath.Join(outside, "conversation")
	sockets := filepath.Join(outside, "sockets")
	for _, dir := range []string{conversation, sockets} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{secret, logFile} {
		if err := os.WriteFile(file, []byte(filepath.Base(file)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	grants := []slotprotocol.Grant{{Path: logFile, Access: slotprotocol.GrantWrite}, {Path: conversation, Access: slotprotocol.GrantWrite}, {Path: sockets, Access: slotprotocol.GrantListen}}
	run := func(script string) (string, int) {
		return execIn(t, d, raw, handle, slotprotocol.ExecRequest{Argv: []string{"/bin/sh", "-c", script, secret, logFile, conversation, sockets}, Grants: grants})
	}
	if out, code := run(`printf a >> "$1" && printf b > "$2/session.jsonl" && mkdir "$2/sub" && printf c > "$2/sub/x" && mv "$2/session.jsonl" "$2/moved" && printf d > "$3/note"`); code != 0 {
		t.Fatalf("granted paths not writable: %d %q", code, out)
	}
	for name, script := range map[string]string{
		"log replaced by a link":          `rm -f "$1" && ln -s "$0" "$1"`,
		"link in the conversation":        `ln -s "$0" "$2/session.jsonl"`,
		"link in a conversation subdir":   `ln -s "$0" "$2/sub/y"`,
		"link in the socket directory":    `ln -s "$0" "$3/control.sock"`,
		"link renamed into the directory": `ln -s "$0" "$HOME/l" && mv "$HOME/l" "$2/session.jsonl"`,
		"hard link in the conversation":   `ln "$0" "$2/hard"`,
		"hard link of the slot's own":     `printf x > "$HOME/h" && ln "$HOME/h" "$2/hard"`,
	} {
		if out, code := run(script); code == 0 {
			t.Errorf("%s: allowed: %q", name, out)
		}
	}
	if data, _ := os.ReadFile(secret); string(data) != "secret" {
		t.Fatalf("secret changed: %q", data)
	}
	for _, path := range []string{logFile, filepath.Join(conversation, "session.jsonl"), filepath.Join(conversation, "sub", "y"), filepath.Join(sockets, "control.sock"), filepath.Join(conversation, "hard")} {
		if info, err := os.Lstat(path); err == nil && (info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular()) {
			t.Errorf("%s is a link", path)
		}
	}
}

// A test's local server works where the profile allows this machine's
// ports, which then reach every server on it; a host socket is reached only
// when named.
func TestSeatbeltLocalhostAndConnect(t *testing.T) {
	requireSeatbelt(t)
	host, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	socketPath := filepath.Join(shortDir(t), "host.sock")
	service, err := net.Listen("unix", socketPath)
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	_, port, _ := net.SplitHostPort(host.Addr().String())
	const serve = `use IO::Socket::INET; my $s = IO::Socket::INET->new(Listen => 1, LocalAddr => shift, LocalPort => 0) or die "listen: $!"; IO::Socket::INET->new(PeerAddr => "127.0.0.1", PeerPort => $s->sockport) or die "connect: $!"; $s->accept or die; print "served"`
	const reach = `use IO::Socket::INET; IO::Socket::INET->new(PeerAddr => "127.0.0.1", PeerPort => shift) or die "connect: $!"; print "reached"`
	const unix = `use IO::Socket::UNIX; IO::Socket::UNIX->new(Peer => shift) or die "connect: $!"; print "reached"`
	for _, network := range []string{NetworkNone, NetworkHTTPS} {
		for _, open := range []bool{false, true} {
			config := Config{Network: network, Localhost: open}
			if open {
				config.Connect = []string{socketPath, filepath.Join(filepath.Dir(socketPath), "absent.sock")}
			}
			d, raw, handle, _ := seatbeltSlot(t, config)
			for _, c := range [][]string{{serve, "127.0.0.1"}, {serve, "0.0.0.0"}, {reach, port}, {unix, socketPath}} {
				out, code := execIn(t, d, raw, handle, slotprotocol.ExecRequest{Argv: append([]string{"/usr/bin/perl", "-e"}, c...)})
				if (code == 0) != open {
					t.Errorf("network %s, open %v: %v: %d %q", network, open, c[1], code, out)
				}
			}
		}
	}
}

func runPlain(name string, args ...string) (string, error) {
	out, err := exec.Command(name, args...).CombinedOutput()
	return string(out), err
}

// An executable named through links, a directory link on the way and a
// relative link at the end, records them all; the policy lets the slot
// follow them.
func TestSymlinkChainOfAnExecutable(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(root, "store", "tool-1.0", "bin")
	if err := os.MkdirAll(real, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(real, "tool"), []byte("#!/bin/sh\necho tool\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "store", "tool-1.0"), filepath.Join(root, "profile")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "local", "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../profile/bin/tool", filepath.Join(root, "local", "bin", "tool")); err != nil {
		t.Fatal(err)
	}
	executable, err := Resolver{}.Resolve(t.Context(), filepath.Join(root, "local", "bin", "tool"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{filepath.Join(root, "local", "bin", "tool"), filepath.Join(root, "profile")}
	if executable.Path != filepath.Join(real, "tool") || len(executable.Links) != 2 || executable.Links[0] != want[0] || executable.Links[1] != want[1] {
		t.Fatalf("%+v", executable)
	}
	profile := SeatbeltProfile(Policy{Root: "/slot", Executables: []Executable{executable}})
	for _, link := range want {
		if !strings.Contains(profile, "(literal "+quote(link)+")") {
			t.Errorf("profile does not allow %s:\n%s", link, profile)
		}
	}
	if links, err := symlinkChain("/tmp"); err != nil || len(links) != 0 {
		t.Fatal(links, err)
	}
}

// A read path named through links, as NIX_SSL_CERT_FILE names a CA file,
// grants its target and lets the slot follow the links.
func TestPolicyFollowsLinksOfGrantedPaths(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "store", "ca.crt")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("ca"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "store"), filepath.Join(root, "static")); err != nil {
		t.Fatal(err)
	}
	named := filepath.Join(root, "static", "ca.crt")
	p, err := buildPolicy(Config{Read: []string{named}, Write: []string{filepath.Join(root, "static", "missing.lock")}}, root+"/slot", "", nil, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Read) != 1 || p.Read[0].Path != target || len(p.links()) != 1 || p.links()[0] != filepath.Join(root, "static") {
		t.Fatalf("%+v", p)
	}
	if !strings.Contains(SeatbeltProfile(p), "(literal "+quote(filepath.Join(root, "static"))+")") {
		t.Fatal(SeatbeltProfile(p))
	}
}

// A slot that replaced a path wi grants it (its conversation or socket
// directory) with a link is not granted the link's target on its next exec;
// links above the granted path are the host's and are followed.
func TestOwnGrantsRefuseLinks(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(root, "home", ".ssh")
	item := filepath.Join(root, "items", "a")
	for _, dir := range []string{secret, filepath.Join(item, "sessions")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	conversation := filepath.Join(item, "sessions", "claude")
	if err := os.Symlink(secret, conversation); err != nil {
		t.Fatal(err)
	}
	for _, access := range []string{slotprotocol.GrantWrite, slotprotocol.GrantListen, slotprotocol.GrantRead} {
		if p, err := buildPolicy(Config{}, root+"/slot", "", nil, []slotprotocol.Grant{{Path: conversation, Access: access}}, false); err == nil {
			t.Fatalf("%s grant on a link: %+v", access, p)
		}
	}
	if err := os.Remove(conversation); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(conversation, 0o700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(item, alias); err != nil {
		t.Fatal(err)
	}
	p, err := buildPolicy(Config{}, root+"/slot", "", nil, []slotprotocol.Grant{{Path: filepath.Join(alias, "sessions", "claude"), Access: slotprotocol.GrantWrite}, {Path: filepath.Join(alias, "runtime.log"), Access: slotprotocol.GrantWrite}}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Write) != 2 || p.Write[0].Path != filepath.Join(item, "runtime.log") || p.Write[0].Dir || p.Write[1].Path != conversation || !p.Write[1].Dir {
		t.Fatalf("%+v", p.Write)
	}
}

// Only an exec that asks for pseudo-terminals, a TUI agent's private tmux,
// gets them, and only where the profile allows: a headless agent or a
// command may not open a terminal device, not even one created after its
// policy was made.
func TestSeatbeltTerminalsOnlyWhenAsked(t *testing.T) {
	for _, c := range []struct {
		name      string
		config    *bool
		asked     bool
		terminals bool
	}{
		{"not asked", nil, false, false},
		{"asked", nil, true, true},
		{"asked, refused by the profile", new(bool), true, false},
	} {
		p, err := buildPolicy(Config{Terminals: c.config}, "/s/root", "", nil, nil, c.asked)
		if err != nil {
			t.Fatal(err)
		}
		if p.Terminals != c.terminals || strings.Contains(SeatbeltProfile(p), "ttys") != c.terminals {
			t.Errorf("%s: terminals %v:\n%s", c.name, p.Terminals, SeatbeltProfile(p))
		}
	}
	d, raw, handle, _ := seatbeltSlot(t, Config{Network: NetworkNone})
	master, slave, err := pty.Open()
	if err != nil {
		t.Skipf("no pseudo-terminal: %v", err)
	}
	defer master.Close()
	defer slave.Close()
	script := `(exec 3<>/dev/ptmx) && echo opened-ptmx; (exec 4<>"$0") && echo opened-tty`
	if out, _ := execIn(t, d, raw, handle, slotprotocol.ExecRequest{Argv: []string{"/bin/sh", "-c", script, slave.Name()}}); strings.Contains(out, "opened-") {
		t.Fatalf("an exec that did not ask reached terminals: %q", out)
	}
	if out, _ := execIn(t, d, raw, handle, slotprotocol.ExecRequest{Argv: []string{"/bin/sh", "-c", script, slave.Name()}, Terminals: true}); !strings.Contains(out, "opened-ptmx") || strings.Contains(out, "opened-tty") {
		t.Fatalf("an exec that asked: %q", out)
	}

	// An exec started in a terminal may open that one again, as a tmux
	// server opens its client's, and still no other.
	ownMaster, own, err := pty.Open()
	if err != nil {
		t.Skipf("no pseudo-terminal: %v", err)
	}
	defer ownMaster.Close()
	defer own.Close()
	var out bytes.Buffer
	both := `(exec 4<>"$0") && echo opened-own; (exec 5<>"$1") && echo opened-other`
	request := slotprotocol.ExecRequest{Argv: []string{"/bin/sh", "-c", both, own.Name(), slave.Name()}, Terminals: true}
	if _, err := d.Exec(context.Background(), raw, handle, request, slotprotocol.Stdio{Stdin: own, Stdout: &out, Stderr: &out}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "opened-own") || strings.Contains(out.String(), "opened-other") {
		t.Fatalf("an exec in its own terminal: %q", out.String())
	}
	// The slot's shell makes no terminals and still uses its own.
	out.Reset()
	request.Terminals = false
	if _, err := d.Exec(context.Background(), raw, handle, request, slotprotocol.Stdio{Stdin: own, Stdout: &out, Stderr: &out}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "opened-own") || strings.Contains(out.String(), "opened-other") {
		t.Fatalf("an exec that makes no terminals, in its own: %q", out.String())
	}
}

func TestInheritedTerminals(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("only the macOS sandbox names terminals")
	}
	master, slave, err := pty.Open()
	if err != nil {
		t.Skipf("no pseudo-terminal: %v", err)
	}
	defer master.Close()
	defer slave.Close()
	if got := inheritedTerminals(slave, strings.NewReader(""), (*os.File)(nil)); len(got) != 1 || got[0] != slave.Name() {
		t.Fatalf("inheritedTerminals = %v, want %s", got, slave.Name())
	}
	if got := inheritedTerminals(strings.NewReader("")); len(got) != 0 {
		t.Fatalf("streams that are no terminal: %v", got)
	}
}

func TestProtectedPathsSeeThroughLinks(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home, data := filepath.Join(root, "home"), filepath.Join(root, "data")
	for _, dir := range []string{filepath.Join(home, ".ssh"), filepath.Join(home, ".pi", "agent"), data} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(home, alias); err != nil {
		t.Fatal(err)
	}
	p := Protected{Home: home, Roots: []string{data}}
	for _, path := range []string{alias, filepath.Join(alias, ".ssh", "config"), filepath.Join(alias, ".pi"), root, filepath.Join(data, "x")} {
		if err := p.Check(Config{Read: []string{path}}); err == nil {
			t.Errorf("%s granted", path)
		}
	}
	for _, path := range []string{filepath.Join(alias, ".pi", "agent", "auth.json"), filepath.Join(root, "elsewhere")} {
		if err := p.Check(Config{Write: []string{path}}); err != nil {
			t.Errorf("%s: %v", path, err)
		}
	}
}

// A slot runs the programs of the PATH directories in the home directory
// one by one, never the directories whole, and nothing of wi's own.
func TestSystemExecutablesKeepTheHomeDirectory(t *testing.T) {
	requireSeatbelt(t)
	base := shortDir(t)
	home := filepath.Join(base, "home")
	homeBin := filepath.Join(home, ".local", "bin")
	outsideBin := filepath.Join(base, "tools", "bin")
	wiRoot := filepath.Join(base, "wi")
	wiBin := filepath.Join(wiRoot, "bin")
	for _, dir := range []string{homeBin, outsideBin, wiBin, filepath.Join(home, ".ssh")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path, content string, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(homeBin, "hometool"), "#!/bin/sh\necho home-tool-ran\n", 0o755)
	write(filepath.Join(homeBin, "notes.txt"), "not a program", 0o644)
	write(filepath.Join(home, ".ssh", "key"), "#!/bin/sh\necho key\n", 0o755)
	if err := os.Symlink(filepath.Join(home, ".ssh", "key"), filepath.Join(homeBin, "sshkey")); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(home, "private"), "content of private", 0o600)
	write(filepath.Join(outsideBin, "outsidetool"), "#!/bin/sh\necho outside-tool-ran\n", 0o755)
	write(filepath.Join(wiBin, "witool"), "#!/bin/sh\necho wi-tool-ran\n", 0o755)

	d := NewSeatbelt(filepath.Join(base, "slots"))
	d.SearchPath = strings.Join([]string{homeBin, outsideBin, wiBin, "/usr/bin", "/bin"}, ":")
	d.Protected = Protected{Home: home, Roots: []string{wiRoot}}

	found := d.findTools(d.SearchPath)
	resolvedOutside, _ := filepath.EvalSymlinks(outsideBin)
	if !containsPath(found.Dirs, resolvedOutside) || containsPath(found.Dirs, homeBin) || containsPath(found.Dirs, wiBin) {
		t.Fatalf("tool directories %v", found.Dirs)
	}
	if len(found.Home) != 1 || found.Home[0] != homeBin || len(found.PATH) != 3 || found.PATH[0] != outsideBin {
		t.Fatalf("home %v, PATH %v", found.Home, found.PATH)
	}

	raw, _ := json.Marshal(Config{Dir: filepath.Join(base, "slots"), Network: NetworkNone})
	slot, err := d.Create(context.Background(), raw, slotprotocol.CreateRequest{SlotID: "s1", Owner: "test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Destroy(context.Background(), raw, slot.Handle) })
	run := func(script string) (string, int) {
		return execIn(t, d, raw, slot.Handle, slotprotocol.ExecRequest{Argv: []string{"/bin/sh", "-c", script, home}})
	}
	if out, code := run(`hometool && outsidetool`); code != 0 || out != "home-tool-ran\noutside-tool-ran\n" {
		t.Fatalf("PATH programs: %d %q", code, out)
	}
	for _, script := range []string{`witool`, `sshkey`, `cat "$0/private"`, `ls "$0/.local/bin"`, `cat "$0/.local/bin/notes.txt"`} {
		if out, code := run(script); code == 0 {
			t.Fatalf("%s: %q", script, out)
		}
	}
}

func containsPath(paths []Path, path string) bool {
	for _, p := range paths {
		if p.Path == path {
			return true
		}
	}
	return false
}

// The daemon's certificate bundle reaches a slot: its variable is set and
// its file readable. One in a protected path is left out.
func TestSeatbeltPassesCertificateBundles(t *testing.T) {
	requireSeatbelt(t)
	base := shortDir(t)
	home := filepath.Join(base, "home")
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	bundle := filepath.Join(base, "certs", "ca.pem")
	if err := os.MkdirAll(filepath.Dir(bundle), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bundle, []byte("certificates"), 0o644); err != nil {
		t.Fatal(err)
	}
	hidden := filepath.Join(home, ".ssh", "id")
	if err := os.WriteFile(hidden, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	original := lookupEnv
	t.Cleanup(func() { lookupEnv = original })
	lookupEnv = func(name string) (string, bool) {
		switch name {
		case "NIX_SSL_CERT_FILE":
			return bundle, true
		case "SSL_CERT_FILE":
			return hidden, true
		}
		return "", false
	}
	d := NewSeatbelt(filepath.Join(base, "slots"))
	d.Protected = Protected{Home: home}
	raw, _ := json.Marshal(Config{Dir: filepath.Join(base, "slots"), Network: NetworkNone, ExecutablesDefault: ExecutablesListed})
	slot, err := d.Create(context.Background(), raw, slotprotocol.CreateRequest{SlotID: "s1", Owner: "test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Destroy(context.Background(), raw, slot.Handle) })
	out, code := execIn(t, d, raw, slot.Handle, slotprotocol.ExecRequest{Argv: []string{"/bin/sh", "-c", `cat "$NIX_SSL_CERT_FILE"; echo " [${SSL_CERT_FILE:-unset}]"`}})
	if code != 0 || out != "certificates [unset]\n" {
		t.Fatalf("certificate bundle: %d %q", code, out)
	}
}

// A package prefix's programs run; its configuration and service data
// (Homebrew's etc and var: databases, configurations with credentials) stay
// unreadable.
func TestPackagePrefixKeepsItsStateOut(t *testing.T) {
	requireSeatbelt(t)
	base := shortDir(t)
	prefix := filepath.Join(base, "homebrew")
	for _, dir := range []string{"bin", "etc", "var/postgres", "Cellar/tool/1.0/bin"} {
		if err := os.MkdirAll(filepath.Join(prefix, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	tool := filepath.Join(prefix, "Cellar", "tool", "1.0", "bin", "tool")
	if err := os.WriteFile(tool, []byte("#!/bin/sh\necho tool-ran\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(tool, filepath.Join(prefix, "bin", "tool")); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"etc/nginx.conf", "var/postgres/pg_hba.conf", "README.md"} {
		if err := os.WriteFile(filepath.Join(prefix, file), []byte("secret of "+file), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	original := packagePrefixes
	t.Cleanup(func() { packagePrefixes = original })
	packagePrefixes = []string{prefix}

	d := NewSeatbelt(filepath.Join(base, "slots"))
	d.SearchPath = filepath.Join(prefix, "bin") + ":/usr/bin:/bin"
	raw, _ := json.Marshal(Config{Dir: filepath.Join(base, "slots"), Network: NetworkNone})
	slot, err := d.Create(context.Background(), raw, slotprotocol.CreateRequest{SlotID: "s1", Owner: "test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Destroy(context.Background(), raw, slot.Handle) })
	run := func(script string) (string, int) {
		return execIn(t, d, raw, slot.Handle, slotprotocol.ExecRequest{Argv: []string{"/bin/sh", "-c", script, prefix}})
	}
	if out, code := run(`tool`); code != 0 || out != "tool-ran\n" {
		t.Fatalf("prefix program: %d %q", code, out)
	}
	for _, file := range []string{"etc/nginx.conf", "var/postgres/pg_hba.conf", "README.md"} {
		if out, _ := run(`cat "$0/` + file + `"`); strings.Contains(out, "secret of") {
			t.Fatalf("read %s: %q", file, out)
		}
	}
	if out, code := run(`ls "$0/var"`); code == 0 {
		t.Fatalf("listed var: %q", out)
	}
}

// Git in a slot commits as the daemon's user, as in a host worktree: the
// slot's home has its own, empty otherwise.
func TestSeatbeltCommitsAsTheUser(t *testing.T) {
	d, raw, handle, _ := seatbeltSlot(t, Config{Network: NetworkNone})
	host, err := exec.Command("git", "config", "--global", "--get", "user.email").Output()
	if err != nil || strings.TrimSpace(string(host)) == "" {
		t.Skip("no global Git identity on this host")
	}
	out, code := execIn(t, d, raw, handle, slotprotocol.ExecRequest{Argv: []string{"/bin/sh", "-c", `cd "$HOME" && git init -q repo && cd repo && git -c user.useConfigOnly=true commit -q --allow-empty -m x && git log -1 --format=%ae`}})
	if code != 0 || strings.TrimSpace(out) != strings.TrimSpace(string(host)) {
		t.Fatalf("commit in the slot: %d %q", code, out)
	}
}
