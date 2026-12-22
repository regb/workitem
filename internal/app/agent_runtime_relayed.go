package app

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	driverprotocol "github.com/regb/workitem/agentdriver/protocol"
	"github.com/regb/workitem/internal/agent"
	"github.com/regb/workitem/internal/agentdriver"
	agentcore "github.com/regb/workitem/internal/app/core/primaryagent"
	workspacecore "github.com/regb/workitem/internal/app/core/workspace"
	"github.com/regb/workitem/internal/credential"
	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/slotagent"
	"github.com/regb/workitem/internal/slotchannel"
	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
)

// A relayed slot is one the host cannot reach directly: a container or a VM
// whose sockets and files the host does not share. The runtime host stays
// here, owning the runtime as for any slot; the agent's driver runs in the
// slot, started by a slot agent (`wi internal-slot-agent`) over one
// long-lived exec of the slot's driver. Through that slot agent:
//
//   - the host's control and live-content sockets reach the driver's in the
//     slot;
//   - the driver's bootstrap and event connections, and the agent's own wi
//     commands, reach the runtime host and the daemon's public socket;
//   - the conversation is copied in before the launch, and mirrored back to
//     the host's canonical copy as it grows, as is the driver's log.
//
// The slot holds the runtime's item credential, as any slot does, and
// nothing else of the host's.

// eventFlushTimeout bounds how long an event waits for the conversation it
// follows. It is well within the time drivers give an event to be taken
// (500ms for Claude): a slow copy must not lose the event.
const eventFlushTimeout = 250 * time.Millisecond

// eventReadTimeout bounds how long a connection from the slot may take to
// send its event.
const eventReadTimeout = 5 * time.Second

// readEvent reads the event a driver's connection starts with, and returns
// all it read, to pass on. What is not an event is left for the host's event
// socket to refuse.
func readEvent(stream io.ReadCloser) ([]byte, driverprotocol.RuntimeEvent) {
	timer := time.AfterFunc(eventReadTimeout, func() { _ = stream.Close() })
	defer timer.Stop()
	// One byte more than the event socket accepts, so it refuses a longer one.
	reader := bufio.NewReader(io.LimitReader(stream, 1<<20+1))
	start, _ := reader.ReadBytes('\n')
	var event driverprotocol.RuntimeEvent
	_ = json.Unmarshal(start, &event)
	rest, _ := reader.Peek(reader.Buffered())
	return append(start, rest...), event
}

// followsConversation reports the events that say the conversation has
// something to read: a message or a turn ended. Pi may report the end of a
// turn by its state alone, before the turn's own event.
func followsConversation(event driverprotocol.RuntimeEvent) bool {
	switch event.Type {
	case driverprotocol.EventAgentSettled, driverprotocol.EventTurnEnded, driverprotocol.EventMessageCompleted:
		return true
	case driverprotocol.EventRuntimeStatus:
		return event.AgentState == "idle" || event.AgentState == "failed"
	}
	return false
}

// relayedRuntime is what a relayed launch needs of its slot.
type relayedRuntime struct {
	slot      workspacecore.Slot
	placement *model.Placement
	spec      agentcore.ExecutionSpec
	// Paths in the slot.
	binary, base, control, events, api, bootstrap, credential, logDir, conversation string
}

// relayedPaths places a runtime's files in the slot: under the slot's root,
// short enough for Unix socket addresses, and private to the runtime. The
// conversation's copy is the slot's, across runtimes.
func relayedPaths(p *model.Placement, spec agentcore.ExecutionSpec) relayedRuntime {
	sum := sha256.Sum256([]byte(spec.RuntimeID))
	base := path.Join(p.Root, "r", hex.EncodeToString(sum[:4]))
	return relayedRuntime{
		placement:    p,
		spec:         spec,
		base:         base,
		control:      path.Join(base, "control.sock"),
		events:       path.Join(base, "events.sock"),
		api:          path.Join(base, "api.sock"),
		bootstrap:    path.Join(base, "driver.sock"),
		credential:   path.Join(base, "credential"),
		logDir:       path.Join(base, "log"),
		conversation: path.Join(p.Root, "conversation"),
	}
}

