package codex

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/regb/workitem/internal/agentdriver/acp"
)

// The Codex versions the driver is tested with. Older versions are refused;
// newer ones run, with a warning in the runtime's log, since the app-server
// protocol is experimental and changes between releases.
const (
	minVersion    = "0.177.0"
	testedVersion = "0.177.1"
)

// The app-server methods the driver uses.
const (
	methodInitialize       = "initialize"
	methodInitialized      = "initialized"
	methodLogin            = "account/login/start"
	methodThreadStart      = "thread/start"
	methodThreadResume     = "thread/resume"
	methodInjectItems      = "thread/inject_items"
	methodTurnStart        = "turn/start"
	methodTurnSteer        = "turn/steer"
	methodTurnInterrupt    = "turn/interrupt"
	methodModelList        = "model/list"
	methodSkillsExtraRoots = "skills/extraRoots/set"
)

// optOut are notifications the driver does not read, which Codex then does
// not send it.
var optOut = []string{"turn/diff/updated", "item/fileChange/outputDelta", "item/fileChange/patchUpdated", "thread/realtime/started", "thread/realtime/itemAdded", "thread/realtime/outputAudio/delta", "thread/realtime/error", "thread/realtime/closed", "fuzzyFileSearch/sessionUpdated", "fuzzyFileSearch/sessionCompleted"}

type initializeResult struct {
	UserAgent string `json:"userAgent"`
	CodexHome string `json:"codexHome"`
}

// threadResult is the answer to thread/start and thread/resume.
type threadResult struct {
	Thread struct {
		ID   string `json:"id"`
		Path string `json:"path"`
	} `json:"thread"`
	Model           string  `json:"model"`
	ReasoningEffort *string `json:"reasoningEffort"`
}

type turnResult struct {
	Turn wireTurn `json:"turn"`
}

type wireTurn struct {
	ID     string     `json:"id"`
	Status string     `json:"status"`
	Error  *wireError `json:"error"`
}

// wireError is a turn's error as the app-server sends it.
type wireError struct {
	Message        string          `json:"message"`
	CodexErrorInfo json.RawMessage `json:"codexErrorInfo"`
}

type modelListResult struct {
	Data []struct {
		ID                        string `json:"id"`
		Model                     string `json:"model"`
		DisplayName               string `json:"displayName"`
		Description               string `json:"description"`
		Hidden                    bool   `json:"hidden"`
		IsDefault                 bool   `json:"isDefault"`
		DefaultReasoningEffort    string `json:"defaultReasoningEffort"`
		InputModalities           []string
		SupportedReasoningEfforts []struct {
			ReasoningEffort string `json:"reasoningEffort"`
		} `json:"supportedReasoningEfforts"`
	} `json:"data"`
	NextCursor *string `json:"nextCursor"`
}

var versionPattern = regexp.MustCompile(`(\d+)\.(\d+)\.(\d+)`)

// parseVersion reads the first x.y.z in text.
func parseVersion(text string) []int {
	m := versionPattern.FindStringSubmatch(text)
	if m == nil {
		return nil
	}
	out := make([]int, 3)
	for i := range out {
		out[i], _ = strconv.Atoi(m[i+1])
	}
	return out
}

// compareVersions orders two versions; unknown versions are oldest.
func compareVersions(a, b string) int {
	x, y := parseVersion(a), parseVersion(b)
	switch {
	case x == nil && y == nil:
		return 0
	case x == nil:
		return -1
	case y == nil:
		return 1
	}
	for i := range x {
		if x[i] != y[i] {
			if x[i] < y[i] {
				return -1
			}
			return 1
		}
	}
	return 0
}

// cliVersion asks the CLI its version, without starting a session.
func cliVersion(ctx context.Context, executable string, env []string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, executable, "--version")
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("codex --version: %w", err)
	}
	version := strings.TrimSpace(string(out))
	if parseVersion(version) == nil {
		return "", fmt.Errorf("codex --version printed no version: %q", version)
	}
	return version, nil
}

// checkVersion refuses Codex versions older than the tested range.
func checkVersion(version string) error {
	if compareVersions(version, minVersion) < 0 {
		return fmt.Errorf("Codex %s is older than %s, the oldest version wi supports; update Codex", strings.TrimSpace(version), minVersion)
	}
	return nil
}

// tail keeps the end of what a process wrote, for its failure report.
type tail struct {
	mu   sync.Mutex
	data []byte
	out  func([]byte)
}

const tailBytes = 8 << 10

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	t.data = append(t.data, p...)
	if len(t.data) > tailBytes {
		t.data = append([]byte(nil), t.data[len(t.data)-tailBytes:]...)
	}
	t.mu.Unlock()
	if t.out != nil {
		t.out(p)
	}
	return len(p), nil
}

// summary is the last lines written, at most 512 bytes.
func (t *tail) summary() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	text := strings.TrimSpace(string(t.data))
	if len(text) > 512 {
		text = text[len(text)-512:]
		if i := strings.IndexByte(text, '\n'); i >= 0 {
			text = text[i+1:]
		}
	}
	return text
}

// rpcError is a JSON-RPC error from the app-server.
func rpcError(err error) *acp.Error {
	if e, ok := err.(*acp.Error); ok {
		return e
	}
	return nil
}