// inSlot maps a host path under the conversation directory to the slot's
// copy, and the log to the slot's log. Any other host path has no place in
// the slot; what is not a path, such as a session ID, stays.
func (r relayedRuntime) inSlot(hostPath string) (string, error) {
	if !filepath.IsAbs(hostPath) {
		return hostPath, nil
	}
	if r.spec.ConversationDir != "" {
		if rel, err := filepath.Rel(r.spec.ConversationDir, hostPath); err == nil && (filepath.IsLocal(rel) || rel == ".") {
			return path.Join(r.conversation, filepath.ToSlash(rel)), nil
		}
	}
	if hostPath == r.spec.LogPath {
		return path.Join(r.logDir, filepath.Base(hostPath)), nil
	}
	return "", fmt.Errorf("the host path %s has no copy in the slot", hostPath)
}

// rewrite is the launch request the driver in the slot gets: the slot's
// paths in place of the host's.
func (r relayedRuntime) rewrite(request driverprotocol.LaunchRequest) (driverprotocol.LaunchRequest, error) {
	var err error
	request.Runtime.CWD = r.slot.Path()
	request.Runtime.ControlSocketPath = r.control
	request.Runtime.EventSocketPath = r.events
	if request.Runtime.LogPath, err = r.inSlot(request.Runtime.LogPath); err != nil {
		return request, fmt.Errorf("the runtime's log: %w", err)
	}
	if request.Conversation.Locator, err = r.inSlot(request.Conversation.Locator); err != nil {
		return request, fmt.Errorf("the conversation: %w", err)
	}
	request.Environment = r.environment(request.Environment)
	request.Config = slotAgentConfig(request.Config)
	return request, nil
}

// slotAgentConfig is an agent profile's configuration in a slot. Its
// executable, when it names a path on this host, becomes the agent of the
// same name on the slot's PATH.
func slotAgentConfig(config json.RawMessage) json.RawMessage {
	var settings map[string]json.RawMessage
	if json.Unmarshal(config, &settings) != nil {
		return config
	}
	var executable string
	if json.Unmarshal(settings["executable"], &executable) != nil || !filepath.IsAbs(executable) {
		return config
	}
	settings["executable"], _ = json.Marshal(filepath.Base(executable))
	changed, err := json.Marshal(settings)
	if err != nil {
		return config
	}
	return changed
}

// environment maps the agent's WI_* paths to the slot's.
func (r relayedRuntime) environment(given map[string]string) map[string]string {
	env := map[string]string{}
	for key, value := range given {
		env[key] = value
	}
	set := func(key, value string) {
		if _, ok := env[key]; ok {
			env[key] = value
		}
	}
	set("WI_WORKTREE", r.slot.Path())
	set("WI_DIR", r.placement.Root)
	set("WI_AGENT_CONTROL_SOCKET", r.control)
	set("WI_AGENT_EVENT_SOCKET", r.events)
	set("WI_AGENT_CONVERSATION_DIR", r.conversation)
	delete(env, credential.FileVariable)
	if r.spec.CredentialPath != "" {
		env[credential.FileVariable] = r.credential
	}
	env[credential.APISocketVariable] = r.api
	env["WI_SLOT_TRANSPORT"] = model.TransportRelayed
	return env
}

// slotBinary is the wi build for a slot's platform: this executable when the
// slot runs on this platform, else the build installed next to it as
// wi-OS-ARCH.
func (a *App) slotBinary(p *model.Placement) (string, error) {
	self := strings.TrimSpace(a.SelfPath)
	if self == "" {
		executable, err := os.Executable()
		if err != nil {
			return "", err
		}
		self = executable
	}
	if p.OS == "" || (p.OS == runtime.GOOS && p.Arch == runtime.GOARCH) {
		return self, nil
	}
	if err := (slotprotocol.Platform{OS: p.OS, Arch: p.Arch}).Validate(); err != nil {
		return "", err
	}
	candidate := filepath.Join(filepath.Dir(self), "wi-"+p.OS+"-"+p.Arch)
	if info, err := os.Stat(candidate); err != nil || !info.Mode().IsRegular() {
		return "", fmt.Errorf("no wi build for the slot's platform %s/%s next to %s: build it with scripts/install-local", p.OS, p.Arch, self)
	}
	return candidate, nil
}

// ensureSlotBinary puts this build of wi in the slot, unless the slot
// already has it, and returns its path there.
func (a *App) ensureSlotBinary(ctx context.Context, slot slotExec, p *model.Placement) (string, error) {
	local, err := a.slotBinary(p)
	if err != nil {
		return "", err
	}
	return uploadExecutable(ctx, slot, p, local, "wi")
}

// uploadExecutable puts a host executable in the slot's bin directory,
// named by its content, unless the slot already has it, and returns its
// path there.
func uploadExecutable(ctx context.Context, slot slotExec, p *model.Placement, local, name string) (string, error) {
	digest, err := executableDigest(local)
	if err != nil {
		return "", err
	}
	// Its own directory, so that the slot finds it by its name on PATH.
	remote := path.Join(p.Root, "bin", digest, name)
	// What a slot held under another claim is not trusted: a warm slot's
	// bin is removed when it is claimed, and the upload made again.
	present := p.SlotID + "\x00" + p.ClaimID + "\x00" + remote
	if _, ok := slotExecutables.Load(present); ok {
		return remote, nil
	}
	if code, err := slot.Exec(ctx, workspacecore.ExecRequest{Argv: []string{"/bin/sh", "-c", `test -x "$1"`, "sh", remote}, Stdout: io.Discard, Stderr: io.Discard}); err == nil && code == 0 {
		slotExecutables.Store(present, struct{}{})
		return remote, nil
	}
	data, err := os.ReadFile(local)
	if err != nil {
		return "", err
	}
	if sum := sha256.Sum256(data); hex.EncodeToString(sum[:8]) != digest {
		executableDigests.Delete(local)
		return "", fmt.Errorf("%s changed while being put in the slot; retry", local)
	}
	// The upload goes to a temporary name, renamed once whole, so a slot
	// never runs half a binary.
	script := `set -e; mkdir -p "$(dirname "$1")"; cat > "$1.part"; chmod 755 "$1.part"; mv -f "$1.part" "$1"`
	var stderr bytes.Buffer
	code, err := slot.Exec(ctx, workspacecore.ExecRequest{Argv: []string{"/bin/sh", "-c", script, "sh", remote}, Stdin: bytes.NewReader(data), Stdout: io.Discard, Stderr: &stderr})
	if err != nil {
		return "", fmt.Errorf("upload %s into the slot: %w", name, err)
	}
	if code != 0 {
		return "", fmt.Errorf("upload %s into the slot: exit %d: %s", name, code, strings.TrimSpace(stderr.String()))
	}
	slotExecutables.Store(present, struct{}{})
	return remote, nil
}

// slotExec runs a process in a slot: a claim's slot, or the doctor's
// throwaway one.
type slotExec interface {
	Exec(context.Context, workspacecore.ExecRequest) (int, error)
}

// slotExecutables remembers the executables put in each slot, by slot ID,
// claim and path, so that a file operation does not check for wi again. A
// warm slot taken by another claim is checked, and uploaded to, again.
var slotExecutables sync.Map

// executableDigests caches the content digests of host executables, by path,
// as long as their size and modification time stay the same.
var executableDigests sync.Map

type executableDigestEntry struct {
	size    int64
	modTime time.Time
	digest  string
}

// executableDigest names a host executable's content: 16 hex digits of its
// SHA-256.
func executableDigest(local string) (string, error) {
	info, err := os.Stat(local)
	if err != nil {
		return "", err
	}
	if cached, ok := executableDigests.Load(local); ok {
		entry := cached.(executableDigestEntry)
		if entry.size == info.Size() && entry.modTime.Equal(info.ModTime()) {
			return entry.digest, nil
		}
	}
	file, err := os.Open(local)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	digest := hex.EncodeToString(hash.Sum(nil)[:8])
	executableDigests.Store(local, executableDigestEntry{size: info.Size(), modTime: info.ModTime(), digest: digest})
	return digest, nil
}

// startSlotAgent runs the slot agent over the slot's exec and connects to
// it. The agent's diagnostics go to logOut. Ending ctx stops it.
func (a *App) startSlotAgent(ctx context.Context, slot workspacecore.Slot, binary string, logOut io.Writer) (*slotagent.Client, <-chan error, error) {
	toAgent, agentStdin := io.Pipe()
	agentStdout, fromAgent := io.Pipe()
	exited := make(chan error, 1)
	go func() {
		code, err := slot.Exec(ctx, workspacecore.ExecRequest{Argv: []string{binary, slotagent.Command}, Stdin: toAgent, Stdout: fromAgent, Stderr: logOut})
		if err == nil && code != 0 {
			err = fmt.Errorf("slot agent exited with code %d", code)
		}
		_ = fromAgent.CloseWithError(io.EOF)
		_ = toAgent.Close()
		exited <- err
	}()
	client := slotagent.NewClient(agentStdout, agentStdin, agentStdin)
	return client, exited, nil
}

// execRelayed runs the agent's driver in a relayed slot. driverPath and
// args are the driver's command on the host; a bundled driver runs as the
// slot's copy of wi.
func (a *App) execRelayed(ctx context.Context, manifest model.Manifest, slot workspacecore.Slot, spec agentcore.ExecutionSpec, explicit []string, run func(ctx context.Context, ready func(driverprotocol.Ready)) error) error {
	p := manifest.Checkout.Claim.Placement
	r := relayedPaths(p, spec)
	r.slot = slot
	// What this side has to say goes to its stderr, the runtime's log.
	logOut := io.Writer(os.Stderr)
	binary, err := a.ensureSlotBinary(ctx, slot, p)
	if err != nil {
		return err
	}
	r.binary = binary
	agentCtx, stopAgent := context.WithCancel(context.WithoutCancel(ctx))
	defer stopAgent()
	client, exited, err := a.startSlotAgent(agentCtx, slot, binary, logOut)
	if err != nil {
		return err
	}
	defer stopSlotAgent(client, exited, stopAgent)
	// The runtime's files in the slot (its credential, sockets, log and
	// tmux socket) go with it, once its mirrors stopped: what a runtime
	// leaves is never another's.
	defer func() {
		cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		_, _ = client.Exec(cleanCtx, slotagent.ExecRequest{Argv: []string{"/bin/rm", "-rf", r.base}}, nil, io.Discard, io.Discard)
	}()

	// The slot's copy of the conversation starts from the host's, which is
	// canonical; what the agent appends comes back.
	if spec.ConversationDir != "" {
		if err := client.CopyIn(ctx, spec.ConversationDir, r.conversation); err != nil {
			return fmt.Errorf("copy the conversation into the slot: %w", err)
		}
	}
	var mirrors []*slotagent.Mirror
	// What the slot may write on the host, the conversation it had
	// included.
	budget := slotagent.NewBudget(slotagent.MaxMirrorTotal)
	flush := func() {
		for _, m := range mirrors {
			flushCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			if err := m.Flush(flushCtx); err != nil {
				fmt.Fprintf(logOut, "relayed agent: copy back from the slot: %v\n", err)
			}
			cancel()
		}
	}
	defer func() {
		for _, m := range mirrors {
			_ = m.Close()
		}
	}()
	// settleConversation brings the host's conversation up to what the slot
	// has now.
	settleConversation := func() {}
	if spec.ConversationDir != "" {
		m, err := client.Mirror(r.conversation, spec.ConversationDir, budget)
		if err != nil {
			return err
		}
		mirrors = append(mirrors, m)
		settleConversation = func() {
			flushCtx, cancel := context.WithTimeout(ctx, eventFlushTimeout)
			defer cancel()
			_ = m.Flush(flushCtx)
		}
	}
	if spec.LogPath != "" {
		m, err := client.Mirror(r.logDir, filepath.Join(filepath.Dir(spec.LogPath), "slot-"+path.Base(r.base)), budget)
		if err != nil {
			return err
		}
		mirrors = append(mirrors, m)
	}
	if spec.CredentialPath != "" {
		data, err := os.ReadFile(spec.CredentialPath)
		if err != nil {
			return fmt.Errorf("read the runtime's credential: %w", err)
		}
		if err := client.WriteFile(ctx, r.credential, data); err != nil {
			return fmt.Errorf("write the runtime's credential into the slot: %w", err)
		}
	}

	// Connections from the slot reach these host sockets, and only these.
	stops := []func(){}
	defer func() {
		for _, stop := range stops {
			stop()
		}
	}()
	listen := func(slotPath, hostPath string, accept func(*slotchannel.Stream) []byte) error {
		stop, err := client.Listen(slotPath, func(stream *slotchannel.Stream) {
			// accept reads the start of the connection, to pass on first.
			var start []byte
			if accept != nil {
				start = accept(stream)
			}
			conn, err := (&net.Dialer{Timeout: 5 * time.Second}).Dial("unix", hostPath)
			if err != nil {
				_ = stream.Close()
				return
			}
			if _, err := conn.Write(start); err != nil {
				_ = conn.Close()
				_ = stream.Close()
				return
			}
			slotchannel.Join(stream, conn)
		})
		if err == nil {
			stops = append(stops, stop)
		}
		return err
	}
	// The driver connects once per event, after writing what the event is
	// about. One that ends a message or a turn never overtakes the
	// conversation: whoever sees a turn settled finds its answer in the
	// host's history, unless the copy takes longer than eventFlushTimeout.
	// Other events, such as those of each tool call, do not wait for it.
	acceptEvent := func(stream *slotchannel.Stream) []byte {
		start, event := readEvent(stream)
		if followsConversation(event) {
			settleConversation()
		}
		return start
	}
	if err := listen(r.events, spec.EventSocketPath, acceptEvent); err != nil {
		return err
	}
	if a.APISocketPath != "" {
		if err := listen(r.api, a.APISocketPath, nil); err != nil {
			return err
		}
	}
	// Connections to the runtime's control socket on the host reach the
	// driver's in the slot.
	listener, err := listenHostSocket(spec.ControlSocketPath)
	if err != nil {
		return fmt.Errorf("forward the runtime's socket into the slot: %w", err)
	}
	defer listener.Close()
	go forwardInto(listener, client, r.control)
	// Live content is served on the host, from one subscription to the
	// driver's in the slot, however many readers follow it.
	hostContent := driverprotocol.ContentSocketPath(spec.ControlSocketPath)
	_ = os.Remove(hostContent)
	content, err := driverprotocol.ListenContent(hostContent, spec.RuntimeID, spec.WorkItemID, false)
	if err != nil {
		return fmt.Errorf("serve the relayed agent's live content: %w", err)
	}
	defer content.Close()
	relayCtx, stopRelay := context.WithCancel(ctx)
	defer stopRelay()
	var relayOnce sync.Once
	ready := func(ready driverprotocol.Ready) {
		if ready.Capabilities.LiveContent {
			relayOnce.Do(func() {
				go relayContent(relayCtx, func(ctx context.Context) (net.Conn, error) {
					stream, err := client.Dial(driverprotocol.ContentSocketPath(r.control))
					if err != nil {
						return nil, err
					}
					near, far := net.Pipe()
					go slotchannel.Join(stream, far)
					return near, nil
				}, spec.RuntimeID, spec.WorkItemID, content)
			})
		}
	}

	var bootstrapOnce sync.Once
	driverCtx := agentdriver.WithLaunchRewrite(ctx, r.rewrite)
	driverCtx = agentdriver.WithExecutor(driverCtx, func(ctx context.Context, driverPath string, args, env []string) error {
		// The driver's bootstrap socket is the runtime host's: connections
		// to the slot's reach it.
		var hostBootstrap string
		for _, entry := range env {
			if value, ok := strings.CutPrefix(entry, driverprotocol.BootstrapSocketEnv+"="); ok {
				hostBootstrap = value
			}
		}
		var listenErr error
		bootstrapOnce.Do(func() { listenErr = listen(r.bootstrap, hostBootstrap, nil) })
		if listenErr != nil {
			return listenErr
		}
		argv, err := a.relayedDriverCommand(ctx, slot, p, driverPath, args, binary)
		if err != nil {
			return err
		}
		request := workspacecore.ExecRequest{Environment: env, Explicit: explicit}
		processEnv := workspacecore.EnclosedEnvironment(p.PassEnvironment, request)
		for key, value := range r.environment(processEnv) {
			processEnv[key] = value
		}
		processEnv[driverprotocol.BootstrapSocketEnv] = r.bootstrap
		if spec.Mode == agent.ModeTUI {
			return a.execRelayedTUI(ctx, slot, client, r, argv, processEnv)
		}
		code, err := client.Exec(ctx, slotagent.ExecRequest{Argv: argv, Env: processEnv, Dir: slot.Path(), PathPrepend: []string{path.Dir(binary)}}, nil, os.Stdout, os.Stderr)
		if err != nil {
			return relayedError(client, err)
		}
		if code != 0 {
			return fmt.Errorf("agent driver exited with code %d", code)
		}
		return ctx.Err()
	})
	runErr := run(driverCtx, ready)
	// What the driver wrote last reaches the host before the slot agent
	// goes.
	flush()
	return runErr
}

// runRelayedCommand runs shell code in a relayed slot, under a slot agent of
// its own: the command's wi reaches the daemon as the item, through the
// credential file it was given, written into the slot for the command's
// life, and the daemon's public socket.
func (a *App) runRelayedCommand(ctx context.Context, slot workspacecore.Slot, p *model.Placement, command string, env map[string]string, explicit []string, out io.Writer, credentialFile string) (int, error) {
	binary, err := a.ensureSlotBinary(ctx, slot, p)
	if err != nil {
		return 0, err
	}
	agentCtx, stopAgent := context.WithCancel(context.WithoutCancel(ctx))
	defer stopAgent()
	client, exited, err := a.startSlotAgent(agentCtx, slot, binary, out)
	if err != nil {
		return 0, err
	}
	defer stopSlotAgent(client, exited, stopAgent)
	var nonce [4]byte
	_, _ = rand.Read(nonce[:])
	base := path.Join(p.Root, "c", hex.EncodeToString(nonce[:]))
	r := relayedRuntime{slot: slot, placement: p, spec: agentcore.ExecutionSpec{CredentialPath: credentialFile}, base: base, api: path.Join(base, "api.sock"), credential: path.Join(base, "credential")}
	// The command's files go with it, its credential first.
	defer func() {
		cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		_, _ = client.Exec(cleanCtx, slotagent.ExecRequest{Argv: []string{"/bin/rm", "-rf", base}}, nil, io.Discard, io.Discard)
	}()
	if credentialFile != "" {
		data, err := os.ReadFile(credentialFile)
		if err != nil {
			return 0, fmt.Errorf("read the command's credential: %w", err)
		}
		if err := client.WriteFile(ctx, r.credential, data); err != nil {
			return 0, relayedError(client, fmt.Errorf("write the command's credential into the slot: %w", err))
		}
	}
	if a.APISocketPath != "" {
		stop, err := client.Listen(r.api, func(stream *slotchannel.Stream) {
			conn, err := (&net.Dialer{Timeout: 5 * time.Second}).Dial("unix", a.APISocketPath)
			if err != nil {
				_ = stream.Close()
				return
			}
			slotchannel.Join(stream, conn)
		})
		if err != nil {
			return 0, relayedError(client, err)
		}
		defer stop()
	}
	processEnv := workspacecore.EnclosedEnvironment(p.PassEnvironment, workspacecore.ExecRequest{Environment: exactRuntimeEnvironment(env), Explicit: explicit})
	processEnv = r.environment(processEnv)
	if a.APISocketPath == "" {
		delete(processEnv, credential.APISocketVariable)
	}
	code, err := client.Exec(ctx, slotagent.ExecRequest{Argv: []string{"/bin/sh", "-c", command}, Env: processEnv, Dir: slot.Path(), PathPrepend: []string{path.Dir(binary)}}, nil, out, out)
	if ctx.Err() != nil {
		// Stopped, as a command in any slot is when its time is up.
		return -1, nil
	}
	if err != nil {
		return 0, relayedError(client, err)
	}
	return code, nil
}

// stopSlotAgent ends the slot agent's session, which it leaves on its own,
// and stops its exec only if it does not.
func stopSlotAgent(client *slotagent.Client, exited <-chan error, stop func()) {
	_ = client.Close()
	select {
	case <-exited:
		stop()
		return
	case <-time.After(5 * time.Second):
	}
	stop()
	select {
	case <-exited:
	case <-time.After(10 * time.Second):
	}
}

// execRelayedTUI runs a TUI agent's driver in a private tmux in the slot,
// whose client a terminal exec of the slot's driver attaches to the user's
// terminal: the runtime host's, a pane of the user's tmux. The driver's
// sockets still cross through the slot agent.
func (a *App) execRelayedTUI(ctx context.Context, slot workspacecore.Slot, client *slotagent.Client, r relayedRuntime, argv []string, env map[string]string) error {
	tmux, command := privateTmux(path.Join(r.base, "tmux.sock"), argv)
	defer func() {
		// The client ending (a cancelled runtime) leaves the server and the
		// driver running; stop them.
		stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		_, _ = client.Exec(stop, slotagent.ExecRequest{Argv: append(append([]string(nil), tmux...), "kill-server")}, nil, io.Discard, io.Discard)
	}()
	// The slot's copy of wi on PATH, for the agent's own wi commands, as
	// the slot agent gives every process it starts.
	command = append([]string{"sh", "-c", `PATH="$1:$PATH"; export PATH; shift; exec "$@"`, "sh", path.Dir(r.binary)}, command...)
	explicit := make([]string, 0, len(env))
	list := make([]string, 0, len(env))
	for key, value := range env {
		explicit = append(explicit, key)
		list = append(list, key+"="+value)
	}
	sort.Strings(list)
	code, err := slot.Exec(ctx, workspacecore.ExecRequest{
		Argv: command, Environment: list, Explicit: explicit,
		Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr,
		// The process keeps the runtime host's terminal: the driver
		// allocates one in the slot and relays it.
		InheritProcessGroup: true,
		Terminals:           true,
	})
	if err != nil {
		return relayedError(client, err)
	}
	if code != 0 {
		return fmt.Errorf("agent tmux exited with code %d", code)
	}
	return ctx.Err()
}

// relayedDriverCommand is the driver's command in the slot. A driver bundled
// in wi runs as the slot's copy of wi. A driver configured as a host
// executable is uploaded too: itself when the slot runs this platform, else
// the build next to it named with the slot's (DRIVER-OS-ARCH). A command
// named without a host path is one the slot provides.
func (a *App) relayedDriverCommand(ctx context.Context, slot workspacecore.Slot, p *model.Placement, driverPath string, args []string, binary string) ([]string, error) {
	self := strings.TrimSpace(a.SelfPath)
	if self == "" {
		self, _ = os.Executable()
	}
	if driverPath == self || (self != "" && sameFile(driverPath, self)) {
		return append([]string{binary}, args...), nil
	}
	if !filepath.IsAbs(driverPath) {
		return append([]string{driverPath}, args...), nil
	}
	if p.OS != "" && (p.OS != runtime.GOOS || p.Arch != runtime.GOARCH) {
		// As for wi, a build for the slot's platform may lie next to it.
		build := driverPath + "-" + p.OS + "-" + p.Arch
		if info, err := os.Stat(build); err != nil || !info.Mode().IsRegular() {
			return nil, fmt.Errorf("agent driver %s is built for this host, not the slot's %s/%s; put its build for that platform next to it as %s, or configure a driver command the slot provides", driverPath, p.OS, p.Arch, filepath.Base(build))
		}
		driverPath = build
	}
	remote, err := uploadExecutable(ctx, slot, p, driverPath, "driver")
	if err != nil {
		return nil, err
	}
	return append([]string{remote}, args...), nil
}

func sameFile(a, b string) bool {
	ai, err := os.Stat(a)
	if err != nil {
		return false
	}
	bi, err := os.Stat(b)
	return err == nil && os.SameFile(ai, bi)
}

// relayedError explains a failure with why the slot agent's session ended,
// when it did.
func relayedError(client *slotagent.Client, err error) error {
	select {
	case <-client.Done():
		if ended := client.Err(); ended != nil && !errors.Is(err, ended) {
			return fmt.Errorf("%w (the slot agent's session ended: %v)", err, ended)
		}
	default:
	}
	return err
}

// relayContent follows the slot driver's live content and relays it into the
// host's content server, subscribing again whenever the stream ends, until
// ctx ends. A driver that only answers snapshot reads is polled.
func relayContent(ctx context.Context, dial func(context.Context) (net.Conn, error), runtimeID, itemID string, content *driverprotocol.ContentServer) {
	for ctx.Err() == nil {
		err := driverprotocol.SubscribeContentConn(ctx, dial, runtimeID, itemID, func(event driverprotocol.ContentEvent) error {
			content.Relay(event)
			return nil
		})
		wait := 250 * time.Millisecond
		if errors.Is(err, driverprotocol.ErrContentStreamUnsupported) {
			if value, err := driverprotocol.ReadContentConn(ctx, dial, runtimeID, itemID); err == nil {
				content.Relay(driverprotocol.ContentEvent{Type: driverprotocol.ContentSnapshot, Snapshot: &value})
			}
			wait = time.Second
		}
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
	}
}

// forwardInto carries each connection to listener to the slot's socket.
func forwardInto(listener net.Listener, client *slotagent.Client, slotPath string) {
	for {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		go func() {
			stream, err := client.Dial(slotPath)
			if err != nil {
				_ = conn.Close()
				return
			}
			slotchannel.Join(stream, conn)
		}()
	}
}

func listenHostSocket(socketPath string) (net.Listener, error) {
	if err := os.MkdirAll(filepath.Dir(socketPath), 0o700); err != nil {
		return nil, err
	}
	if err := os.Remove(socketPath); err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	listener, err := net.Listen("unix", socketPath)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(socketPath, 0o600); err != nil {
		_ = listener.Close()
		return nil, err
	}
	return listener, nil
}
